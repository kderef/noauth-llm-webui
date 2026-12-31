package main

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

const (
	testClientID = "3fa85f64-5717-4562-b3fc-2c963f66afa6"
	testConvID   = "d5e0b3c4-1111-2222-3333-444455556666"
)

// fakeUpstream records every request payload and replies with a tiny SSE stream.
// Background title-generation requests (non-streaming, "Summarize…" prompt) are
// answered with a fixed JSON title instead of being recorded.
func fakeUpstream(t *testing.T, payloads chan<- map[string]any) *httptest.Server {
	t.Helper()
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var payload map[string]any
		json.NewDecoder(r.Body).Decode(&payload)
		if isTitleRequest(payload) {
			fmt.Fprint(w, `{"choices":[{"message":{"content":"Model Title"}}]}`)
			return
		}
		payloads <- payload
		w.Header().Set("Content-Type", "text/event-stream")
		fmt.Fprint(w, `data: {"choices":[{"delta":{"content":"reply text"}}]}`+"\n\n")
		fmt.Fprint(w, `data: {"choices":[{"delta":{},"finish_reason":"stop"}]}`+"\n\n")
		fmt.Fprint(w, "data: [DONE]\n\n")
	}))
}

// isTitleRequest reports whether an upstream payload is a generateTitle prompt.
func isTitleRequest(payload map[string]any) bool {
	msgs, _ := payload["messages"].([]any)
	if len(msgs) == 0 {
		return false
	}
	first, _ := msgs[0].(map[string]any)
	content, _ := first["content"].(string)
	return strings.HasPrefix(content, "Summarize")
}

