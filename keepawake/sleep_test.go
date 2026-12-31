package main

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const (
	sleeps = `echo "/org/freedesktop/login1: org.freedesktop.login1.Manager.PrepareForSleep (true,)"; sleep 0.2;`
	wakes  = `echo "/org/freedesktop/login1: org.freedesktop.login1.Manager.PrepareForSleep (false,)"; sleep 0.2;`
)

// fakeSleeper logs what happens, in order. Its container is running or not.
func fakeSleeper(t *testing.T, running, events string) (s *sleeper, history func() string) {
	t.Helper()
	dir := t.TempDir()
	logFile := filepath.Join(dir, "log")
	docker := filepath.Join(dir, "docker")
	script := "#!/bin/sh\n[ $1 = inspect ] && { echo " + running + "; exit; }\necho $1 >> " + logFile + "\n"
	if err := os.WriteFile(docker, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	s = &sleeper{
		container: "ai", marker: filepath.Join(dir, "marker"), docker: docker,
		monitor: []string{"sh", "-c", `echo "Monitoring signals"; sleep 0.2;` + events},
		delay:   []string{"sh", "-c", "echo hold >> " + logFile + "; cat; echo release >> " + logFile},
	}
	return s, func() string {
		b, _ := os.ReadFile(logFile)
		return strings.Join(strings.Fields(string(b)), " ")
	}
}

func TestSleepStopsAndStarts(t *testing.T) {
	s, history := fakeSleeper(t, "true", sleeps+wakes)
	s.watch(context.Background())
	// Sleeping may only go on once the container has stopped. After waking, the
	// new hold and the start may come in either order.
	got := history()
	if !strings.HasPrefix(got, "hold stop release ") || strings.Count(got, "start") != 1 || strings.Count(got, "hold") != 2 {
		t.Errorf("got %q", got)
	}
	if _, err := os.Stat(s.marker); err == nil {
		t.Error("the marker was left behind")
	}
}

func TestSleepLeavesStoppedContainerAlone(t *testing.T) {
	s, history := fakeSleeper(t, "false", sleeps+wakes)
	s.watch(context.Background())
	if got := history(); strings.Contains(got, "start") || strings.Contains(got, "stop") {
		t.Errorf("got %q", got)
	}
}

func TestStartsAfterPowerCut(t *testing.T) {
	s, history := fakeSleeper(t, "true", sleeps) // and never wakes
	s.watch(context.Background())
	s.afterWake() // as when the program starts
	s.afterWake()
	if got := history(); strings.Count(got, "start") != 1 {
		t.Errorf("got %q", got)
	}
}
