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
)

const (
	testClientID = "3fa85f64-5717-4562-b3fc-2c963f66afa6"
	testConvID   = "d5e0b3c4-1111-2222-3333-444455556666"
)

// fakeUpstream records every request payload and replies with a tiny SSE stream.
func fakeUpstream(t *testing.T, payloads chan<- map[string]any) *httptest.Server {
	t.Helper()
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var payload map[string]any
		json.NewDecoder(r.Body).Decode(&payload)
		payloads <- payload
		w.Header().Set("Content-Type", "text/event-stream")
		fmt.Fprint(w, `data: {"choices":[{"delta":{"content":"reply text"}}]}`+"\n\n")
		fmt.Fprint(w, `data: {"choices":[{"delta":{},"finish_reason":"stop"}]}`+"\n\n")
		fmt.Fprint(w, "data: [DONE]\n\n")
	}))
}

func doChat(t *testing.T, mux *http.ServeMux, body, clientID string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(http.MethodPost, "/api/chat", strings.NewReader(body))
	if clientID != "" {
		req.Header.Set("X-Client-ID", clientID)
	}
	w := httptest.NewRecorder()
	mux.ServeHTTP(w, req)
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
	if conv.Title != "hello world" {
		t.Errorf("title = %q, want %q (derived from first user message)", conv.Title, "hello world")
	}
	if conv.CreatedAt.IsZero() || conv.UpdatedAt.IsZero() {
		t.Error("timestamps not set")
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
	if len(listResp.Conversations) != 1 || listResp.Conversations[0].ID != testConvID || listResp.Conversations[0].Title != "hello world" {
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
