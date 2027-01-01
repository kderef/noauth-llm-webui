package main

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"simple-llm-interface/tools"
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
	if len(p) != 2 || len(p[0]["tools"].([]any)) != 7 || len(p[1]["tools"].([]any)) != 7 || p[1]["tool_choice"] != "auto" {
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
	if len(p[2]["tools"].([]any)) != 3 {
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
	if len(p) != tools.MaxToolRounds || p[tools.MaxToolRounds-1]["tool_choice"] != "none" || p[0]["tool_choice"] != "required" {
		t.Errorf("got %d rounds, last tool_choice %v", len(p), p[len(p)-1]["tool_choice"])
	}
	for i, payload := range p {
		msgs := payload["messages"].([]any)
		text, _ := msgs[len(msgs)-1].(map[string]any)["content"].(string)
		if got, want := strings.HasSuffix(text, tools.LastRoundNote), i == tools.MaxToolRounds-1; got != want {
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
	direct := strings.NewReplacer("web_search", "answer_directly", `{\"que`, "{}").Replace(silentCallSSE)
	up, seen := scriptedUpstream(t, direct, answerSSE)
	st := seedChat(t, message{Content: "q2"})
	out := chatOnce(t, st, up, chatBody(`,"web_search":true`))
	if strings.Contains(out, "event: tool") || !strings.Contains(out, "event: done") || len(*queries) != 0 {
		t.Errorf("queries %q, events:\n%s", *queries, out)
	}
	p := seen()
	if len(p) != 2 || len(p[1]["tools"].([]any)) != 3 || p[1]["tool_choice"] != "auto" {
		t.Errorf("second round should only have the calculators and the widget: %v", p)
	}
	if msgs := storedMessages(t, st); len(msgs) != 6 || msgs[5].Content != "Answer." || msgs[5].Steps != nil {
		t.Errorf("stored = %+v", msgs)
	}
}

// The calculator is offered without web search too, and its result is stored and
// sent to the browser.
func TestCalculatorInChat(t *testing.T) {
	call := strings.NewReplacer("web_search", tools.CalcToolName, `{\"que`, `{\"expression\":\"6*7\"}`).Replace(silentCallSSE)
	up, seen := scriptedUpstream(t, call, answerSSE)
	st := seedChat(t, message{Content: "q2"})
	out := chatOnce(t, st, up, chatBody(""))
	if !strings.Contains(out, `"result":"42"`) || !strings.Contains(out, "event: done") {
		t.Errorf("events:\n%s", out)
	}
	p := seen()
	if len(p) != 2 || len(p[0]["tools"].([]any)) != 3 || p[0]["tool_choice"] != "auto" {
		t.Fatalf("upstream calls = %v", p)
	}
	if strings.Contains(roles(p[0]), "system") {
		t.Error("search prompt sent with search off")
	}
	msgs := storedMessages(t, st)
	steps := msgs[len(msgs)-1].Steps
	if len(steps) != 1 || steps[0].Result != "42" {
		t.Fatalf("steps = %+v", steps)
	}
}

// Dates work with search off, and the result reaches the browser and the chat.
func TestDatesInChat(t *testing.T) {
	call := strings.NewReplacer("web_search", tools.DateToolName, `{\"que`, `{\"date\":\"2027-03-14\"}`).Replace(silentCallSSE)
	up, seen := scriptedUpstream(t, call, answerSSE)
	st := seedChat(t, message{Content: "q2"})
	out := chatOnce(t, st, up, chatBody(""))
	if !strings.Contains(out, `"result":"Sunday, 14 March 2027`) || !strings.Contains(out, "event: done") {
		t.Errorf("events:\n%s", out)
	}
	if p := seen(); len(p) != 2 || strings.Contains(roles(p[0]), "system") {
		t.Errorf("upstream calls = %v", p)
	}
	msgs := storedMessages(t, st)
	steps := msgs[len(msgs)-1].Steps
	if len(steps) != 1 || steps[0].Failed {
		t.Fatalf("steps = %+v", steps)
	}
}

// redirect points a service address in the tools package at a stand-in.
func redirect(t *testing.T, address *string, handler http.HandlerFunc) {
	t.Helper()
	srv := httptest.NewServer(handler)
	t.Cleanup(srv.Close)
	old := *address
	*address = srv.URL
	t.Cleanup(func() { *address = old })
}

func TestWeatherInChat(t *testing.T) {
	redirect(t, &tools.GeocodeURL, func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, `{"results":[{"name":"Den Haag","country_code":"NL","country":"Nederland","admin1":"Zuid-Holland","latitude":52,"population":474292}]}`)
	})
	redirect(t, &tools.ForecastURL, func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, `{"current":{"time":"2026-12-30T15:45","temperature_2m":5,"weather_code":3},
			"hourly":{"time":["2026-12-30T15:00","2026-12-30T16:00"],"temperature_2m":[5,5],"precipitation":[0,0],"weather_code":[3,3]},
			"daily":{"time":["2026-12-30"],"temperature_2m_max":[6],"temperature_2m_min":[1],"sunrise":["2026-12-30T08:48"],"sunset":["2026-12-30T16:35"]}}`)
	})
	call := strings.NewReplacer("web_search", "get_weather", `{\"que`, `{\"place\":\"Den Haag\"}`).Replace(silentCallSSE)
	up, seen := scriptedUpstream(t, call, answerSSE)
	st := seedChat(t, message{Content: "q2"})
	out := chatOnce(t, st, up, chatBody(`,"web_search":true`))
	if !strings.Contains(out, "open-meteo.com") || !strings.Contains(out, "event: done") {
		t.Errorf("events:\n%s", out)
	}
	if p := seen(); len(p) != 2 || !strings.Contains(fmt.Sprint(p[1]["messages"]), "Zuid-Holland") {
		t.Errorf("upstream calls = %v", p)
	}
}

