package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"math"
	"net/http"
	"os"
	"simple-llm-interface/tools"
	"simple-llm-interface/util"
	"slices"
	"strings"
	"time"
)

// maxChatBodyBytes caps a chat request. The browser only sends the newest message
// plus attachment ids, so this is generous for pasted text.
const maxChatBodyBytes = 4 << 20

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
	baseURL := util.EnvOr("API_BASE_URL", "http://localhost:8000/v1")
	apiKey := os.Getenv("API_KEY")

	if canWake() && dialServer(r.Context(), baseURL, wakeProbe) != nil {
		if body, ok := savedModelList(); ok {
			w.Header().Set("Content-Type", "application/json")
			w.Write(body)
			return
		}
	}
	status, body, err := fetchModels(r.Context(), baseURL, apiKey)
	if err == nil && status == http.StatusOK && canWake() {
		saveModelList(body)
	}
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
	// RegenerateTurn asks for a new reply to a stored user message, by its 1-based
	// number, instead of adding a turn; Messages is ignored. Everything after that
	// message is replaced.
	RegenerateTurn int `json:"regenerate_turn,omitempty"`
	// SeenTurns is how many user messages the browser shows, so that an outdated
	// view can't drop turns the user hasn't seen. 0 means RegenerateTurn is the last.
	SeenTurns int `json:"seen_turns,omitempty"`
	// WebSearch lets the model search the web and read pages before it answers.
	WebSearch bool `json:"web_search,omitempty"`
}

type message struct {
	Role    string      `json:"role"`
	Content interface{} `json:"content"` // string, or []map for multimodal parts
	// Reasoning is stored so thinking blocks survive a reload; it is display-only
	// and never sent back upstream.
	Reasoning string `json:"reasoning,omitempty"`
	// Files were sent with a user message. Upstream gets them through userContent.
	Files []storedFile `json:"files,omitempty"`
	// LostImages marks a user message from before files were stored: its images are
	// gone, so its reply can't be regenerated faithfully.
	LostImages bool `json:"lost_images,omitempty"`
	// Steps are the tool calls behind an assistant reply. They live inside the reply
	// so that a turn stays one user and one assistant message; tools.ToolMessages expands
	// them for upstream.
	Steps []tools.Step `json:"steps,omitempty"`
	// Time is when a user message arrived or a reply was finished. Messages from
	// before this was recorded have none.
	Time time.Time `json:"time,omitzero"`
	// DurationMS is how long a reply took, from request to last word, so including
	// searches and loading the model.
	DurationMS int64 `json:"duration_ms,omitempty"`
	// ReasoningMS is how much of that went into thinking, over all rounds.
	ReasoningMS int64 `json:"reasoning_ms,omitempty"`
	// TokensPerSecond is the model's writing speed as reported upstream, thinking
	// included. Unknown for a stopped reply. Stored only, not shown.
	TokensPerSecond float64 `json:"tokens_per_second,omitempty"`
	// ContextTokens is how much of the model's context was in use after the turn's
	// last model call that reported it: the whole prompt plus what the model wrote.
	ContextTokens int `json:"context_tokens,omitempty"`
}

// genTimings counts the tokens a model read and wrote, and the time writing took.
type genTimings struct {
	Tokens int     `json:"predicted_n"`
	MS     float64 `json:"predicted_ms"`
	Prompt int     `json:"prompt_n"` // without the part reused from the cache
	Cached int     `json:"cache_n"`
}

// contextTokens returns the context in use after the call, or 0 when unknown.
func (g genTimings) contextTokens() int {
	if g.Prompt+g.Cached <= 0 {
		return 0
	}
	return g.Cached + g.Prompt + g.Tokens
}

// perSecond returns the speed rounded to one decimal, or 0 when unknown.
func (g genTimings) perSecond() float64 {
	if g.Tokens <= 0 || g.MS <= 0 {
		return 0
	}
	return math.Round(float64(g.Tokens)/g.MS*10000) / 10
}

type upstreamChunk struct {
	Error   json.RawMessage `json:"error"` // some failures arrive in-stream after a 200
	Choices []struct {
		Delta struct {
			Content          string `json:"content"`
			ReasoningContent string `json:"reasoning_content"`
			ToolCalls        []struct {
				Index    int    `json:"index"`
				ID       string `json:"id"`
				Function struct {
					Name      string `json:"name"`
					Arguments string `json:"arguments"`
				} `json:"function"`
			} `json:"tool_calls"`
		} `json:"delta"`
		FinishReason *string `json:"finish_reason"`
	} `json:"choices"`
	Timings genTimings `json:"timings"` // comes with the finish reason
}

