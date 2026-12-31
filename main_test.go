package main

import (
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
)

func TestHealthz(t *testing.T) {
	req := httptest.NewRequest(http.MethodGet, "/healthz", nil)
	w := httptest.NewRecorder()
	newMux().ServeHTTP(w, req)

	if w.Code != http.StatusOK {
		t.Fatalf("status = %d, want %d", w.Code, http.StatusOK)
	}
	if body := w.Body.String(); !strings.Contains(body, `"status":"ok"`) {
		t.Errorf("body = %q, want it to contain %q", body, `"status":"ok"`)
	}
}

func TestModelsPassthrough(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/models" {
			t.Errorf("path = %q, want /v1/models", r.URL.Path)
		}
		if auth := r.Header.Get("Authorization"); auth != "Bearer test-key" {
			t.Errorf("authorization = %q, want Bearer test-key", auth)
		}
		fmt.Fprint(w, `{"data":[{"id":"m1"}]}`)
	}))
	defer srv.Close()

	os.Setenv("API_BASE_URL", srv.URL+"/v1")
	os.Setenv("API_KEY", "test-key")
	defer os.Unsetenv("API_BASE_URL")
	defer os.Unsetenv("API_KEY")

	req := httptest.NewRequest(http.MethodGet, "/api/models", nil)
	w := httptest.NewRecorder()
	handleModels(w, req)

	if w.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200 (body %q)", w.Code, w.Body.String())
	}
	if body := w.Body.String(); !strings.Contains(body, `"id":"m1"`) {
		t.Errorf("body = %q, want upstream passthrough", body)
	}
}

func TestChatStreamsNormalizedEvents(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/chat/completions" {
			t.Errorf("path = %q, want /v1/chat/completions", r.URL.Path)
		}

		var payload map[string]any
		if err := json.NewDecoder(r.Body).Decode(&payload); err != nil {
			t.Errorf("decode upstream payload: %v", err)
		}
		if stream, _ := payload["stream"].(bool); !stream {
			t.Error("upstream request missing stream:true")
		}

		w.Header().Set("Content-Type", "text/event-stream")
		// The reasoning chunk also carries the duplicate "reasoning" field that
		// upstream sends alongside reasoning_content; only reasoning_content is mapped.
		fmt.Fprint(w, `data: {"choices":[{"delta":{"role":"assistant","content":""}}]}`+"\n\n")
		fmt.Fprint(w, `data: {"choices":[{"delta":{"reasoning_content":"think ","reasoning":"IGNORED"}}]}`+"\n\n")
		fmt.Fprint(w, `data: {"choices":[{"delta":{"content":"hi there"}}]}`+"\n\n")
		fmt.Fprint(w, `data: {"choices":[{"delta":{},"finish_reason":"stop"}]}`+"\n\n")
		fmt.Fprint(w, "data: [DONE]\n\n")
	}))
	defer srv.Close()

	body := `{"model":"m1","messages":[{"role":"user","content":"hello"}],"reasoning_effort":"low"}`
	req := httptest.NewRequest(http.MethodPost, "/api/chat", strings.NewReader(body))
	w := httptest.NewRecorder()
	handleChat(w, req, newStore(), srv.URL+"/v1", "test-key")

	if w.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200 (body %q)", w.Code, w.Body.String())
	}
	if ct := w.Header().Get("Content-Type"); ct != "text/event-stream" {
		t.Errorf("content-type = %q, want text/event-stream", ct)
	}
	if got := w.Header().Get("X-Accel-Buffering"); got != "no" {
		t.Errorf("X-Accel-Buffering = %q, want no", got)
	}

	out := w.Body.String()
	if !strings.Contains(out, `"content":"hi there"`) {
		t.Errorf("missing content delta in:\n%s", out)
	}
	if !strings.Contains(out, `"reasoning":"think`) {
		t.Errorf("missing reasoning delta in:\n%s", out)
	}
	if strings.Contains(out, "IGNORED") {
		t.Error("duplicate reasoning field leaked into events")
	}
	if n := strings.Count(out, "event: done"); n != 1 {
		t.Errorf("done events = %d, want exactly 1 (finish_reason + [DONE] deduped) in:\n%s", n, out)
	}
}