func TestTransitInChat(t *testing.T) {
	redirect(t, &tools.TransitURL, func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path != "/v1/geocode":
			fmt.Fprint(w, `{"itineraries":[{"duration":3600,"startTime":"2026-12-31T16:20:00Z","endTime":"2026-12-31T17:20:00Z","legs":[
				{"mode":"REGIONAL_RAIL","displayName":"IC30","from":{"name":"Domplein"},"to":{"name":"Utrecht Centraal"},
				"startTime":"2026-12-31T16:20:00Z","scheduledStartTime":"2026-12-31T16:20:00Z",
				"endTime":"2026-12-31T17:20:00Z","scheduledEndTime":"2026-12-31T17:20:00Z"}]}]}`)
		case r.URL.Query().Get("text") == "Domplein":
			fmt.Fprint(w, `[{"type":"ADDRESS","name":"Domplein 1","lat":52.1,"lon":5.2,"country":"NL"}]`)
		default:
			fmt.Fprint(w, `[{"type":"STOP","name":"Utrecht Centraal","id":"uc","lat":52.089,"lon":5.11,"country":"NL","importance":0.03}]`)
		}
	})
	call := strings.NewReplacer("web_search", "get_public_transport", `{\"que`, `{\"from\":\"Domplein\",\"to\":\"Utrecht\"}`).Replace(silentCallSSE)
	up, seen := scriptedUpstream(t, call, answerSSE)
	st := seedChat(t, message{Content: "q2"})
	out := chatOnce(t, st, up, chatBody(`,"web_search":true`))
	if !strings.Contains(out, "transitous.org") || !strings.Contains(out, "event: done") {
		t.Errorf("events:\n%s", out)
	}
	if p := seen(); len(p) != 2 || !strings.Contains(fmt.Sprint(p[1]["messages"]), "IC30") {
		t.Errorf("upstream calls = %v", p)
	}
}

func fetchSSE(address string) string {
	return fmt.Sprintf(`data: {"choices":[{"delta":{"tool_calls":[{"index":0,"id":"f1","function":{"name":"fetch_url","arguments":"{\"url\":\"%s\"}"}}]},"finish_reason":"tool_calls"}]}`+"\n\n", address)
}

