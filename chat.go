package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"net/http"
	"os"
	"strings"
	"time"
)

// defaultAPIKey is the key from README.md; overridable via RADIANCE_API_KEY.
const defaultAPIKey = "REMOVED_API_KEY"

var validEfforts = map[string]bool{
	"none": true, "minimal": true, "low": true, "medium": true, "high": true, "xhigh": true,
}

// fetchModels queries the upstream /models endpoint and returns the raw JSON body.
func fetchModels(ctx context.Context, baseURL, apiKey string) (int, []byte, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, baseURL+"/models", nil)
	if err != nil {
		return 0, nil, err
	}
	req.Header.Set("Authorization", "Bearer "+apiKey)

	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return 0, nil, err
	}
	defer resp.Body.Close()

	body, err := io.ReadAll(resp.Body)
	if err != nil {
		return resp.StatusCode, nil, err
	}
	return resp.StatusCode, body, nil
}

func handleModels(w http.ResponseWriter, r *http.Request) {
	baseURL := envOr("RADIANCE_BASE_URL", "http://localhost:8000/v1")
	apiKey := os.Getenv("RADIANCE_API_KEY")
	if apiKey == "" {
		apiKey = defaultAPIKey
	}

	status, body, err := fetchModels(r.Context(), baseURL, apiKey)
	if err != nil {
		log.Printf("/api/models: upstream error: %v", err)
		http.Error(w, `{"error":"upstream unreachable"}`, http.StatusBadGateway)
		return
	}

	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	w.Write(body)
}

type chatRequest struct {
	Model           string    `json:"model"`
	Messages        []message `json:"messages"`
	ConversationID  string    `json:"conversation_id,omitempty"`
	ReasoningEffort string    `json:"reasoning_effort,omitempty"`
	AttachmentIDs   []string  `json:"attachment_ids,omitempty"`
}

type message struct {
	Role    string      `json:"role"`
	Content interface{} `json:"content"` // string, or []map for multimodal parts
}

type upstreamChunk struct {
	Choices []struct {
		Delta struct {
			Content          string `json:"content"`
			ReasoningContent string `json:"reasoning_content"`
		} `json:"delta"`
		FinishReason *string `json:"finish_reason"`
	} `json:"choices"`
}