func TestChatStreamErrorOnTruncatedUpstream(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		flusher := w.(http.Flusher)
		fmt.Fprint(w, `data: {"choices":[{"delta":{"content":"partial "}}]}`+"\n\n")
		flusher.Flush()
		if hijacker, ok := w.(http.Hijacker); ok {
			conn, _, _ := hijacker.Hijack()
			conn.Close() // kill the stream mid-response without [DONE]
		}
	}))
	defer srv.Close()

	body := `{"model":"m1","messages":[{"role":"user","content":"hello"}]}`
	req := httptest.NewRequest(http.MethodPost, "/api/chat", strings.NewReader(body))
	w := httptest.NewRecorder()
	handleChat(w, req, newStore(), srv.URL+"/v1", "test-key")

	out := w.Body.String()
	if !strings.Contains(out, `event: error`) {
		t.Errorf("missing error event in:\n%s", out)
	}
	if strings.Contains(out, "event: done") {
		t.Error("done must not be emitted after a stream failure")
	}
}

func TestChatRejectsBadInput(t *testing.T) {
	cases := []struct{ name, body string }{
		{"invalid json", `{"model":`},
		{"missing model", `{"messages":[{"role":"user","content":"hi"}]}`},
		{"missing messages", `{"model":"m1"}`},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			req := httptest.NewRequest(http.MethodPost, "/api/chat", strings.NewReader(tc.body))
			w := httptest.NewRecorder()
			handleChat(w, req, newStore(), "http://127.0.0.1:1/v1", "k")
			if w.Code != http.StatusBadRequest {
				t.Fatalf("status = %d, want 400", w.Code)
			}
		})
	}
}

func TestIndexServed(t *testing.T) {
	req := httptest.NewRequest(http.MethodGet, "/", nil)
	w := httptest.NewRecorder()
	newMux().ServeHTTP(w, req)

	if w.Code != http.StatusOK {
		t.Fatalf("status = %d, want %d", w.Code, w.Code)
	}
	if ct := w.Header().Get("Content-Type"); !strings.Contains(ct, "text/html") {
		t.Errorf("content-type = %q, want text/html", ct)
	}
	if body := w.Body.String(); !strings.Contains(body, "Simple LLM Interface") {
		t.Error("index.html not served from embedded FS")
	}
}

func TestUploadAcceptsBase64(t *testing.T) {
	content := "hello world"
	b64 := base64.StdEncoding.EncodeToString([]byte(content))
	body := fmt.Sprintf(`{"name":"test.txt","mime":"text/plain","data":%q}`, b64)

	req := httptest.NewRequest(http.MethodPost, "/api/upload", strings.NewReader(body))
	w := httptest.NewRecorder()
	handleUpload(w, req)

	if w.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200 (body %q)", w.Code, w.Body.String())
	}

	var resp map[string]any
	if err := json.Unmarshal(w.Body.Bytes(), &resp); err != nil {
		t.Fatalf("decode response: %v", err)
	}

	id, _ := resp["id"].(string)
	if id == "" {
		t.Fatal("missing id in upload response")
	}

	name, _ := resp["name"].(string)
	if name != "test.txt" {
		t.Errorf("name = %q, want test.txt", name)
	}

	isText, _ := resp["is_text"].(bool)
	if !isText {
		t.Error("is_text should be true for text/plain")
	}

	// Verify upload is consumable by chat handler.
	uploadID := id
	chatBody := fmt.Sprintf(`{"model":"m1","messages":[{"role":"user","content":"describe"}],"attachment_ids":[%q]}`, uploadID)
	fakeUpstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var payload map[string]any
		json.NewDecoder(r.Body).Decode(&payload)
		msgs := payload["messages"].([]interface{})
		userMsg := msgs[len(msgs)-1].(map[string]interface{})
		parts := userMsg["content"].([]interface{})

		if len(parts) < 2 {
			t.Errorf("expected 2 parts (text + attachment), got %d", len(parts))
		}
	}))
	defer fakeUpstream.Close()

	chatReq := httptest.NewRequest(http.MethodPost, "/api/chat", strings.NewReader(chatBody))
	chatW := httptest.NewRecorder()
	handleChat(chatW, chatReq, newStore(), fakeUpstream.URL+"/v1", "test")

	if chatW.Code != http.StatusOK {
		t.Fatalf("chat after upload failed: status = %d (body %q)", chatW.Code, chatW.Body.String())
	}
}

func TestUploadRejectsBadInput(t *testing.T) {
	cases := []struct{ name, body string }{
		{"invalid json", `{"name":`},
		{"missing data", `{"name":"x","mime":"text/plain"}`},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			req := httptest.NewRequest(http.MethodPost, "/api/upload", strings.NewReader(tc.body))
			w := httptest.NewRecorder()
			handleUpload(w, req)
			if w.Code != http.StatusBadRequest {
				t.Fatalf("status = %d, want 400", w.Code)
			}
		})
	}
}
