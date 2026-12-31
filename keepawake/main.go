// Command keepawake runs on the PC with the AI server and stops GNOME from
// suspending it while the server is answering, and for a while after.
//
// It reads the server's own status. Pages that are merely open ask for the
// model list, which isn't counted there, so they don't keep the PC awake.
//
// It can also stop the server's container before the PC sleeps, see sleep.go.
package main

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"maps"
	"net/http"
	"os"
	"os/exec"
	"os/signal"
	"strconv"
	"strings"
	"syscall"
	"time"
)

const pollEvery = 5 * time.Second

var errKey = errors.New("the AI server refused the API key")

// reading is what the server reports at one moment.
type reading struct {
	busy     bool               // a request is running, or waiting for its model
	finished map[string]float64 // finished requests, by model and reason
}

func parseMetrics(r io.Reader) (reading, error) {
	rd := reading{finished: map[string]float64{}}
	sc := bufio.NewScanner(r)
	sc.Buffer(nil, 1<<20)
	for sc.Scan() {
		series, value, ok := cutLast(sc.Text())
		if !ok || strings.HasPrefix(series, "#") {
			continue
		}
		name, _, _ := strings.Cut(series, "{")
		switch name {
		case "vllm:num_requests_running", "vllm:num_requests_waiting", "vllm:request_success_total":
		default:
			continue
		}
		n, err := strconv.ParseFloat(value, 64)
		if err != nil {
			return reading{}, fmt.Errorf("unexpected value for %s: %q", name, value)
		}
		if name == "vllm:request_success_total" {
			rd.finished[series] = n
		} else if n > 0 {
			rd.busy = true
		}
	}
	return rd, sc.Err()
}

// parseFleet reads whether any model has requests. Unlike the metrics, this also
// lists models that are still loading.
func parseFleet(r io.Reader) (busy bool, err error) {
	var fleet struct {
		Models []struct {
			InFlight int `json:"in_flight"`
			Waiting  int `json:"waiting"`
		} `json:"models"`
	}
	if err := json.NewDecoder(r).Decode(&fleet); err != nil {
		return false, err
	}
	for _, m := range fleet.Models {
		if m.InFlight > 0 || m.Waiting > 0 {
			return true, nil
		}
	}
	return false, nil
}

// cutLast splits a metrics line at its last space: labels may contain spaces.
func cutLast(line string) (series, value string, ok bool) {
	i := strings.LastIndexByte(line, ' ')
	if i < 0 {
		return "", "", false
	}
	return line[:i], line[i+1:], true
}

// tracker decides from successive readings whether to keep the PC awake.
type tracker struct {
	hold     time.Duration
	last     map[string]float64 // nil until the first reading
	lastUsed time.Time
}

// see takes in a reading. Counts are compared for any change, not only a higher
// number: a model that is loaded again counts from zero, so the same number can
// come back. A model that unloads takes its counts away, and one that is loaded
// at startup has only zeros; neither means that someone used it.
func (t *tracker) see(rd reading, now time.Time) {
	answered := false
	for _, n := range rd.finished {
		answered = answered || n > 0
	}
	if rd.busy || t.last != nil && answered && !maps.Equal(t.last, rd.finished) {
		t.lastUsed = now
	}
	t.last = rd.finished
}

func (t *tracker) awake(now time.Time) bool {
	return !t.lastUsed.IsZero() && now.Sub(t.lastUsed) < t.hold
}

// fetch asks the server at base for its state.
func fetch(ctx context.Context, base, key string) (reading, error) {
	ctx, cancel := context.WithTimeout(ctx, 4*time.Second)
	defer cancel()
	var rd reading
	err := get(ctx, base+"/metrics", key, func(body io.Reader) (err error) {
		rd, err = parseMetrics(body)
		return err
	})
	if err != nil {
		return reading{}, err
	}
	err = get(ctx, base+"/admin/fleet", key, func(body io.Reader) error {
		busy, err := parseFleet(body)
		rd.busy = rd.busy || busy
		return err
	})
	return rd, err
}

