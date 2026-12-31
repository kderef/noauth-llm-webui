package main

import (
	"net/http"
	"sync"
	"time"
)

// onlineFor is how long a browser counts as online after its last sign of life.
// Pages report every 20 seconds, but browsers slow timers in background tabs
// down to once a minute.
const onlineFor = 90 * time.Second

// presence remembers when each browser last reported that it has the page open.
// It is kept in memory only.
type presence struct {
	mu   sync.Mutex
	seen map[string]time.Time
}

func newPresence() *presence {
	return &presence{seen: map[string]time.Time{}}
}

// report marks a client as online and returns how many are, itself included.
func (p *presence) report(clientID string, now time.Time) int {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.seen[clientID] = now
	for id, last := range p.seen {
		if now.Sub(last) > onlineFor {
			delete(p.seen, id)
		}
	}
	return len(p.seen)
}

func (p *presence) handleOnline(w http.ResponseWriter, r *http.Request) {
	id := clientID(r)
	if id == "" {
		http.Error(w, `{"error":"valid X-Client-ID header required"}`, http.StatusBadRequest)
		return
	}
	writeJSON(w, map[string]int{"online": p.report(id, time.Now())})
}
