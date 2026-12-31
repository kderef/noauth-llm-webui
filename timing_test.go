package main

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func textRound(text, timings string) string {
	return `data: {"choices":[{"delta":{"content":"` + text + `"}}]}` + "\n\n" +
		`data: {"choices":[{"delta":{},"finish_reason":"stop"}]` + timings + "}\n\n"
}

func TestTurnTimesAreStored(t *testing.T) {
	url, payloads := scriptedUpstream(t,
		`data: {"choices":[{"delta":{"reasoning_content":"hm"}}]}`+"\n\n"+
			`data: {"choices":[{"delta":{"tool_calls":[{"index":0,"id":"c1","function":{"name":"calculate","arguments":"{\"expression\":\"1+1\"}"}}]}}]}`+"\n\n"+
			`data: {"choices":[{"delta":{},"finish_reason":"tool_calls"}],"timings":{"cache_n":0,"prompt_n":500,"predicted_n":100,"predicted_ms":1000}}`+"\n\n",
		textRound("2", `,"timings":{"cache_n":600,"prompt_n":50,"predicted_n":200,"predicted_ms":1000}`),
	)
	st := &store{dataDir: t.TempDir()}
	if err := st.save(testClientID, &conversation{ID: testConvID, Title: "Kept", Messages: []message{
		{Role: "user", Content: "old"}, {Role: "assistant", Content: "old reply"},
	}}); err != nil {
		t.Fatal(err)
	}
	before := time.Now()
	// The browser can't choose the stored time.
	body := `{"model":"m","conversation_id":"` + testConvID + `","messages":[{"role":"user","content":"1+1?","time":"2001-01-01T00:00:00Z","tokens_per_second":5}]}`
	out := chatOnce(t, st, url, body)
	msgs := storedMessages(t, st)
	if len(msgs) != 4 {
		t.Fatalf("stored messages = %+v", msgs)
	}
	if !msgs[0].Time.IsZero() || !msgs[1].Time.IsZero() {
		t.Error("old messages got a time")
	}
	user, reply := msgs[2], msgs[3]
	if user.Time.Before(before) || user.TokensPerSecond != 0 || reply.Time.Before(user.Time) {
		t.Errorf("user = %+v, reply = %+v", user, reply)
	}
	if want := reply.Time.Sub(user.Time).Milliseconds(); reply.DurationMS != want {
		t.Errorf("duration = %d, want %d", reply.DurationMS, want)
	}
	if reply.TokensPerSecond != 150 { // 300 tokens in 2 s, over both rounds
		t.Errorf("tokens per second = %v, want 150", reply.TokensPerSecond)
	}
	// The last round's prompt already includes the first round, so no sum here.
	if reply.ContextTokens != 850 || !strings.Contains(out, `{"context_tokens":600}`) || !strings.Contains(out, `{"context_tokens":850}`) {
		t.Errorf("context tokens = %d, want 850; events:\n%s", reply.ContextTokens, out)
	}
	if len(reply.Steps) != 1 || reply.Steps[0].DurationMS < 1 {
		t.Errorf("steps = %+v, want one with a duration", reply.Steps)
	}
	for _, p := range payloads() {
		for _, m := range p["messages"].([]any) {
			for key := range m.(map[string]any) {
				if key == "time" || strings.HasSuffix(key, "_ms") || strings.Contains(key, "tokens") {
					t.Errorf("%s was sent upstream", key)
				}
			}
		}
	}
}

func TestThinkingTimeExcludesTheAnswer(t *testing.T) {
	const pause = 60 * time.Millisecond
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		for _, delta := range []string{`{"reasoning_content":"a"}`, `{"reasoning_content":"b"}`, `{"content":"c"}`, `{"content":"d"}`} {
			time.Sleep(pause)
			fmt.Fprintf(w, "data: {\"choices\":[{\"delta\":%s}]}\n\n", delta)
			w.(http.Flusher).Flush()
		}
		fmt.Fprint(w, "data: [DONE]\n\n")
	}))
	defer srv.Close()
	st := seedChat(t, message{Content: "q2"})
	chatOnce(t, st, srv.URL, regenBody(2))
	reply := storedMessages(t, st)[3]
	// Two pauses of thinking; one before it and one after belong to the rest.
	if low := (2 * pause).Milliseconds() - 10; reply.ReasoningMS < low || reply.ReasoningMS > reply.DurationMS-low+20 {
		t.Errorf("thinking = %d ms of %d ms", reply.ReasoningMS, reply.DurationMS)
	}
}

func TestSpeedIsUnknownWithoutTimings(t *testing.T) {
	st := seedChat(t, message{Content: "q2"})
	chatOnce(t, st, streamUpstream(t, goodSSE, false).URL, regenBody(2))
	if reply := storedMessages(t, st)[3]; reply.TokensPerSecond != 0 || reply.ContextTokens != 0 || reply.Time.IsZero() {
		t.Errorf("reply = %+v", reply)
	}
}