// waitForTitle blocks until the background title rewrite has been saved, so it
// can't still be writing while the test's temp dir is removed.
func waitForTitle(t *testing.T, st *store, convID string) {
	t.Helper()
	for range 250 {
		if conv, ok := st.load(testClientID, convID); ok && conv.Title == "Model Title" {
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Error("model-generated title never arrived")
}

func doChat(t *testing.T, h http.Handler, body, clientID string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(http.MethodPost, "/api/chat", strings.NewReader(body))
	if clientID != "" {
		req.Header.Set("X-Client-ID", clientID)
	}
	w := httptest.NewRecorder()
	h.ServeHTTP(w, req)
	return w
}

func TestConversationPersistence(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("DATA_DIR", dir)

	payloads := make(chan map[string]any, 8)
	srv := fakeUpstream(t, payloads)
	defer srv.Close()
	t.Setenv("RADIANCE_BASE_URL", srv.URL+"/v1")

	mux := newMux()

	// Turn 1: creates the conversation file with user + assistant messages.
	body1 := fmt.Sprintf(`{"model":"m1","conversation_id":%q,"messages":[{"role":"user","content":"hello world"}]}`, testConvID)
	if w := doChat(t, mux, body1, testClientID); w.Code != http.StatusOK {
		t.Fatalf("turn 1: status = %d (body %q)", w.Code, w.Body.String())
	}
	p1 := <-payloads
	if msgs, _ := p1["messages"].([]any); len(msgs) != 1 {
		t.Errorf("turn 1 upstream messages = %d, want 1", len(msgs))
	}

	raw, err := os.ReadFile(filepath.Join(dir, testClientID, "conversations", testConvID+".json"))
	if err != nil {
		t.Fatalf("conversation file not written: %v", err)
	}
	var conv conversation
	if err := json.Unmarshal(raw, &conv); err != nil {
		t.Fatalf("decode conversation: %v", err)
	}
	if len(conv.Messages) != 2 {
		t.Fatalf("persisted messages = %d, want 2 (user + assistant): %+v", len(conv.Messages), conv.Messages)
	}
	if conv.Messages[0].Content != "hello world" || conv.Messages[1].Role != "assistant" || conv.Messages[1].Content != "reply text" {
		t.Errorf("unexpected persisted messages: %+v", conv.Messages)
	}
	if conv.CreatedAt.IsZero() || conv.UpdatedAt.IsZero() {
		t.Error("timestamps not set")
	}

	// The background title generator replaces the derived first-message title
	// with the model's summary once its (non-streaming) request completes.
	convPath := filepath.Join(dir, testClientID, "conversations", testConvID+".json")
	var titled bool
	for i := 0; i < 100 && !titled; i++ {
		time.Sleep(20 * time.Millisecond)
		raw, err = os.ReadFile(convPath)
		if err != nil {
			t.Fatalf("conversation file disappeared: %v", err)
		}
		conv = conversation{}
		if err := json.Unmarshal(raw, &conv); err != nil {
			t.Fatalf("decode conversation: %v", err)
		}
		titled = conv.Title == "Model Title"
	}
	if !titled {
		t.Errorf("title = %q after polling, want model-generated %q", conv.Title, "Model Title")
	}

	// Turn 2: upstream must see full stored history + the new message.
	body2 := fmt.Sprintf(`{"model":"m1","conversation_id":%q,"messages":[{"role":"user","content":"again"}]}`, testConvID)
	if w := doChat(t, mux, body2, testClientID); w.Code != http.StatusOK {
		t.Fatalf("turn 2: status = %d (body %q)", w.Code, w.Body.String())
	}
	p2 := <-payloads
	msgs, _ := p2["messages"].([]any)
	if len(msgs) != 3 {
		t.Fatalf("turn 2 upstream messages = %d, want 3 (history + new): %+v", len(msgs), msgs)
	}
	first, _ := msgs[0].(map[string]any)
	if first["content"] != "hello world" {
		t.Errorf("turn 2 history[0] = %v, want original user message", first["content"])
	}

	// List endpoint.
	lreq := httptest.NewRequest(http.MethodGet, "/api/conversations", nil)
	lreq.Header.Set("X-Client-ID", testClientID)
	lw := httptest.NewRecorder()
	mux.ServeHTTP(lw, lreq)
	if lw.Code != http.StatusOK {
		t.Fatalf("list: status = %d (body %q)", lw.Code, lw.Body.String())
	}
	var listResp struct {
		Conversations []conversationMeta `json:"conversations"`
	}
	if err := json.Unmarshal(lw.Body.Bytes(), &listResp); err != nil {
		t.Fatalf("decode list: %v", err)
	}
	if len(listResp.Conversations) != 1 || listResp.Conversations[0].ID != testConvID || listResp.Conversations[0].Title != "Model Title" {
		t.Errorf("unexpected list: %+v", listResp.Conversations)
	}

	// Get endpoint.
	greq := httptest.NewRequest(http.MethodGet, "/api/conversations/"+testConvID, nil)
	greq.Header.Set("X-Client-ID", testClientID)
	gw := httptest.NewRecorder()
	mux.ServeHTTP(gw, greq)
	if gw.Code != http.StatusOK {
		t.Fatalf("get: status = %d (body %q)", gw.Code, gw.Body.String())
	}
	var got conversation
	if err := json.Unmarshal(gw.Body.Bytes(), &got); err != nil || got.ID != testConvID || len(got.Messages) != 4 {
		t.Errorf("get returned %+v (err %v), want %s with 4 messages", got, err, testConvID)
	}

	// Delete endpoint: idempotent, then gone everywhere.
	dreq := httptest.NewRequest(http.MethodDelete, "/api/conversations/"+testConvID, nil)
	dreq.Header.Set("X-Client-ID", testClientID)
	dw := httptest.NewRecorder()
	mux.ServeHTTP(dw, dreq)
	if dw.Code != http.StatusNoContent {
		t.Fatalf("delete: status = %d, want 204", dw.Code)
	}
	gw2 := httptest.NewRecorder()
	mux.ServeHTTP(gw2, greq)
	if gw2.Code != http.StatusNotFound {
		t.Errorf("get after delete: status = %d, want 404", gw2.Code)
	}
	lw2 := httptest.NewRecorder()
	mux.ServeHTTP(lw2, lreq)
	if strings.Contains(lw2.Body.String(), testConvID) {
		t.Errorf("list after delete still contains conversation: %s", lw2.Body.String())
	}
}

// The first turn of a persisted conversation signals title_pending before done,
// so the UI knows to poll for the model-generated sidebar title instead of
// keeping the derived first-message one.
func TestChatEmitsTitlePendingOnNewConversation(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("DATA_DIR", dir)

	// fakeUpstream's title-request branch answers non-streaming "Summarize…"
	// calls with a fixed JSON body; streaming chat goes to the payloads channel.
	payloads := make(chan map[string]any, 8)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var payload map[string]any
		json.NewDecoder(r.Body).Decode(&payload)
		if isTitleRequest(payload) {
			fmt.Fprint(w, `{"choices":[{"message":{"content":"Model Title"}}]}`)
			return
		}
		payloads <- payload
		w.Header().Set("Content-Type", "text/event-stream")
		fmt.Fprint(w, `data: {"choices":[{"delta":{"content":"reply text"}}]}`+"\n\n")
		fmt.Fprint(w, `data: {"choices":[{"delta":{},"finish_reason":"stop"}]}`+"\n\n")
		fmt.Fprint(w, "data: [DONE]\n\n")
	}))
	defer srv.Close()

	body := fmt.Sprintf(`{"model":"m1","conversation_id":%q,"messages":[{"role":"user","content":"hello world"}]}`, testConvID)
	req := httptest.NewRequest(http.MethodPost, "/api/chat", strings.NewReader(body))
	req.Header.Set("X-Client-ID", testClientID)
	w := httptest.NewRecorder()
	handleChat(w, req, newStore(), srv.URL+"/v1", "test-key")

	if w.Code != http.StatusOK {
		t.Fatalf("status = %d (body %q)", w.Code, w.Body.String())
	}
	<-payloads // consume one streaming payload so the handler's goroutine can finish

	out := w.Body.String()
	metaIdx := strings.Index(out, "event: meta")
	doneIdx := strings.Index(out, "event: done")
	if metaIdx < 0 {
		t.Fatalf("missing meta event in:\n%s", out)
	}
	if doneIdx < 0 || metaIdx > doneIdx {
		t.Errorf("meta must precede done in:\n%s", out)
	}
	if !strings.Contains(out[metaIdx:], `"title_pending":true`) {
		t.Errorf("meta payload missing title_pending in:\n%s", out[metaIdx:])
	}
	waitForTitle(t, newStore(), testConvID)
}