func handleChat(w http.ResponseWriter, r *http.Request, st *store, baseURL, apiKey string) {
	if apiKey == "" {
		apiKey = defaultAPIKey
	}

	var req chatRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		http.Error(w, `{"error":"invalid json"}`, http.StatusBadRequest)
		return
	}

	if req.Model == "" || len(req.Messages) == 0 {
		http.Error(w, `{"error":"model and messages required"}`, http.StatusBadRequest)
		return
	}

	if err := attachUploads(&req); err != nil {
		http.Error(w, fmt.Sprintf(`{"error":%q}`, err.Error()), http.StatusBadRequest)
		return
	}

	// Persistence only when both a valid client id and a path-safe conversation id
	// are present; otherwise the turn is ephemeral (nothing touches the data dir).
	cid := clientID(r)
	convID := strings.TrimSpace(req.ConversationID)
	if convID != "" && !validID(convID) {
		http.Error(w, `{"error":"invalid conversation_id"}`, http.StatusBadRequest)
		return
	}
	persist := cid != "" && convID != ""

	// The client sends only the newest user message(s); stored history is injected
	// server-side so upstream always sees the full thread.
	var history []message
	isNewConv := false
	if persist {
		if conv, ok := st.load(cid, convID); ok {
			for _, m := range conv.Messages {
				history = append(history, message{Role: m.Role, Content: m.Content})
			}
			// A record pre-created by the "New chat" button exists but has no
			// messages yet — its first turn still counts as new.
			isNewConv = len(conv.Messages) == 0
		} else {
			isNewConv = true // first turn of a fresh thread
		}
	}
	upstreamMsgs := make([]message, 0, len(history)+len(req.Messages))
	upstreamMsgs = append(upstreamMsgs, history...)
	upstreamMsgs = append(upstreamMsgs, req.Messages...)

	payload := map[string]interface{}{
		"model":    req.Model,
		"messages": upstreamMsgs,
		"stream":   true,
	}
	if req.ReasoningEffort != "" && validEfforts[req.ReasoningEffort] {
		payload["reasoning_effort"] = req.ReasoningEffort
	}

	body, err := json.Marshal(payload)
	if err != nil {
		http.Error(w, `{"error":"internal"}`, http.StatusInternalServerError)
		return
	}

	upstreamURL := baseURL + "/chat/completions"
	upReq, err := http.NewRequestWithContext(r.Context(), http.MethodPost, upstreamURL, bytes.NewReader(body))
	if err != nil {
		log.Printf("/api/chat: bad upstream request: %v", err)
		http.Error(w, `{"error":"bad request"}`, http.StatusBadRequest)
		return
	}
	upReq.Header.Set("Authorization", "Bearer "+apiKey)
	upReq.Header.Set("Content-Type", "application/json")

	resp, err := http.DefaultClient.Do(upReq)
	if err != nil {
		log.Printf("/api/chat: upstream error: %v", err)
		http.Error(w, `{"error":"upstream unreachable"}`, http.StatusBadGateway)
		return
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		bodyBytes, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
		log.Printf("/api/chat: upstream returned %d: %s", resp.StatusCode, strings.TrimSpace(string(bodyBytes)))
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(resp.StatusCode)
		fmt.Fprintf(w, `{"error":"upstream error %d"}`, resp.StatusCode)
		return
	}

	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	w.WriteHeader(http.StatusOK)

	scanner := bufio.NewScanner(resp.Body)
	scanner.Buffer(make([]byte, 0, 64*1024), 1024*1024)

	flusher := w.(http.Flusher)
	var reply strings.Builder // accumulated assistant text for persistence

	for scanner.Scan() {
		line := scanner.Text()
		if !strings.HasPrefix(line, "data: ") {
			continue
		}
		data := strings.TrimPrefix(line, "data: ")
		if data == "[DONE]" {
			break // the single done event is emitted after persistence, below
		}

		var chunk upstreamChunk
		if err := json.Unmarshal([]byte(data), &chunk); err != nil {
			log.Printf("/api/chat: bad chunk json: %v", err)
			continue
		}

		if len(chunk.Choices) == 0 {
			continue
		}

		delta := chunk.Choices[0].Delta
		if delta.Content != "" {
			reply.WriteString(delta.Content)
		}
		hasContent := delta.Content != "" || delta.ReasoningContent != ""

		if hasContent {
			eventData, _ := json.Marshal(map[string]string{
				"content":   delta.Content,
				"reasoning": delta.ReasoningContent,
			})
			fmt.Fprintf(w, "event: delta\ndata: %s\n\n", eventData)
			flusher.Flush()
		}

		if chunk.Choices[0].FinishReason != nil {
			break // the single done event is emitted after persistence, below
		}
	}

	if err := scanner.Err(); err != nil {
		// Stream died mid-response (headers already sent, so we can only signal
		// via an SSE error event instead of an HTTP status).
		log.Printf("/api/chat: scanner error: %v", err)
		eventData, _ := json.Marshal(map[string]string{"error": "upstream stream failed"})
		fmt.Fprintf(w, "event: error\ndata: %s\n\n", eventData)
		flusher.Flush()
		return
	}

	if persist {
		// Persist only the new user messages + this reply; history is already on disk.
		// Runs even after an aborted stream so partial turns are not lost.
		if _, err := st.appendTurn(cid, convID, req.Model, req.Messages, reply.String()); err != nil {
			log.Printf("/api/chat: persist turn: %v", err)
		} else if isNewConv {
			// Title refresh happens in the background so it never delays "done";
			// the UI already shows the derived title and picks up the model's
			// version on its next sidebar load.
			go generateTitle(st, baseURL, apiKey, cid, convID, req.Model, firstUserText(req.Messages), reply.String())
		}
	}

	// Tell the client a background title rewrite may still land after this stream
	// closes, so it can poll for the final sidebar title instead of keeping the
	// derived first-message one.
	if persist && isNewConv {
		eventData, _ := json.Marshal(map[string]any{"title_pending": true})
		fmt.Fprintf(w, "event: meta\ndata: %s\n\n", eventData)
	}

	// Done is emitted only after the turn is persisted, so a client that refreshes
	// its conversation list on "done" always sees the new title/messages.
	fmt.Fprintf(w, "event: done\ndata: {}\n\n")
	flusher.Flush()
}

func firstUserText(msgs []message) string {
	for _, m := range msgs {
		if m.Role == "user" {
			return contentToString(m.Content)
		}
	}
	return ""
}

