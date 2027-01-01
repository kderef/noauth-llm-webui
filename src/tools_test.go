package main

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
)

const (
	callSSE = `data: {"choices":[{"delta":{"content":"Let me look."}}]}` + "\n\n" +
		`data: {"choices":[{"delta":{"tool_calls":[{"index":0,"id":"c1","function":{"name":"web_search","arguments":""}}]}}]}` + "\n\n" +
		`data: {"choices":[{"delta":{"tool_calls":[{"index":0,"function":{"arguments":"{\"query\":"}}]}}]}` + "\n\n" +
		`data: {"choices":[{"delta":{"tool_calls":[{"index":1,"id":"c2","function":{"name":"web_search","arguments":"{\"query\":\"two\"}"}}]}}]}` + "\n\n" +
		`data: {"choices":[{"delta":{"tool_calls":[{"index":0,"function":{"arguments":"\"one & more\"}"}}]}}]}` + "\n\n" +
		`data: {"choices":[{"delta":{},"finish_reason":"tool_calls"}]}` + "\n\n"
	silentCallSSE = `data: {"choices":[{"delta":{"tool_calls":[{"index":0,"id":"c1","function":{"name":"web_search","arguments":"{\"que"}}]},"finish_reason":"length"}]}` + "\n\n"
	answerSSE     = `data: {"choices":[{"delta":{"content":"Answer."},"finish_reason":"stop"}]}` + "\n\n"
)

// scriptedUpstream plays one SSE body per chat request (repeating the last) and
// records the payloads. Title requests are answered separately.
func scriptedUpstream(t *testing.T, bodies ...string) (string, func() []map[string]any) {
	t.Helper()
	var mu sync.Mutex
	var seen []map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var payload map[string]any
		json.NewDecoder(r.Body).Decode(&payload)
		if payload["stream"] != true {
			fmt.Fprint(w, `{"choices":[{"message":{"content":"Title"}}]}`)
			return
		}
		mu.Lock()
		defer mu.Unlock()
		seen = append(seen, payload)
		fmt.Fprint(w, bodies[min(len(seen), len(bodies))-1])
	}))
	t.Cleanup(srv.Close)
	return srv.URL, func() []map[string]any {
		mu.Lock()
		defer mu.Unlock()
		return seen
	}
}

func fakeSearch(t *testing.T, status int, body string) *[]string {
	t.Helper()
	queries := &[]string{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/search" || r.URL.Query().Get("format") != "json" {
			t.Errorf("unexpected search request %s", r.URL)
		}
		*queries = append(*queries, r.URL.Query().Get("q"))
		w.WriteHeader(status)
		fmt.Fprint(w, body)
	}))
	t.Cleanup(srv.Close)
	t.Setenv("SEARXNG_URL", srv.URL)
	return queries
}

const searchJSON = `{"results":[{"title":"Bad","url":"javascript:alert(1)","content":"x"},{"title":"No host","url":"http:///url?q=1","content":"x"},{"title":"Page","url":"https://example.com/a","content":"snippet"}]}`

func roles(payload map[string]any) string {
	var out []string
	for _, m := range payload["messages"].([]any) {
		out = append(out, m.(map[string]any)["role"].(string))
	}
	return strings.Join(out, " ")
}

func TestWebSearchLoop(t *testing.T) {
	queries := fakeSearch(t, 200, searchJSON)
	up, seen := scriptedUpstream(t, callSSE, answerSSE)
	st := seedChat(t, message{Content: "q2"})

	out := chatOnce(t, st, up, chatBody(`,"web_search":true`))
	if !strings.Contains(out, "event: done") || strings.Count(out, "event: tool\n") != 4 {
		t.Errorf("want done and 4 tool events:\n%s", out)
	}
	if got := strings.Join(*queries, "|"); got != "one & more|two" {
		t.Errorf("queries = %q", got)
	}
	p := seen()
	if len(p) != 2 || len(p[0]["tools"].([]any)) != 7 || len(p[1]["tools"].([]any)) != 6 || p[1]["tool_choice"] != "auto" {
		t.Fatalf("upstream calls = %v", p)
	}
	if got, want := roles(p[1]), "system user assistant user assistant user assistant tool tool"; got != want {
		t.Errorf("second round roles = %q, want %q", got, want)
	}

	msgs := storedMessages(t, st)
	last := msgs[len(msgs)-1]
	if len(msgs) != 6 || last.Content != "Let me look.\n\nAnswer." || len(last.Steps) != 2 {
		t.Fatalf("stored = %+v", msgs)
	}
	step := last.Steps[0]
	if len(step.Sources) != 1 || step.Sources[0].URL != "https://example.com/a" || !strings.Contains(step.Result, "snippet") {
		t.Errorf("step = %+v", step)
	}

	// The next turn, search off: earlier results are still in the thread.
	chatOnce(t, st, up, chatBody(""))
	p = seen()
	if got, want := roles(p[2]), "user assistant user assistant user assistant tool tool assistant user"; got != want {
		t.Errorf("next turn roles = %q, want %q", got, want)
	}
	if len(p[2]["tools"].([]any)) != 2 {
		t.Error("search tools sent with search off")
	}
}

