package main

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

// streamUpstream answers streaming chats with the given SSE text and title
// requests with a fixed title. With hang set it keeps the stream open until the
// proxy disconnects.
func streamUpstream(t *testing.T, sse string, hang bool) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var payload map[string]any
		json.NewDecoder(r.Body).Decode(&payload)
		if isTitleRequest(payload) {
			fmt.Fprint(w, `{"choices":[{"message":{"content":"Model Title"}}]}`)
			return
		}
		fmt.Fprint(w, sse)
		w.(http.Flusher).Flush()
		if hang {
			<-r.Context().Done()
		}
	}))
	t.Cleanup(srv.Close)
	return srv
}

func chatBody(extra string) string {
	return fmt.Sprintf(`{"model":"m1","conversation_id":%q,"messages":[{"role":"user","content":"hello"}]%s}`, testConvID, extra)
}

func chatOnce(t *testing.T, st *store, upstream, body string) string {
	t.Helper()
	h := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { handleChat(w, r, st, upstream, "k") })
	return doChat(t, h, body, testClientID).Body.String()
}

func upload(t *testing.T, name, mime string, data []byte) (int, string) {
	t.Helper()
	body, _ := json.Marshal(uploadRequest{Name: name, Mime: mime, Data: base64.StdEncoding.EncodeToString(data)})
	w := httptest.NewRecorder()
	handleUpload(w, httptest.NewRequest(http.MethodPost, "/api/upload", strings.NewReader(string(body))))
	var resp uploadResponse
	json.Unmarshal(w.Body.Bytes(), &resp)
	return w.Code, resp.ID
}

func TestConcurrentUploads(t *testing.T) {
	var wg sync.WaitGroup
	for range 50 {
		wg.Go(func() {
			for range 20 {
				if code, id := upload(t, "a.txt", "text/plain", []byte("a")); code != http.StatusOK {
					t.Errorf("status = %d", code)
				} else {
					dropUploads([]string{id})
				}
			}
		})
	}
	wg.Wait()
}

func TestStopKeepsPartialTurn(t *testing.T) {
	st := &store{dataDir: t.TempDir()}
	up := streamUpstream(t, `data: {"choices":[{"delta":{"content":"partial"}}]}`+"\n\n", true)
	handled := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		defer close(handled)
		handleChat(w, r, st, up.URL, "k")
	}))
	defer srv.Close()

	ctx, stop := context.WithCancel(context.Background())
	defer stop()
	req, _ := http.NewRequestWithContext(ctx, http.MethodPost, srv.URL, strings.NewReader(chatBody("")))
	req.Header.Set("X-Client-ID", testClientID)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	resp.Body.Read(make([]byte, 256)) // first delta arrived
	stop()
	select {
	case <-handled:
	case <-time.After(5 * time.Second):
		t.Fatal("handler did not notice the disconnect")
	}

	conv, ok := st.load(testClientID, testConvID)
	if !ok || len(conv.Messages) != 2 || conv.Messages[0].Content != "hello" || conv.Messages[1].Content != "partial" {
		t.Fatalf("stopped turn not saved: ok=%v conv=%+v", ok, conv)
	}
	waitForTitle(t, st, testConvID)
}

func TestConcurrentUpdatesAreNotLost(t *testing.T) {
	st := &store{dataDir: t.TempDir()}
	const turns = 40
	var wg sync.WaitGroup
	for range turns {
		wg.Go(func() {
			if err := st.appendTurn(testClientID, testConvID, "m", []message{{Role: "user", Content: "q"}}, message{Content: "a"}, false); err != nil {
				t.Error(err)
			}
		})
		wg.Go(func() {
			err := st.update(testClientID, testConvID, true, func(c *conversation) { c.Title = "T" })
			if err != nil && !errors.Is(err, errNoConversation) {
				t.Error(err)
			}
		})
	}
	wg.Wait()
	if conv, ok := st.load(testClientID, testConvID); !ok || len(conv.Messages) != 2*turns {
		t.Fatalf("messages lost: ok=%v, got %d, want %d", ok, len(conv.Messages), 2*turns)
	}
}