// truncateRunes clips s to at most n runes without splitting a character.
func truncateRunes(s string, n int) string {
	r := []rune(s)
	if len(r) <= n {
		return s
	}
	return string(r[:n]) + "..."
}

// generateTitle asks the model to summarize the first exchange into a short
// sidebar title and rewrites the conversation's Title field. Runs in its own
// goroutine with its own context: it must survive the chat handler returning,
// and a failure only leaves the derived (first-message) title in place.
func generateTitle(st *store, baseURL, apiKey, clientID, convID, model, userText, assistantReply string) {
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()

	prompt := "Summarize the following conversation as a short title (max 6 words, no quotes or punctuation at the ends). Reply with only the title.\n\n"
	prompt += "User: " + truncateRunes(userText, 1000)
	if reply := strings.TrimSpace(assistantReply); reply != "" {
		prompt += "\nAssistant: " + truncateRunes(reply, 500)
	}

	body, err := json.Marshal(map[string]any{
		"model":    model,
		"messages": []message{{Role: "user", Content: prompt}},
	})
	if err != nil {
		log.Printf("title %s: marshal: %v", convID, err)
		return
	}

	url := baseURL + "/chat/completions"
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, url, bytes.NewReader(body))
	if err != nil {
		log.Printf("title %s: request: %v", convID, err)
		return
	}
	req.Header.Set("Authorization", "Bearer "+apiKey)
	req.Header.Set("Content-Type", "application/json")

	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		log.Printf("title %s: upstream error: %v", convID, err)
		return
	}
	defer resp.Body.Close()

	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 64*1024))
	if resp.StatusCode != http.StatusOK {
		log.Printf("title %s: upstream returned %d", convID, resp.StatusCode)
		return
	}

	var result struct {
		Choices []struct {
			Message struct {
				Content string `json:"content"`
			} `json:"message"`
		} `json:"choices"`
	}
	if err := json.Unmarshal(raw, &result); err != nil || len(result.Choices) == 0 {
		log.Printf("title %s: bad upstream response: %v", convID, err)
		return
	}

	title := strings.TrimSpace(strings.NewReplacer("\n", " ", "\r", " ", "\t", " ").Replace(result.Choices[0].Message.Content))
	title = strings.Trim(title, `"'`)
	if r := []rune(title); len(r) > 60 {
		title = string(r[:57]) + "..."
	}
	if title == "" {
		return
	}

	conv, ok := st.load(clientID, convID)
	if !ok {
		log.Printf("title %s: conversation not found", convID)
		return
	}
	conv.Title = title
	if err := st.save(clientID, conv); err != nil {
		log.Printf("title %s: save: %v", convID, err)
	} else {
		log.Printf("title %s: set to %q", convID, title)
	}
}

// Attachments are folded into the last user message:
//   - images become OpenAI-style image_url data-URI parts (all upstream models report vision)
//   - text files inline as a fenced block in a text part
//
// Non-image non-text attachments are dropped (extraction deferred to v2).
func attachUploads(req *chatRequest) error {
	if len(req.AttachmentIDs) == 0 {
		return nil
	}

	parts := make([]interface{}, 0, len(req.AttachmentIDs)+1)
	for i, id := range req.AttachmentIDs {
		u, ok := takeUpload(id)
		if !ok {
			return fmt.Errorf("attachment %d not found or expired", i+1)
		}

		switch {
		case strings.HasPrefix(u.Mime, "image/"):
			parts = append(parts, map[string]any{
				"type":      "image_url",
				"image_url": map[string]string{"url": fmt.Sprintf("data:%s;base64,%s", u.Mime, base64.StdEncoding.EncodeToString(u.Data))},
			})
		case u.IsText:
			parts = append(parts, map[string]any{
				"type": "text",
				"text": fmt.Sprintf("\n\nAttachment: %s\n```\n%s\n```", u.Name, string(u.Data)),
			})
		default:
			log.Printf("/api/chat: dropping unsupported attachment %q (%s)", u.Name, u.Mime)
		}
	}

	if len(parts) == 0 {
		return nil
	}

	for i := len(req.Messages) - 1; i >= 0; i-- {
		if req.Messages[i].Role != "user" {
			continue
		}
		parts = append([]interface{}{map[string]any{"type": "text", "text": req.Messages[i].Content}}, parts...)
		req.Messages[i].Content = parts
		break
	}

	return nil
}
