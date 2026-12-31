package main

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

const idle = `# HELP vllm:num_requests_running Number of requests
vllm:num_requests_running{model_name="a b",engine="0"} 0
vllm:num_requests_waiting{model_name="a b",engine="0"} 0
vllm:request_success_total{model_name="a b",finished_reason="stop"} 1
radiance:http_responses_total{class="2xx"} 7
`

func read(t *testing.T, s string) reading {
	t.Helper()
	rd, err := parseMetrics(strings.NewReader(s))
	if err != nil {
		t.Fatal(err)
	}
	return rd
}

func TestTracker(t *testing.T) {
	running := strings.Replace(idle, `running{model_name="a b",engine="0"} 0`, `running{model_name="a b",engine="0"} 1`, 1)
	waiting := strings.Replace(idle, `waiting{model_name="a b",engine="0"} 0`, `waiting{model_name="a b",engine="0"} 2`, 1)
	finished := strings.Replace(idle, `"stop"} 1`, `"stop"} 2`, 1)
	pageOpen := strings.Replace(idle, "} 7", "} 8", 1)
	for _, c := range []struct {
		name     string
		readings []string
		want     bool
	}{
		{"old requests at the start", []string{idle, idle}, false},
		{"only a page open", []string{idle, pageOpen}, false},
		{"running", []string{running}, true},
		{"waiting", []string{idle, waiting}, true},
		{"finished between two readings", []string{idle, finished}, true},
		{"a model unloads by itself", []string{idle, ""}, false},
		{"same number after loading again", []string{idle, "", idle}, true},
		{"loaded at startup, unused", []string{"", strings.Replace(idle, `"stop"} 1`, `"stop"} 0`, 1)}, false},
		{"no model loaded", []string{"", ""}, false},
	} {
		start := time.Now()
		tr := &tracker{hold: 15 * time.Minute}
		for _, s := range c.readings {
			tr.see(read(t, s), start)
		}
		if got := tr.awake(start); got != c.want {
			t.Errorf("%s: awake = %v, want %v", c.name, got, c.want)
		}
	}
}

func TestTrackerHold(t *testing.T) {
	start := time.Now()
	tr := &tracker{hold: 15 * time.Minute}
	busy := reading{busy: true, finished: map[string]float64{}}
	quiet := reading{finished: map[string]float64{}}
	tr.see(busy, start)
	tr.see(busy, start.Add(20*time.Minute))
	tr.see(quiet, start.Add(21*time.Minute))
	if !tr.awake(start.Add(34 * time.Minute)) {
		t.Error("released too early")
	}
	if tr.awake(start.Add(35 * time.Minute)) {
		t.Error("not released after the hold")
	}
}

func TestParseMetricsBadValue(t *testing.T) {
	if _, err := parseMetrics(strings.NewReader("vllm:num_requests_running{} x\n")); err == nil {
		t.Error("no error")
	}
}

func TestFetch(t *testing.T) {
	fleet := `{"models":[{"id":"a","in_flight":0,"waiting":0}]}`
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer right" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		if r.URL.Path == "/admin/fleet" {
			w.Write([]byte(fleet))
			return
		}
		w.Write([]byte(idle))
	}))
	defer srv.Close()
	if rd, err := fetch(context.Background(), srv.URL, "right"); err != nil || len(rd.finished) != 1 || rd.busy {
		t.Errorf("got %v, %v", rd, err)
	}
	fleet = `{"models":[{"id":"a","in_flight":0,"waiting":0},{"id":"b","state":"loading","waiting":1}]}`
	if rd, err := fetch(context.Background(), srv.URL, "right"); err != nil || !rd.busy {
		t.Errorf("waiting for a model to load: got %v, %v", rd, err)
	}
	if _, err := fetch(context.Background(), srv.URL, "wrong"); !errors.Is(err, errKey) {
		t.Errorf("wrong key: %v", err)
	}
}

func TestInhibitor(t *testing.T) {
	i := &inhibitor{command: []string{"sleep", "60"}}
	for _, on := range []bool{false, true, true, false, false, true} {
		if err := i.set(on); err != nil {
			t.Fatal(err)
		}
		if i.held() != on {
			t.Fatalf("held = %v, want %v", i.held(), on)
		}
	}
	i.stop() // ends without set, as when the block is lost
	<-i.done
	if i.held() {
		t.Error("held after the process ended")
	}
	if err := i.set(true); err != nil || !i.held() {
		t.Errorf("not taken again: %v", err)
	}
	i.set(false)
	bad := &inhibitor{command: []string{"/does/not/exist"}}
	if bad.set(true) == nil || bad.held() {
		t.Error("a missing program must be an error")
	}
}