// The "New chat" button creates an empty conversation immediately so it appears
// in the sidebar before any message is sent; its first turn still behaves like a
// brand-new conversation (title_pending + background title generation).
func TestCreateConversationEndpoint(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("DATA_DIR", dir)

	payloads := make(chan map[string]any, 8)
	srv := fakeUpstream(t, payloads)
	defer srv.Close()
	t.Setenv("RADIANCE_BASE_URL", srv.URL+"/v1")

	mux := newMux()

	// Without a client id the create is rejected.
	req := httptest.NewRequest(http.MethodPost, "/api/conversations", nil)
	w := httptest.NewRecorder()
	mux.ServeHTTP(w, req)
	if w.Code != http.StatusBadRequest {
		t.Errorf("missing X-Client-ID: status = %d, want 400", w.Code)
	}

	// Create a conversation via the endpoint.
	req = httptest.NewRequest(http.MethodPost, "/api/conversations", nil)
	req.Header.Set("X-Client-ID", testClientID)
	w = httptest.NewRecorder()
	mux.ServeHTTP(w, req)
	if w.Code != http.StatusCreated {
		t.Fatalf("create status = %d (body %q)", w.Code, w.Body.String())
	}

	var conv conversation
	if err := json.Unmarshal(w.Body.Bytes(), &conv); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if !validID(conv.ID) {
		t.Errorf("new id %q is not path-safe", conv.ID)
	}
	if len(conv.Messages) != 0 {
		t.Errorf("new conversation has %d messages, want 0", len(conv.Messages))
	}
	if conv.Title != "" {
		t.Errorf("new conversation title = %q, want empty (derived on first turn)", conv.Title)
	}

	// It shows up in the list right away.
	reqList := httptest.NewRequest(http.MethodGet, "/api/conversations", nil)
	reqList.Header.Set("X-Client-ID", testClientID)
	wList := httptest.NewRecorder()
	mux.ServeHTTP(wList, reqList)
	if wList.Code != http.StatusOK {
		t.Fatalf("list status = %d (body %q)", wList.Code, wList.Body.String())
	}
	var list struct {
		Conversations []conversationMeta `json:"conversations"`
	}
	if err := json.Unmarshal(wList.Body.Bytes(), &list); err != nil {
		t.Fatalf("unmarshal list: %v", err)
	}
	if len(list.Conversations) != 1 || list.Conversations[0].ID != conv.ID {
		t.Errorf("list = %+v, want one entry with id %q", list.Conversations, conv.ID)
	}

	// The first turn on the pre-created record still signals title_pending and
	// appends to it like any fresh conversation.
	body := fmt.Sprintf(`{"model":"m1","conversation_id":%q,"messages":[{"role":"user","content":"hello world"}]}`, conv.ID)
	wChat := doChat(t, mux, body, testClientID)
	if wChat.Code != http.StatusOK {
		t.Fatalf("chat status = %d (body %q)", wChat.Code, wChat.Body.String())
	}

	out := wChat.Body.String()
	metaIdx := strings.Index(out, "event: meta")
	doneIdx := strings.Index(out, "event: done")
	if metaIdx < 0 {
		t.Fatalf("missing meta event in:\n%s", out)
	}
	if doneIdx < 0 || metaIdx > doneIdx {
		t.Errorf("meta must precede done in:\n%s", out)
	}
	if !strings.Contains(out[metaIdx:], `"title_pending":true`) {
		t.Errorf("meta payload missing title_pending in:\n%s", out[metaIdx:])
	}

	reqGet := httptest.NewRequest(http.MethodGet, "/api/conversations/"+conv.ID, nil)
	reqGet.Header.Set("X-Client-ID", testClientID)
	wGet := httptest.NewRecorder()
	mux.ServeHTTP(wGet, reqGet)
	if wGet.Code != http.StatusOK {
		t.Fatalf("get status = %d (body %q)", wGet.Code, wGet.Body.String())
	}
	var loaded conversation
	if err := json.Unmarshal(wGet.Body.Bytes(), &loaded); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if len(loaded.Messages) < 2 {
		t.Errorf("conversation has %d messages, want user+assistant at least", len(loaded.Messages))
	}
	waitForTitle(t, newStore(), conv.ID)
}

