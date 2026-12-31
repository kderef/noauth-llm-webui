package main

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestPresenceCountsBrowsers(t *testing.T) {
	p := newPresence()
	start := time.Now()
	steps := []struct {
		client string
		after  time.Duration
		want   int
	}{
		{"a", 0, 1},
		{"b", 10 * time.Second, 2},
		{"a", 20 * time.Second, 2}, // the same browser again, or a second tab
		{"a", 10*time.Second + onlineFor, 2},
		{"a", 11*time.Second + onlineFor, 1}, // b has gone
		{"b", 12*time.Second + onlineFor, 2}, // and is back
	}
	for i, s := range steps {
		if got := p.report(s.client, start.Add(s.after)); got != s.want {
			t.Errorf("step %d: %d online, want %d", i, got, s.want)
		}
	}
}

func TestOnlineEndpoint(t *testing.T) {
	t.Setenv("DATA_DIR", t.TempDir())
	h := newMux()
	post := func(id string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodPost, "/api/online", nil)
		req.Header.Set("X-Client-ID", id)
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		return rec
	}
	if rec := post("../nope"); rec.Code != http.StatusBadRequest {
		t.Errorf("invalid client: status %d, want 400", rec.Code)
	}
	post(testClientID)
	rec := post(testConvID) // any other valid id
	if got := strings.TrimSpace(rec.Body.String()); rec.Code != http.StatusOK || got != `{"online":2}` {
		t.Errorf("got %d %s, want 200 with 2 online", rec.Code, got)
	}
}