func TestDeletedConversationStaysDeleted(t *testing.T) {
	st := &store{dataDir: t.TempDir()}
	conv, err := st.create(testClientID)
	if err != nil {
		t.Fatal(err)
	}
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		st.delete(testClientID, conv.ID) // deleted while the reply streams
		fmt.Fprint(w, `data: {"choices":[{"delta":{"content":"x"},"finish_reason":"stop"}]}`+"\n\n")
	}))
	defer up.Close()

	out := chatOnce(t, st, up.URL, strings.Replace(chatBody(""), testConvID, conv.ID, 1))
	if _, ok := st.load(testClientID, conv.ID); ok {
		t.Error("finished stream brought back a deleted conversation")
	}
	if !strings.Contains(out, "event: done") || strings.Contains(out, "title_pending") {
		t.Errorf("unexpected events:\n%s", out)
	}
	generateTitle(st, streamUpstream(t, "", false).URL, "k", testClientID, conv.ID, "m", "q", "a")
	if _, ok := st.load(testClientID, conv.ID); ok {
		t.Error("title update brought back a deleted conversation")
	}
}

func TestTextDetection(t *testing.T) {
	for _, s := range []string{"package main\n\nfunc main() {}\n", "naam: café ☕ 日本語\n"} {
		if !looksLikeText([]byte(s)) {
			t.Errorf("looksLikeText(%q) = false", s)
		}
	}
	for _, b := range [][]byte{nil, {'a', 0, 'b'}, {1, 2, 3, 4, 'a'}} {
		if looksLikeText(b) {
			t.Errorf("looksLikeText(%v) = true", b)
		}
	}
	code, id := upload(t, "main.go", "", []byte("package main\n"))
	if code != http.StatusOK {
		t.Fatalf("source file without a MIME type: status = %d", code)
	}
	dropUploads([]string{id})
	if code, _ := upload(t, "a.bin", "application/octet-stream", []byte{0, 1, 2}); code != http.StatusUnsupportedMediaType {
		t.Errorf("binary upload: status = %d, want 415", code)
	}
}

func TestRequestSizeLimits(t *testing.T) {
	code, id := upload(t, "max.txt", "text/plain", []byte(strings.Repeat("a", maxUploadBytes)))
	if code != http.StatusOK {
		t.Fatalf("file at the limit: status = %d", code)
	}
	dropUploads([]string{id})

	// The body must be cut off near the cap, not buffered whole.
	src := &countingReader{r: io.MultiReader(strings.NewReader(`{"data":"`), io.LimitReader(endless{}, 64<<20))}
	w := httptest.NewRecorder()
	handleUpload(w, httptest.NewRequest(http.MethodPost, "/api/upload", src))
	if w.Code != http.StatusRequestEntityTooLarge || src.n > 2*maxUploadBodyBytes {
		t.Errorf("upload: status = %d after reading %d bytes", w.Code, src.n)
	}
	src = &countingReader{r: io.MultiReader(strings.NewReader(`{"model":"`), io.LimitReader(endless{}, 64<<20))}
	w = httptest.NewRecorder()
	handleChat(w, httptest.NewRequest(http.MethodPost, "/api/chat", src), newStore(), "http://127.0.0.1:1", "k")
	if w.Code != http.StatusRequestEntityTooLarge || src.n > 2*maxChatBodyBytes {
		t.Errorf("chat: status = %d after reading %d bytes", w.Code, src.n)
	}
}

type endless struct{}

func (endless) Read(p []byte) (int, error) {
	for i := range p {
		p[i] = 'a'
	}
	return len(p), nil
}

type countingReader struct {
	r io.Reader
	n int
}

func (c *countingReader) Read(p []byte) (int, error) {
	n, err := c.r.Read(p)
	c.n += n
	return n, err
}