func get(ctx context.Context, url, key string, read func(io.Reader) error) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+key)
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		return err
	}
	defer res.Body.Close()
	switch res.StatusCode {
	case http.StatusOK:
		return read(res.Body)
	case http.StatusUnauthorized, http.StatusForbidden:
		return errKey
	}
	return fmt.Errorf("the AI server answered %s", res.Status)
}

// inhibitor holds GNOME's suspend block through a child process: the block
// ends with it (systemd also stops the child if this program crashes).
// Suspending by hand and locking the screen still work.
type inhibitor struct {
	command []string
	stop    context.CancelFunc
	done    chan struct{}
}

func (i *inhibitor) held() bool {
	if i.done == nil {
		return false
	}
	select {
	case <-i.done:
		return false
	default:
		return true
	}
}

func (i *inhibitor) set(on bool) error {
	if on == i.held() {
		return nil
	}
	if !on {
		i.stop()
		<-i.done
		return nil
	}
	ctx, stop := context.WithCancel(context.Background())
	cmd := exec.CommandContext(ctx, i.command[0], i.command[1:]...)
	cmd.Stderr = os.Stderr
	if err := cmd.Start(); err != nil {
		stop()
		return err
	}
	done := make(chan struct{})
	go func() {
		err := cmd.Wait()
		if ctx.Err() == nil {
			log.Printf("the suspend block ended by itself: %v", err)
		}
		stop()
		close(done)
	}()
	i.stop, i.done = stop, done
	return nil
}

func envOr(name, fallback string) string {
	if v := os.Getenv(name); v != "" {
		return v
	}
	return fallback
}

func main() {
	log.SetFlags(0) // the journal adds the time
	key := os.Getenv("API_KEY")
	if key == "" {
		log.Fatal("API_KEY is not set")
	}
	url := envOr("KEEPAWAKE_URL", "http://localhost:8000")
	hold, err := time.ParseDuration(envOr("KEEPAWAKE_HOLD", "15m"))
	if err != nil || hold <= pollEvery {
		log.Fatalf("KEEPAWAKE_HOLD must be a time over %s, like 15m", pollEvery)
	}

	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer cancel()
	track := &tracker{hold: hold}
	block := &inhibitor{command: []string{"gnome-session-inhibit", "--app-id", "keepawake",
		"--reason", "The AI server is in use", "--inhibit", "suspend", "--inhibit-only"}}
	defer block.set(false)
	if container := os.Getenv("KEEPAWAKE_CONTAINER"); container != "" {
		sl, err := newSleeper(container)
		if err != nil {
			log.Fatal(err)
		}
		done := make(chan struct{})
		go func() { sl.run(ctx); close(done) }()
		defer func() { cancel(); <-done }()
		log.Printf("stopping %s before the PC sleeps", container)
	}

	log.Printf("watching %s, staying awake for %s after each answer", url, hold)
	tick := time.NewTicker(pollEvery)
	defer tick.Stop()
	failing := false
	for {
		rd, err := fetch(ctx, url, key)
		switch {
		case ctx.Err() != nil:
			return
		case errors.Is(err, errKey):
			// Give up: the server logs every refusal. systemd tries again later.
			block.set(false)
			log.Fatal(err)
		case err != nil:
			if !failing {
				log.Printf("can't read the AI server: %v", err)
			}
		default:
			if failing {
				log.Print("the AI server can be read again")
			}
			track.see(rd, time.Now())
		}
		failing = err != nil

		if on := track.awake(time.Now()); on != block.held() {
			if err := block.set(on); err != nil {
				log.Printf("can't block suspend: %v", err)
			} else if on {
				log.Print("in use: suspend blocked")
			} else {
				log.Print("no longer in use: suspend allowed")
			}
		}
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
		}
	}
}