func TestFailedSearchIsReportedToTheModel(t *testing.T) {
	fakeSearch(t, 403, "")
	up, seen := scriptedUpstream(t, callSSE, answerSSE)
	st := seedChat(t, message{Content: "q2"})
	out := chatOnce(t, st, up, chatBody(`,"web_search":true`))
	if !strings.Contains(out, `"failed":true`) || !strings.Contains(out, "event: done") {
		t.Errorf("events:\n%s", out)
	}
	msgs := seen()[1]["messages"].([]any)
	if got, _ := msgs[len(msgs)-1].(map[string]any)["content"].(string); !strings.HasPrefix(got, "Error: ") {
		t.Errorf("tool result = %q", got)
	}
}

func TestSearchLoopIsBounded(t *testing.T) {
	queries := fakeSearch(t, 200, searchJSON)
	up, seen := scriptedUpstream(t, silentCallSSE) // never answers, arguments cut off
	st := seedChat(t, message{Content: "q2"})
	out := chatOnce(t, st, up, chatBody(`,"web_search":true`))

	p := seen()
	if len(p) != maxToolRounds || p[maxToolRounds-1]["tool_choice"] != "none" || p[0]["tool_choice"] != "required" {
		t.Errorf("got %d rounds, last tool_choice %v", len(p), p[len(p)-1]["tool_choice"])
	}
	for i, payload := range p {
		msgs := payload["messages"].([]any)
		text, _ := msgs[len(msgs)-1].(map[string]any)["content"].(string)
		if got, want := strings.HasSuffix(text, lastRoundNote), i == maxToolRounds-1; got != want {
			t.Errorf("round %d: limit note = %v, want %v", i+1, got, want)
		}
	}
	if len(*queries) != 0 {
		t.Errorf("searched with broken arguments: %q", *queries)
	}
	if !strings.Contains(out, "event: error") || strings.Contains(out, "event: done") {
		t.Errorf("events:\n%s", out)
	}
	if n := len(storedMessages(t, st)); n != 4 {
		t.Errorf("a turn without an answer was saved (%d messages)", n)
	}
}

func TestRegenerateReplacesSteps(t *testing.T) {
	fakeSearch(t, 200, searchJSON)
	up, _ := scriptedUpstream(t, callSSE, answerSSE)
	st := seedChat(t, message{Content: "q2"})
	chatOnce(t, st, up, strings.Replace(regenBody(2), "{", `{"web_search":true,`, 1))
	if msgs := storedMessages(t, st); len(msgs) != 4 || len(msgs[3].Steps) != 2 {
		t.Fatalf("stored = %+v", msgs)
	}
	chatOnce(t, st, up, regenBody(2))
	if msgs := storedMessages(t, st); len(msgs) != 4 || len(msgs[3].Steps) != 0 {
		t.Errorf("old steps survived: %+v", msgs)
	}
}

func TestAnswerWithoutSearching(t *testing.T) {
	queries := fakeSearch(t, 200, searchJSON)
	direct := strings.NewReplacer("web_search", directToolName, `{\"que`, "{}").Replace(silentCallSSE)
	up, seen := scriptedUpstream(t, direct, answerSSE)
	st := seedChat(t, message{Content: "q2"})
	out := chatOnce(t, st, up, chatBody(`,"web_search":true`))
	if strings.Contains(out, "event: tool") || !strings.Contains(out, "event: done") || len(*queries) != 0 {
		t.Errorf("queries %q, events:\n%s", *queries, out)
	}
	p := seen()
	if len(p) != 2 || len(p[1]["tools"].([]any)) != 2 || p[1]["tool_choice"] != "auto" {
		t.Errorf("second round should only have the calculators: %v", p)
	}
	if msgs := storedMessages(t, st); len(msgs) != 6 || msgs[5].Content != "Answer." || msgs[5].Steps != nil {
		t.Errorf("stored = %+v", msgs)
	}
}

func TestBlockedSearchIsNotNoResults(t *testing.T) {
	fakeSearch(t, 200, `{"results":[],"unresponsive_engines":[["duckduckgo","access denied"]]}`)
	_, _, err := runTool(t.Context(), &pageReader{}, toolCall{Name: "web_search", Arguments: `{"query":"x"}`})
	if err == nil || !strings.Contains(err.Error(), "not answering") {
		t.Errorf("err = %v", err)
	}
	fakeSearch(t, 200, `{"results":[],"unresponsive_engines":[]}`)
	if result, _, err := runTool(t.Context(), &pageReader{}, toolCall{Name: "web_search", Arguments: `{"query":"x"}`}); err != nil || !strings.HasPrefix(result, "No results") {
		t.Errorf("result = %q, err = %v", result, err)
	}
}

func TestLayoutNotes(t *testing.T) {
	content := func(s toolStep) string {
		return toolMessages([]toolStep{s})[1].(map[string]any)["content"].(string)
	}
	for _, name := range []string{transitToolName, weatherToolName, calcToolName, dateToolName} {
		if got := content(toolStep{Name: name, Result: "rows"}); !strings.HasPrefix(got, "rows\n") || !strings.Contains(got, "markdown table") {
			t.Errorf("%s: %q", name, got)
		}
		if got := content(toolStep{Name: name, Result: "Error: no", Failed: true}); got != "Error: no" {
			t.Errorf("%s failed: %q", name, got)
		}
	}
	if got := content(toolStep{Name: fetchToolName, Result: "page"}); got != "page" {
		t.Errorf("fetch_url: %q", got)
	}
}