func handleChat(w http.ResponseWriter, r *http.Request, st *store, baseURL, apiKey string) {
	started := time.Now()
	var req chatRequest
	r.Body = http.MaxBytesReader(w, r.Body, maxChatBodyBytes)
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		if isTooLarge(err) {
			http.Error(w, `{"error":"message too large"}`, http.StatusRequestEntityTooLarge)
			return
		}
		http.Error(w, `{"error":"invalid json"}`, http.StatusBadRequest)
		return
	}

	regenerate := req.RegenerateTurn != 0
	if regenerate {
		req.Messages, req.AttachmentIDs = nil, nil // the stored turn is reused as is
	}
	if req.Model == "" || (len(req.Messages) == 0 && !regenerate) {
		http.Error(w, `{"error":"model and messages required"}`, http.StatusBadRequest)
		return
	}

	for i := range req.Messages {
		req.Messages[i].Reasoning = "" // storage-only fields, never forwarded
		req.Messages[i].LostImages = false
		req.Messages[i].Files = nil // set from AttachmentIDs only
		req.Messages[i].Steps = nil
		req.Messages[i].Time = started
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
	var stored []message
	var pages tools.PageReader
	var replaced []message // the reply being regenerated and all that follows it
	isNewConv := false
	existed := false // lets the save tell "first turn" apart from "deleted mid-stream"
	if regenerate && !persist {
		http.Error(w, `{"error":"regenerating needs a saved conversation"}`, http.StatusBadRequest)
		return
	}
	if persist {
		if conv, ok := st.load(cid, convID); ok {
			existed = true
			if regenerate {
				if reason := cannotRegenerate(conv.Messages, req.RegenerateTurn, req.SeenTurns); reason != "" {
					http.Error(w, fmt.Sprintf(`{"error":%q}`, reason), http.StatusConflict)
					return
				}
				end := turnEnd(conv.Messages, req.RegenerateTurn)
				conv.Messages, replaced = conv.Messages[:end], conv.Messages[end:]
			}
			stored = conv.Messages
			// A record pre-created by the "New chat" button exists but has no
			// messages yet — its first turn still counts as new.
			isNewConv = len(conv.Messages) == 0
		} else if regenerate {
			http.Error(w, `{"error":"conversation not found"}`, http.StatusNotFound)
			return
		} else {
			isNewConv = true // first turn of a fresh thread
		}
	}
	var upstreamMsgs []any
	if req.WebSearch {
		upstreamMsgs = append(upstreamMsgs, message{Role: "system", Content: tools.SearchPrompt(time.Now())})
	}
	thread := append(slices.Clone(stored), req.Messages...)
	old := oldImages(thread)
	titleText := "" // what the model bases the title on
	for i, m := range thread {
		content := m.Content
		if m.Role == "user" {
			content = userContent(m, old, func(id string) ([]byte, error) { return st.readFile(cid, convID, id) })
			text := contentToString(content)
			pages.Note(text)
			if titleText == "" {
				if titleText = text; text == "" {
					titleText = m.titleText()
				}
			}
		}
		for _, s := range m.Steps {
			pages.NoteStep(s)
		}
		// Only the latest reply keeps its pages in full. It is the last stored message,
		// or the one before that when regenerating.
		if i < len(stored)-2 {
			m.Steps = tools.ClipOldPages(m.Steps)
		}
		upstreamMsgs = append(upstreamMsgs, tools.ToolMessages(m.Steps)...)
		upstreamMsgs = append(upstreamMsgs, message{Role: m.Role, Content: content})
	}

	payload := map[string]any{"model": req.Model, "stream": true}
	if req.ReasoningEffort != "" && validEfforts[req.ReasoningEffort] {
		payload["reasoning_effort"] = req.ReasoningEffort
	}
	flusher := w.(http.Flusher)
	var reply, reasoning strings.Builder // accumulated over all rounds for persistence
	var steps []tools.Step
	var speed genTimings // summed over all rounds
	contextTokens := 0   // of the latest round, whose prompt includes the earlier ones
	// Thinking lasts from the first thought until text or a tool call follows. The
	// browser times it by the same rule, so its number doesn't change on a reload.
	var thinkingSince time.Time
	var thinkingTime time.Duration
	stopThinking := func() {
		if !thinkingSince.IsZero() {
			thinkingTime += time.Since(thinkingSince)
			thinkingSince = time.Time{}
		}
	}
	streamErr := "" // failure to report to the browser
	searching := req.WebSearch
	streaming := false // once the reply has begun, failures can only go into it
	startStream := func() {
		if !streaming {
			streaming = true
			w.Header().Set("Content-Type", "text/event-stream")
			w.Header().Set("Cache-Control", "no-cache")
			w.Header().Set("X-Accel-Buffering", "no") // or nginx, such as DSM's reverse proxy, holds replies back
			w.WriteHeader(http.StatusOK)
		}
	}

	err := ensureAwake(r.Context(), baseURL, func() {
		startStream()
		sendEvent(w, "waking", map[string]any{"waking": true})
		flusher.Flush()
	})
	if err != nil {
		startStream()
		streamErr = err.Error()
	}

	// Each round is one model call. The model may ask for tools, whose results go
	// into the next round.
	for round := 1; streamErr == ""; round++ {
		offered, choice := []any{tools.CalcTool, tools.DateTool}, "auto"
		if searching {
			offered = append(offered, tools.SearchTool, tools.FetchTool, tools.WeatherTool, tools.TransitTool())
			if round == 1 {
				offered, choice = append(offered, tools.DirectTool), "required"
			}
		}
		if choice != "required" {
			offered = append(offered, tools.WidgetTool)
		}
		if round == tools.MaxToolRounds {
			choice = "none"
		}
		payload["tools"], payload["tool_choice"] = offered, choice
		payload["messages"] = upstreamMsgs
		resp, err := postChat(r.Context(), baseURL, apiKey, payload)
		if err != nil {
			log.Printf("/api/chat: upstream error: %v", err)
			if !streaming {
				http.Error(w, `{"error":"upstream unreachable"}`, http.StatusBadGateway)
				return
			}
			streamErr = "upstream unreachable"
			break
		}
		if resp.StatusCode != http.StatusOK {
			bodyBytes, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
			resp.Body.Close()
			log.Printf("/api/chat: upstream returned %d: %s", resp.StatusCode, strings.TrimSpace(string(bodyBytes)))
			if !streaming {
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(resp.StatusCode)
				fmt.Fprintf(w, `{"error":"upstream error %d"}`, resp.StatusCode)
				return
			}
			streamErr = fmt.Sprintf("upstream error %d", resp.StatusCode)
			break
		}
		startStream()

		var roundText, roundReasoning strings.Builder
		var calls []tools.Call
		var timings genTimings
		calls, timings, streamErr = readChatStream(resp.Body, func(content, thought string) {
			if thought != "" && thinkingSince.IsZero() {
				thinkingSince = time.Now()
			}
			if content != "" {
				stopThinking()
			}
			// Text from separate rounds must not run together.
			if content != "" && roundText.Len() == 0 && reply.Len() > 0 {
				content = "\n\n" + content
			}
			if thought != "" && roundReasoning.Len() == 0 && reasoning.Len() > 0 {
				thought = "\n\n" + thought
			}
			roundText.WriteString(content)
			reply.WriteString(content)
			roundReasoning.WriteString(thought)
			reasoning.WriteString(thought)
			sendEvent(w, "delta", map[string]any{"content": content, "reasoning": thought})
			flusher.Flush()
		})
		resp.Body.Close()
		speed.Tokens += timings.Tokens
		speed.MS += timings.MS
		if n := timings.contextTokens(); n > 0 {
			contextTokens = n
			sendEvent(w, "context", map[string]any{"context_tokens": n})
			flusher.Flush()
		}
		if streamErr != "" || len(calls) == 0 {
			break
		}
		if searching && round == 1 {
			if calls = tools.WithoutDirect(calls); len(calls) == 0 {
				searching = false
				continue
			}
		}
		if round >= tools.MaxToolRounds {
			if strings.TrimSpace(reply.String()) == "" {
				streamErr = "the model did not write an answer"
			}
			break
		}

		stopThinking()
		done := tools.RunCalls(r.Context(), &pages, round, calls, func(step tools.Step, finished bool) {
			event := map[string]any{
				"id": step.ID, "name": step.Name, "arguments": step.Arguments,
				"done": finished, "failed": step.Failed, "sources": step.Sources,
				"duration_ms": step.DurationMS,
			}
			if step.Name == tools.CalcToolName || step.Name == tools.DateToolName {
				event["result"] = step.Result // short, unlike pages and search results
			}
			if step.Widget != nil {
				event["widget"] = step.Widget
			}
			sendEvent(w, "tool", map[string]any{"tool": event})
			flusher.Flush()
		})
		if r.Context().Err() != nil {
			streamErr = "stopped"
			break
		}
		steps = append(steps, done...)
		msgs := tools.ToolMessages(done)
		// Within a turn the model gets its own words and thoughts back.
		first := msgs[0].(map[string]any)
		if roundText.Len() > 0 {
			first["content"] = strings.TrimSpace(roundText.String())
		}
		if roundReasoning.Len() > 0 {
			first["reasoning_content"] = strings.TrimSpace(roundReasoning.String())
		}
		if round == tools.MaxToolRounds-1 {
			last := msgs[len(msgs)-1].(map[string]any)
			last["content"] = last["content"].(string) + tools.LastRoundNote
		}
		upstreamMsgs = append(upstreamMsgs, msgs...)
	}
	stopThinking()
	if streamErr != "" {
		log.Printf("/api/chat: incomplete stream: %s", streamErr)
	}

	// A stopped or broken stream still keeps whatever text arrived. With no reply
	// text at all, a failed turn is not saved and its uploads are kept: the browser
	// puts the prompt back in the composer so it can be sent again.
	if streamErr == "" || reply.Len() > 0 {
		dropUploads(req.AttachmentIDs)

		if persist {
			var err error
			finished := time.Now()
			answer := message{
				Content: reply.String(), Reasoning: reasoning.String(), Steps: steps,
				Time: finished, DurationMS: finished.Sub(started).Milliseconds(), TokensPerSecond: speed.perSecond(),
				ReasoningMS: thinkingTime.Milliseconds(), ContextTokens: contextTokens,
			}
			if regenerate {
				err = st.replaceReply(cid, convID, req.Model, req.RegenerateTurn, replaced, answer)
			} else {
				// Persist only the new user messages + this reply; history is already on disk.
				err = st.appendTurn(cid, convID, req.Model, req.Messages, answer, existed)
			}
			switch {
			case errors.Is(err, errNoConversation):
				log.Printf("/api/chat: conversation %s deleted mid-stream, turn dropped", convID)
			case err != nil:
				log.Printf("/api/chat: persist turn: %v", err)
				sendEvent(w, "warning", map[string]any{"warning": "This reply could not be saved and will be gone after a reload."})
			case isNewConv:
				// Title refresh happens in the background so it never delays "done".
				// The meta event tells the client a rewrite may still land after this
				// stream closes, so it can poll for the final sidebar title.
				go generateTitle(st, baseURL, apiKey, cid, convID, req.Model, titleText, reply.String())
				sendEvent(w, "meta", map[string]any{"title_pending": true})
			}
		}
	}

	// Done/error is emitted only after the turn is persisted, so a client that
	// refreshes its conversation list afterwards always sees the new messages.
	// Headers are already sent, so failures can only be signalled in-stream.
	if streamErr != "" {
		sendEvent(w, "error", map[string]any{"error": streamErr})
	} else {
		sendEvent(w, "done", map[string]any{})
	}
	flusher.Flush()
}

