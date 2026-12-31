package main

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"log"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"
)

// sleeper stops the AI server's container just before the PC sleeps and starts
// it again afterwards. With a model loaded there may not be enough free memory to
// store the graphics card's, and then the PC can't sleep.
type sleeper struct {
	container string
	marker    string   // file that exists while the container is stopped by us
	monitor   []string // prints a line for every sleep and wake
	delay     []string // makes sleeping wait for us until its input closes
	docker    string
}

func newSleeper(container string) (*sleeper, error) {
	dir := os.Getenv("XDG_STATE_HOME")
	if dir == "" {
		home, err := os.UserHomeDir()
		if err != nil {
			return nil, err
		}
		dir = filepath.Join(home, ".local", "state")
	}
	dir = filepath.Join(dir, "keepawake")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, err
	}
	return &sleeper{
		container: container,
		marker:    filepath.Join(dir, "stopped-for-sleep"),
		monitor: []string{"gdbus", "monitor", "--system",
			"--dest", "org.freedesktop.login1", "--object-path", "/org/freedesktop/login1"},
		// The system allows 5 seconds.
		delay: []string{"systemd-inhibit", "--what=sleep", "--mode=delay", "--who=keepawake",
			"--why=Stopping the AI server first", "cat"},
		docker: "docker",
	}, nil
}

func (s *sleeper) run(ctx context.Context) {
	s.afterWake() // the PC may have lost power during a sleep
	for ctx.Err() == nil {
		if err := s.watch(ctx); ctx.Err() == nil {
			log.Printf("can't follow the PC's sleep, trying again: %v", err)
		}
		select {
		case <-ctx.Done():
		case <-time.After(5 * time.Second):
		}
	}
}

// watch reacts to sleep and wake until the monitor ends.
func (s *sleeper) watch(ctx context.Context) error {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	cmd := exec.CommandContext(ctx, s.monitor[0], s.monitor[1:]...)
	out, err := cmd.StdoutPipe()
	if err != nil {
		return err
	}
	if err := cmd.Start(); err != nil {
		return err
	}
	defer cmd.Wait()
	defer cancel()

	release := func() {}
	defer func() { release() }()
	hold := func() {
		release()
		if release, err = s.holdSleep(ctx); err != nil {
			release = func() {}
			log.Printf("can't delay sleeping: %v", err)
		}
	}
	lines := bufio.NewScanner(out)
	for first := true; lines.Scan(); first = false {
		switch line := lines.Text(); {
		case first: // it is listening now
			hold()
		case strings.Contains(line, ".PrepareForSleep (true"):
			s.beforeSleep()
			release()
			release = func() {}
		case strings.Contains(line, ".PrepareForSleep (false"):
			hold()
			s.afterWake()
		}
	}
	return errors.Join(errors.New("the monitor ended"), lines.Err())
}

func (s *sleeper) holdSleep(ctx context.Context) (release func(), err error) {
	cmd := exec.CommandContext(ctx, s.delay[0], s.delay[1:]...)
	in, err := cmd.StdinPipe()
	if err != nil {
		return nil, err
	}
	cmd.Stdout, cmd.Stderr = io.Discard, os.Stderr
	if err := cmd.Start(); err != nil {
		return nil, err
	}
	return func() {
		in.Close()
		cmd.Wait()
	}, nil
}

func (s *sleeper) beforeSleep() {
	out, err := s.dockerRun("inspect", "--format", "{{.State.Running}}", s.container)
	if err != nil {
		log.Printf("before sleep: %v", err)
		return
	}
	if out != "true" {
		return // stopped by someone else, so not ours to start again
	}
	// First the marker: whatever happens next, the container is started again.
	if err := os.WriteFile(s.marker, nil, 0o600); err != nil {
		log.Printf("before sleep: %v", err)
		return
	}
	start := time.Now()
	if _, err := s.dockerRun("stop", "--time", "3", s.container); err != nil {
		log.Printf("before sleep: %v", err)
		return
	}
	log.Printf("going to sleep: stopped %s in %s", s.container, time.Since(start).Round(100*time.Millisecond))
}

func (s *sleeper) afterWake() {
	if _, err := os.Stat(s.marker); err != nil {
		return
	}
	var err error
	for try := 0; try < 5; try++ { // Docker may still be starting
		if try > 0 {
			time.Sleep(3 * time.Second)
		}
		if _, err = s.dockerRun("start", s.container); err == nil {
			os.Remove(s.marker)
			log.Printf("awake: started %s", s.container)
			return
		}
	}
	log.Printf("after waking: %v", err)
}

func (s *sleeper) dockerRun(args ...string) (string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	out, err := exec.CommandContext(ctx, s.docker, args...).CombinedOutput()
	text := strings.TrimSpace(string(out))
	if err != nil {
		return "", fmt.Errorf("docker %s: %w: %s", args[0], err, text)
	}
	return text, nil
}
