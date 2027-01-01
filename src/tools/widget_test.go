package tools

import (
	"strings"
	"testing"
)

func TestParseWidget(t *testing.T) {
	w, err := parseWidget(`{"kind":" Progress ","title":"Savings\ngoal","items":[{"label":"Bike","value":"120","max":400},{"label":"Share","value":35}]}`)
	if err != nil {
		t.Fatal(err)
	}
	if w.Kind != "progress" || w.Title != "Savings goal" || *w.Items[0].Max != 400 || *w.Items[1].Max != 100 || *w.Items[1].Number != 35 {
		t.Errorf("widget = %+v", w)
	}
	w, err = parseWidget(`{"kind":"stats","items":[{"label":"Population","value":"361,699"},{"label":"Area","value":1.5e2,"note":"km²"}]}`)
	if err != nil || w.Items[0].Value != "361,699" || w.Items[0].Number != nil || w.Items[1].Value != "150" {
		t.Errorf("stats = %+v, %v", w, err)
	}
	if w.Items[1].Number != nil || w.Items[0].Max != nil {
		t.Error("stats items got numbers for bars")
	}

	bad := map[string]string{
		`{"kind":"pie","items":[{"label":"a","value":"1"}]}`:                                 "kind must be",
		`{"kind":"bars","items":[]}`:                                                         "1 to 20",
		`{"kind":"bars","items":[{"label":"a","value":"12 km"}]}`:                            "plain number",
		`{"kind":"bars","items":[{"label":"a"}]}`:                                            "plain number",
		`{"kind":"progress","items":[{"label":"a","value":"1","max":0}]}`:                    "above 0",
		`{"kind":"facts","items":[{"label":"","value":"1"}]}`:                                "needs a label",
		`{"kind":"facts","items":[{"label":"a"}]}`:                                           "value or a note",
		`{"kind":"facts","items":[{"label":"a","value":{"x":1}}]}`:                           "text or a number",
		`{"kind":"facts","items":[{"label":"a\u0007","value":"1"}]}`:                         "control characters",
		`{"kind":"facts","items":[{"label":"` + strings.Repeat("x", 81) + `","value":"1"}]}`: "longer than 80",
		`{"kind":"facts","items":"none"}`:                                                    "needs kind and items",
	}
	for args, want := range bad {
		if _, err := parseWidget(args); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%s: err = %v, want %q", args, err, want)
		}
	}
	many := `{"kind":"facts","items":[` + strings.Repeat(`{"label":"a","value":"1"},`, 20) + `{"label":"a","value":"1"}]}`
	if _, err := parseWidget(many); err == nil {
		t.Error("21 items accepted")
	}
}

// A failed widget is an ordinary failed step, so the model can try again.
func TestBadWidgetIsReportedToTheModel(t *testing.T) {
	steps := RunCalls(t.Context(), &PageReader{}, 1, []Call{{ID: "w", Name: WidgetToolName, Arguments: `{"kind":"pie","items":[]}`}}, func(Step, bool) {})
	if len(steps) != 1 || !steps[0].Failed || steps[0].Widget != nil || !strings.HasPrefix(steps[0].Result, "Error: kind must be") {
		t.Errorf("steps = %+v", steps)
	}
}