// postChat sends one streaming completion request; the caller closes the body.
func postChat(ctx context.Context, baseURL, apiKey string, payload map[string]any) (*http.Response, error) {
	body, err := json.Marshal(payload)
	if err != nil {
		return nil, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, baseURL+"/chat/completions", bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Authorization", "Bearer "+apiKey)
	req.Header.Set("Content-Type", "application/json")
	return http.DefaultClient.Do(req)
}

// readChatStream reads one upstream reply, passing text on as it arrives. It
// returns the tool calls the model asked for, the timings if upstream gave any, and
// why the stream failed or "".
func readChatStream(body io.Reader, onDelta func(content, reasoning string)) (calls []tools.Call, timings genTimings, streamErr string) {
	scanner := bufio.NewScanner(body)
	scanner.Buffer(make([]byte, 0, 64*1024), 1024*1024)
	position := map[int]int{} // upstream call index -> position in calls

	for scanner.Scan() {
		data, ok := strings.CutPrefix(scanner.Text(), "data: ")
		if !ok {
			continue
		}
		if data == "[DONE]" {
			return calls, timings, ""
		}

		var chunk upstreamChunk
		if err := json.Unmarshal([]byte(data), &chunk); err != nil {
			log.Printf("/api/chat: bad chunk json: %v", err)
			continue
		}
		if msg := upstreamErrorText(chunk.Error); msg != "" {
			return nil, timings, "upstream error: " + msg
		}
		if chunk.Timings.Tokens > 0 {
			timings = chunk.Timings
		}
		if len(chunk.Choices) == 0 {
			continue
		}

		delta := chunk.Choices[0].Delta
		if delta.Content != "" || delta.ReasoningContent != "" {
			onDelta(delta.Content, delta.ReasoningContent)
		}
		for _, part := range delta.ToolCalls {
			i, known := position[part.Index]
			if !known {
				i = len(calls)
				position[part.Index] = i
				calls = append(calls, tools.Call{})
			}
			if part.ID != "" {
				calls[i].ID = part.ID
			}
			if part.Function.Name != "" {
				calls[i].Name = part.Function.Name
			}
			calls[i].Arguments += part.Function.Arguments
		}
		if chunk.Choices[0].FinishReason != nil {
			return calls, timings, ""
		}
	}

	// Upstream died, closed early, or the browser went away (Stop / reload).
	if err := scanner.Err(); err != nil {
		log.Printf("/api/chat: scanner error: %v", err)
		return nil, timings, "upstream stream failed"
	}
	return nil, timings, "upstream closed the stream early"
}

// cannotRegenerate explains why the reply to user message number turn can't be
// redone, or returns "" when it can: the browser must have seen every turn (see
// SeenTurns), and the message must not have lost its images. The oldest records
// lack the LostImages mark, but a message with neither text nor files had images.
func cannotRegenerate(msgs []message, turn, seen int) string {
	if seen == 0 {
		seen = turn
	}
	end := turnEnd(msgs, turn)
	if end < 0 || countUserMessages(msgs) != seen {
		return "this chat changed since it was opened; reopen it and try again"
	}
	if m := msgs[end-1]; m.LostImages || contentToString(m.Content) == "" && len(m.Files) == 0 {
		return "the images sent with this message are no longer available; send it again instead"
	}
	return ""
}

// turnEnd returns the index just after user message number turn, where its reply
// belongs, or -1 when there is no such message.
func turnEnd(msgs []message, turn int) int {
	for i, m := range msgs {
		if m.Role == "user" {
			if turn--; turn == 0 {
				return i + 1
			}
		}
	}
	return -1
}

func countUserMessages(msgs []message) int {
	n := 0
	for _, m := range msgs {
		if m.Role == "user" {
			n++
		}
	}
	return n
}

func sendEvent(w io.Writer, event string, data map[string]any) {
	raw, _ := json.Marshal(data)
	fmt.Fprintf(w, "event: %s\ndata: %s\n\n", event, raw)
}

// upstreamErrorText extracts a message from an in-stream "error" value, which is
// either {"message": ...} or a bare string. Returns "" when there is no error.
func upstreamErrorText(raw json.RawMessage) string {
	if len(raw) == 0 || string(raw) == "null" {
		return ""
	}
	var obj struct {
		Message string `json:"message"`
	}
	if json.Unmarshal(raw, &obj) == nil && obj.Message != "" {
		return obj.Message
	}
	var s string
	if json.Unmarshal(raw, &s) == nil && s != "" {
		return s
	}
	return "unknown error"
}

func isTooLarge(err error) bool {
	var tooLarge *http.MaxBytesError
	return errors.As(err, &tooLarge)
}

// generateTitle asks the model to summarize the first exchange into a short
// sidebar title and rewrites the conversation's Title field. Runs in its own
// goroutine with its own context: it must survive the chat handler returning,
// and a failure only leaves the derived (first-message) title in place.
func generateTitle(st *store, baseURL, apiKey, clientID, convID, model, userText, assistantReply string) {
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()

	prompt := "Summarize the following conversation as a short title (max 6 words, no quotes or punctuation at the ends). Reply with only the title.\n\n"
	prompt += "User: " + util.TruncateRunes(userText, 1000)
	if reply := strings.TrimSpace(assistantReply); reply != "" {
		prompt += "\nAssistant: " + util.TruncateRunes(reply, 500)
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

	// Update under one lock: a turn saved since the request started must survive,
	// and a conversation deleted meanwhile must stay deleted.
	err = st.update(clientID, convID, true, func(conv *conversation) { conv.Title = title })
	if err != nil {
		log.Printf("title %s: save: %v", convID, err)
	} else {
		log.Printf("title %s: set to %q", convID, title)
	}
}
