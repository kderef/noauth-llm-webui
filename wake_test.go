package main

import (
	"bytes"
	"context"
	"net"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestWakePacket(t *testing.T) {
	p, err := wakePacket("00:11:22:33:44:55")
	if err != nil || len(p) != 102 || !bytes.HasPrefix(p, []byte{255, 255, 255, 255, 255, 255, 0, 0x11}) || p[101] != 0x55 {
		t.Errorf("got %x, %v", p, err)
	}
	for _, bad := range []string{"", "nonsense", "00:11:22:33:44:55:66:77"} {
		if _, err := wakePacket(bad); err == nil {
			t.Errorf("%q was accepted", bad)
		}
	}
}

func TestBroadcastAddr(t *testing.T) {
	for in, want := range map[string]string{
		"192.168.1.10/24": "192.168.1.255", "10.1.2.3/8": "10.255.255.255", "172.16.5.4/22": "172.16.7.255",
	} {
		ip, n, _ := net.ParseCIDR(in)
		n.IP = ip
		if got := broadcastAddr(n).String(); got != want {
			t.Errorf("%s: got %s, want %s", in, got, want)
		}
	}
}

// sleepingServer returns the address of an AI server that only starts to answer
// once the wake helper is asked.
func sleepingServer(t *testing.T, answer string) (baseURL string, wakes *atomic.Int32) {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := l.Addr().String()
	l.Close()

	socket := filepath.Join(t.TempDir(), "s")
	helper, err := net.Listen("unix", socket)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { helper.Close() })
	t.Setenv("WAKE_MAC", "00:11:22:33:44:55")
	t.Setenv("WAKE_SOCKET", socket)
	wakes = new(atomic.Int32)
	go serveWake(helper, func() error {
		if wakes.Add(1) > 1 || answer == "" {
			return nil
		}
		l, err := net.Listen("tcp", addr)
		if err != nil {
			return err
		}
		srv := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Write([]byte(answer))
		})}
		t.Cleanup(func() { srv.Close() })
		go srv.Serve(l)
		return nil
	})
	return "http://" + addr + "/v1", wakes
}

func TestChatWakesServer(t *testing.T) {
	url, wakes := sleepingServer(t, "data: {\"choices\":[{\"delta\":{\"content\":\"Hello\"},\"finish_reason\":\"stop\"}]}\n\ndata: [DONE]\n\n")
	out := chatOnce(t, &store{dataDir: t.TempDir()}, url, chatBody(""))
	waking, reply, done := strings.Index(out, `"waking":true`), strings.Index(out, "Hello"), strings.Index(out, "event: done")
	if waking < 0 || reply < waking || done < reply {
		t.Errorf("want waking, reply, done; got %s", out)
	}
	if wakes.Load() == 0 {
		t.Error("the helper was not asked")
	}
}

func TestChatAwakeServerIsNotWoken(t *testing.T) {
	_, wakes := sleepingServer(t, "")
	up := streamUpstream(t, "data: {\"choices\":[{\"delta\":{\"content\":\"Hello\"},\"finish_reason\":\"stop\"}]}\n\ndata: [DONE]\n\n", false)
	out := chatOnce(t, &store{dataDir: t.TempDir()}, up.URL, chatBody(""))
	if strings.Contains(out, "waking") || !strings.Contains(out, "event: done") || wakes.Load() != 0 {
		t.Errorf("woken %d times: %s", wakes.Load(), out)
	}
}

func TestEnsureAwakeStops(t *testing.T) {
	url, _ := sleepingServer(t, "")
	ctx, cancel := context.WithTimeout(context.Background(), 300*time.Millisecond)
	defer cancel()
	start := time.Now()
	if err := ensureAwake(ctx, url, func() {}); err == nil || time.Since(start) > 2*time.Second {
		t.Errorf("got %v after %s", err, time.Since(start))
	}
}

func TestModelsWhileAsleep(t *testing.T) {
	url, wakes := sleepingServer(t, "")
	t.Setenv("DATA_DIR", t.TempDir())
	get := func(base string) *httptest.ResponseRecorder {
		t.Setenv("API_BASE_URL", base)
		rec := httptest.NewRecorder()
		handleModels(rec, httptest.NewRequest("GET", "/api/models", nil))
		return rec
	}
	if rec := get(url); rec.Code != http.StatusBadGateway {
		t.Errorf("nothing saved yet: got %d", rec.Code)
	}
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Write([]byte(`{"data":[{"id":"m","state":"resident","max_model_len":65536}]}`))
	}))
	defer up.Close()
	if rec := get(up.URL); !strings.Contains(rec.Body.String(), "resident") {
		t.Errorf("awake: got %s", rec.Body)
	}
	rec := get(url)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"state":"cold"`) || !strings.Contains(rec.Body.String(), "65536") {
		t.Errorf("asleep: got %d %s", rec.Code, rec.Body)
	}
	if wakes.Load() != 0 {
		t.Error("opening the page must not wake the computer")
	}
}
