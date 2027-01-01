package tools

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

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

func TestBlockedSearchIsNotNoResults(t *testing.T) {
	fakeSearch(t, 200, `{"results":[],"unresponsive_engines":[["duckduckgo","access denied"]]}`)
	_, _, err := runTool(t.Context(), &PageReader{}, Call{Name: "web_search", Arguments: `{"query":"x"}`})
	if err == nil || !strings.Contains(err.Error(), "not answering") {
		t.Errorf("err = %v", err)
	}
	fakeSearch(t, 200, `{"results":[],"unresponsive_engines":[]}`)
	if result, _, err := runTool(t.Context(), &PageReader{}, Call{Name: "web_search", Arguments: `{"query":"x"}`}); err != nil || !strings.HasPrefix(result, "No results") {
		t.Errorf("result = %q, err = %v", result, err)
	}
}

func TestLayoutNotes(t *testing.T) {
	content := func(s Step) string {
		return ToolMessages([]Step{s})[1].(map[string]any)["content"].(string)
	}
	for _, name := range []string{transitToolName, weatherToolName, CalcToolName, DateToolName} {
		if got := content(Step{Name: name, Result: "rows"}); !strings.HasPrefix(got, "rows\n") || !strings.Contains(got, "markdown table") {
			t.Errorf("%s: %q", name, got)
		}
		if got := content(Step{Name: name, Result: "Error: no", Failed: true}); got != "Error: no" {
			t.Errorf("%s failed: %q", name, got)
		}
	}
	if got := content(Step{Name: fetchToolName, Result: "page"}); got != "page" {
		t.Errorf("fetch_url: %q", got)
	}
}

// The model picks what these tools work out, and a plain number can be an address.
func TestCalculatedResultsAreNotSeenAddresses(t *testing.T) {
	var pages PageReader
	for _, name := range []string{CalcToolName, DateToolName} {
		pages.NoteStep(Step{Name: name, Result: "42"})
	}
	if pages.seen.Len() != 0 {
		t.Error("a calculated result counts as a seen address")
	}
}