func TestPendingUploadsExpireAndAreCapped(t *testing.T) {
	now := time.Now()
	old := &uploadResponse{ID: "old", Data: make([]byte, 10), added: now.Add(-2 * uploadTTL)}
	big := &uploadResponse{ID: "big", Data: make([]byte, maxPendingBytes-1000), added: now}
	defer dropUploads([]string{"old", "big", "extra"})
	if !addUpload(old) || !addUpload(big) {
		t.Fatal("uploads within the cap were refused")
	}
	if _, ok := getUpload("old"); ok {
		t.Error("old upload did not expire")
	}
	if addUpload(&uploadResponse{ID: "extra", Data: make([]byte, 1001), added: now}) {
		t.Error("cap on pending uploads not enforced")
	}
}

func TestInStreamFailuresAreReported(t *testing.T) {
	cases := map[string]struct{ sse, want string }{
		"error chunk":  {`data: {"error":{"message":"out of memory"}}` + "\n\n", "out of memory"},
		"string error": {`data: {"error":"boom"}` + "\n\n", "boom"},
		"early close":  {`data: {"choices":[{"delta":{"reasoning_content":"hm"}}]}` + "\n\n", "closed the stream early"},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			st := &store{dataDir: t.TempDir()}
			out := chatOnce(t, st, streamUpstream(t, tc.sse, false).URL, chatBody(""))
			if !strings.Contains(out, "event: error") || !strings.Contains(out, tc.want) || strings.Contains(out, "event: done") {
				t.Errorf("unexpected events:\n%s", out)
			}
			if _, ok := st.load(testClientID, testConvID); ok {
				t.Error("a turn without any reply must not be saved")
			}
		})
	}
}

func TestFailedSaveWarns(t *testing.T) {
	file := filepath.Join(t.TempDir(), "not-a-dir")
	os.WriteFile(file, nil, 0o600)
	up := streamUpstream(t, `data: {"choices":[{"delta":{"content":"x"},"finish_reason":"stop"}]}`+"\n\n", false)
	out := chatOnce(t, &store{dataDir: file}, up.URL, chatBody(""))
	if !strings.Contains(out, "event: warning") || strings.Contains(out, "title_pending") {
		t.Errorf("unexpected events:\n%s", out)
	}
}

func TestFailedSendKeepsUploads(t *testing.T) {
	st := &store{dataDir: t.TempDir()}
	_, id := upload(t, "a.txt", "text/plain", []byte("a"))
	body := chatBody(fmt.Sprintf(`,"attachment_ids":[%q]`, id))

	chatOnce(t, st, "http://127.0.0.1:1", body)
	if _, ok := getUpload(id); !ok {
		t.Fatal("upload lost although the send failed")
	}
	up := streamUpstream(t, `data: {"choices":[{"delta":{"content":"x"},"finish_reason":"stop"}]}`+"\n\n", false)
	chatOnce(t, st, up.URL, body)
	if _, ok := getUpload(id); ok {
		t.Error("upload not released after a successful send")
	}
	waitForTitle(t, st, testConvID)
}

func TestReasoningIsStoredButNotResent(t *testing.T) {
	st := &store{dataDir: t.TempDir()}
	var last []byte
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		if strings.Contains(string(raw), `"stream":true`) {
			last = raw
		}
		fmt.Fprint(w, `data: {"choices":[{"delta":{"reasoning_content":"secret thought"}}]}`+"\n\n")
		fmt.Fprint(w, `data: {"choices":[{"delta":{"content":"x"},"finish_reason":"stop"}]}`+"\n\n")
	}))
	defer up.Close()
	chatOnce(t, st, up.URL, chatBody(""))
	conv, ok := st.load(testClientID, testConvID)
	if !ok || conv.Messages[1].Reasoning != "secret thought" {
		t.Fatalf("reasoning not stored: %+v", conv)
	}
	chatOnce(t, st, up.URL, chatBody(""))
	if !strings.Contains(string(last), `"assistant"`) || strings.Contains(string(last), "secret thought") {
		t.Errorf("unexpected upstream history: %s", last)
	}
}

func TestContentSecurityPolicy(t *testing.T) {
	w := httptest.NewRecorder()
	newMux().ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/", nil))
	if csp := w.Header().Get("Content-Security-Policy"); !strings.Contains(csp, "img-src 'self' data:") {
		t.Errorf("csp = %q", csp)
	}
}