func TestPageInChat(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		fmt.Fprint(w, "<title>T</title><p>"+strings.Repeat("word ", 1000)+"end")
	}))
	t.Cleanup(srv.Close)
	site, own, check := srv.URL, srv.Listener.Addr().String(), tools.CheckAddr
	tools.CheckAddr = func(addr netip.AddrPort) error {
		if addr.String() == own {
			return nil
		}
		return check(addr)
	}
	t.Cleanup(func() { tools.CheckAddr = check })
	up, seen := scriptedUpstream(t, fetchSSE(site+"/page"), answerSSE, answerSSE)
	st := seedChat(t, message{Content: "read " + site + "/page"})
	out := chatOnce(t, st, up, chatBody(`,"web_search":true`))
	if !strings.Contains(out, "event: done") || strings.Contains(out, `"failed":true`) {
		t.Errorf("events:\n%s", out)
	}
	msgs := storedMessages(t, st)
	step := msgs[len(msgs)-1].Steps[0]
	if len(step.Sources) != 1 || step.Sources[0].Title != "T" || !strings.HasSuffix(step.Result, "end") {
		t.Fatalf("step = %.300v", step)
	}

	pageSent := func(payload map[string]any) string {
		for _, m := range payload["messages"].([]any) {
			if m := m.(map[string]any); m["role"] == "tool" {
				return m["content"].(string)
			}
		}
		return ""
	}
	chatOnce(t, st, up, chatBody(""))                                             // the next turn has all of it
	chatOnce(t, st, up, fmt.Sprintf(`{"regenerate_turn":4,%s`, regenBody(4)[1:])) // also when done again
	chatOnce(t, st, up, chatBody(""))                                             // later ones a short version
	p := seen()
	for i, full := range map[int]bool{2: true, 3: true, 4: false} {
		if got := strings.HasSuffix(pageSent(p[i]), "end"); got != full {
			t.Errorf("request %d has the full page = %v, want %v", i, got, full)
		}
	}
	if msgs := storedMessages(t, st); !strings.HasSuffix(msgs[5].Steps[0].Result, "end") {
		t.Error("shortening changed the stored page")
	}
}

// A widget is offered with search off, reaches the browser checked and tidied, and
// is stored with the reply.
func TestWidgetInChat(t *testing.T) {
	args := `{\"kind\":\"bars\",\"unit\":\"€\",\"items\":[{\"label\":\" Rent\",\"value\":\"950\"},{\"label\":\"Food\",\"value\":310.5}]}`
	call := strings.NewReplacer("web_search", tools.WidgetToolName, `{\"que`, args).Replace(silentCallSSE)
	up, seen := scriptedUpstream(t, call, answerSSE)
	st := seedChat(t, message{Content: "q2"})
	out := chatOnce(t, st, up, chatBody(""))
	if !strings.Contains(out, `"widget":{"kind":"bars","unit":"€","items":[{"label":"Rent","value":"950","number":950}`) || !strings.Contains(out, "event: done") {
		t.Errorf("events:\n%s", out)
	}
	if p := seen(); len(p) != 2 {
		t.Fatalf("upstream calls = %v", p)
	}
	msgs := storedMessages(t, st)
	steps := msgs[len(msgs)-1].Steps
	if len(steps) != 1 || steps[0].Widget == nil || len(steps[0].Widget.Items) != 2 || *steps[0].Widget.Items[1].Number != 310.5 {
		t.Fatalf("steps = %+v", steps)
	}
}

// In the round where the model must choose between looking things up and answering,
// a widget would be a way to answer with made-up numbers.
func TestNoWidgetInForcedRound(t *testing.T) {
	up, seen := scriptedUpstream(t, answerSSE)
	st := seedChat(t, message{Content: "q2"})
	chatOnce(t, st, up, chatBody(`,"web_search":true`))
	p := seen()
	if len(p) != 1 || p[0]["tool_choice"] != "required" {
		t.Fatalf("upstream calls = %v", p)
	}
	for _, tool := range p[0]["tools"].([]any) {
		if tool.(map[string]any)["function"].(map[string]any)["name"] == tools.WidgetToolName {
			t.Error("widget offered in the forced round")
		}
	}
}