func TestDeriveTitle(t *testing.T) {
	if got := deriveTitle("  how do\nI\tfix this  "); got != "how do I fix this" {
		t.Errorf("deriveTitle = %q, want collapsed whitespace", got)
	}
	if got := deriveTitle(""); got != "New chat" {
		t.Errorf("deriveTitle(empty) = %q, want New chat", got)
	}
	long := strings.Repeat("a", 100)
	if got := deriveTitle(long); len([]rune(got)) != 60 || !strings.HasSuffix(got, "...") {
		t.Errorf("deriveTitle(long) = %q, want 57 runes + ellipsis", got)
	}
}

func TestConversationIDValidation(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("DATA_DIR", dir)
	mux := newMux() // no RADIANCE_BASE_URL needed: all cases must fail before any network call

	// Path-traversal conversation id is rejected, not written to disk.
	body := fmt.Sprintf(`{"model":"m1","conversation_id":"../../evil","messages":[{"role":"user","content":"hi"}]}`)
	if w := doChat(t, mux, body, testClientID); w.Code != http.StatusBadRequest {
		t.Errorf("traversal conversation_id: status = %d, want 400", w.Code)
	}

	// Conversation endpoints require a valid client id.
	lreq := httptest.NewRequest(http.MethodGet, "/api/conversations", nil)
	if w := httptest.NewRecorder(); func() int { mux.ServeHTTP(w, lreq); return w.Code }() != http.StatusBadRequest {
		t.Error("list without X-Client-ID: want 400")
	}
	travReq := httptest.NewRequest(http.MethodGet, "/api/conversations", nil)
	travReq.Header.Set("X-Client-ID", "../etc")
	tw := httptest.NewRecorder()
	mux.ServeHTTP(tw, travReq)
	if tw.Code != http.StatusBadRequest {
		t.Errorf("list with traversal client id: status = %d, want 400", tw.Code)
	}

	// Non-hex/non-uuid conversation id segment → 400.
	badIDReq := httptest.NewRequest(http.MethodGet, "/api/conversations/bad_id", nil)
	badIDReq.Header.Set("X-Client-ID", testClientID)
	bw := httptest.NewRecorder()
	mux.ServeHTTP(bw, badIDReq)
	if bw.Code != http.StatusBadRequest {
		t.Errorf("get with invalid id: status = %d, want 400", bw.Code)
	}

	if entries, _ := os.ReadDir(dir); len(entries) != 0 {
		t.Errorf("data dir should be untouched, got %v", entries)
	}
}

func TestChatWithoutClientIDEphemeral(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("DATA_DIR", dir)

	payloads := make(chan map[string]any, 4)
	srv := fakeUpstream(t, payloads)
	defer srv.Close()
	t.Setenv("RADIANCE_BASE_URL", srv.URL+"/v1")

	mux := newMux()
	body := fmt.Sprintf(`{"model":"m1","conversation_id":%q,"messages":[{"role":"user","content":"hi"}]}`, testConvID)
	if w := doChat(t, mux, body, ""); w.Code != http.StatusOK {
		t.Fatalf("status = %d (body %q)", w.Code, w.Body.String())
	}
	<-payloads

	// No X-Client-ID → nothing may touch the data dir, even with a conversation id.
	filepath.WalkDir(dir, func(path string, d os.DirEntry, err error) error {
		if err == nil && !d.IsDir() {
			t.Errorf("ephemeral chat wrote %s", path)
		}
		return nil
	})
}
