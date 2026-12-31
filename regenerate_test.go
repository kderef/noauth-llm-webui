package main

import (
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"
)

const goodSSE = `data: {"choices":[{"delta":{"content":"new reply","reasoning_content":"new thought"}}]}` + "\n\n" +
	`data: {"choices":[{"delta":{},"finish_reason":"stop"}]}` + "\n\n"

// seedChat stores two finished turns; last is the final user message.
func seedChat(t *testing.T, last message) *store {
	t.Helper()
	st := &store{dataDir: t.TempDir()}
	last.Role = "user"
	err := st.save(testClientID, &conversation{ID: testConvID, Title: "Kept", Messages: []message{
		{Role: "user", Content: "q1"}, {Role: "assistant", Content: "a1"},
		last, {Role: "assistant", Content: "a2", Reasoning: "old thought"},
	}})
	if err != nil {
		t.Fatal(err)
	}
	return st
}

func regenBody(turn int) string {
	return fmt.Sprintf(`{"model":"m2","conversation_id":%q,"regenerate_turn":%d}`, testConvID, turn)
}

func storedMessages(t *testing.T, st *store) []message {
	t.Helper()
	conv, ok := st.load(testClientID, testConvID)
	if !ok {
		t.Fatal("conversation is gone")
	}
	return conv.Messages
}

func TestRegenerateReplacesLastReply(t *testing.T) {
	payloads := make(chan map[string]any, 1)
	srv := fakeUpstream(t, payloads)
	defer srv.Close()
	st := seedChat(t, message{Content: "q2"})
	out := chatOnce(t, st, srv.URL, regenBody(2))
	if !strings.Contains(out, "event: done") || strings.Contains(out, "title_pending") {
		t.Errorf("unexpected events:\n%s", out)
	}
	sent, _ := (<-payloads)["messages"].([]any)
	if len(sent) != 3 || sent[2].(map[string]any)["content"] != "q2" {
		t.Errorf("upstream should get the thread up to the last question, got %v", sent)
	}
	msgs := storedMessages(t, st)
	if len(msgs) != 4 || msgs[1].Content != "a1" || msgs[2].Content != "q2" || msgs[3].Content != "reply text" || msgs[3].Reasoning != "" {
		t.Errorf("stored messages = %+v", msgs)
	}
}

func TestRegenerateKeepsOldReplyUntilTextArrives(t *testing.T) {
	cases := map[string]struct{ sse, want string }{
		"error first":    {`data: {"error":"boom"}` + "\n\n", "a2"},
		"reasoning only": {`data: {"choices":[{"delta":{"reasoning_content":"hm"}}]}` + "\n\n", "a2"},
		"empty reply":    {"data: [DONE]\n\n", "a2"},
		"cut off":        {`data: {"choices":[{"delta":{"content":"part"}}]}` + "\n\n", "part"},
		"complete":       {goodSSE, "new reply"},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			st := seedChat(t, message{Content: "q2"})
			chatOnce(t, st, streamUpstream(t, tc.sse, false).URL, regenBody(2))
			if msgs := storedMessages(t, st); len(msgs) != 4 || msgs[3].Content != tc.want {
				t.Errorf("stored messages = %+v, want last %q", msgs, tc.want)
			}
		})
	}
}

func TestRegenerateEarlierTurn(t *testing.T) {
	earlier := regenBody(1)[:len(regenBody(1))-1] + `,"seen_turns":%d}`
	cases := map[string]struct {
		sse  string
		seen int
		want []string
	}{
		"complete":      {goodSSE, 2, []string{"q1", "new reply"}},
		"failed":        {`data: {"error":"boom"}` + "\n\n", 2, []string{"q1", "a1", "q2", "a2"}},
		"outdated view": {goodSSE, 3, []string{"q1", "a1", "q2", "a2"}},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			st := seedChat(t, message{Content: "q2"})
			url := streamUpstream(t, tc.sse, false).URL
			h := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { handleChat(w, r, st, url, "k") })
			w := doChat(t, h, fmt.Sprintf(earlier, tc.seen), testClientID)
			if refused := w.Code == http.StatusConflict; refused != (tc.seen != 2) {
				t.Errorf("status = %d (%s)", w.Code, w.Body)
			}
			var got []string
			for _, m := range storedMessages(t, st) {
				got = append(got, contentToString(m.Content))
			}
			if !slices.Equal(got, tc.want) {
				t.Errorf("stored messages = %q, want %q", got, tc.want)
			}
		})
	}
}

// A turn whose reply came back empty is stored as a lone user message.
func TestRegenerateTurnWithoutReply(t *testing.T) {
	st := &store{dataDir: t.TempDir()}
	if err := st.save(testClientID, &conversation{ID: testConvID, Title: "Kept", Messages: []message{{Role: "user", Content: "q1"}}}); err != nil {
		t.Fatal(err)
	}
	chatOnce(t, st, streamUpstream(t, goodSSE, false).URL, regenBody(1))
	if msgs := storedMessages(t, st); len(msgs) != 2 || msgs[1].Content != "new reply" {
		t.Errorf("stored messages = %+v", msgs)
	}
}

func TestRegenerateRefusals(t *testing.T) {
	cases := map[string]struct {
		last message
		turn int
	}{
		"outdated view":      {message{Content: "q2"}, 1},
		"unsaved turn":       {message{Content: "q2"}, 3},
		"images":             {message{Content: "q2", LostImages: true}, 2},
		"images, old record": {message{Content: ""}, 2},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			st := seedChat(t, tc.last)
			h := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { handleChat(w, r, st, "http://127.0.0.1:1", "k") })
			if w := doChat(t, h, regenBody(tc.turn), testClientID); w.Code != http.StatusConflict {
				t.Errorf("status = %d, want 409 (%s)", w.Code, w.Body)
			}
			if msgs := storedMessages(t, st); msgs[3].Content != "a2" {
				t.Errorf("old reply changed: %+v", msgs)
			}
		})
	}
}

func TestReplaceReplyDetectsChanges(t *testing.T) {
	st := seedChat(t, message{Content: "q2"})
	old := storedMessages(t, st)[3:]
	if err := st.replaceReply(testClientID, testConvID, "m", 2, old, message{Content: "first"}); err != nil {
		t.Fatal(err)
	}
	// A second tab that started from the same old reply loses.
	if err := st.replaceReply(testClientID, testConvID, "m", 2, old, message{Content: "second"}); !errors.Is(err, errReplyChanged) {
		t.Errorf("err = %v, want errReplyChanged", err)
	}
	if msgs := storedMessages(t, st); msgs[3].Content != "first" {
		t.Errorf("stored messages = %+v", msgs)
	}
	if err := st.delete(testClientID, testConvID); err != nil {
		t.Fatal(err)
	}
	if err := st.replaceReply(testClientID, testConvID, "m", 2, old, message{Content: "x"}); !errors.Is(err, errNoConversation) {
		t.Errorf("deleted chat: err = %v", err)
	}
}

func TestImagesAreMarkedLost(t *testing.T) {
	for mime, want := range map[string]bool{"image/png": true, "text/plain": false} {
		_, id := upload(t, "f", mime, []byte("data"))
		st := &store{dataDir: t.TempDir()}
		srv := streamUpstream(t, goodSSE, false)
		chatOnce(t, st, srv.URL, chatBody(fmt.Sprintf(`,"attachment_ids":[%q]`, id)))
		waitForTitle(t, st, testConvID)
		if got := storedMessages(t, st)[0].LostImages; got != want {
			t.Errorf("%s: lost_images = %v, want %v", mime, got, want)
		}
	}
}
