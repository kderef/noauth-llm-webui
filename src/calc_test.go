package main

import (
	"strings"
	"testing"
)

func TestCalculate(t *testing.T) {
	for expr, want := range map[string]string{
		"0.1 + 0.2":                     "0.3",
		"184.60 * (1 + 12/100) / 3":     "≈ 68.9173333333333",
		"round(184.60 * 1.12 / 3, 2)":   "68.92",
		"2 + 3 * 4 - 6 / 4":             "12.5",
		"10 - 2 - 3":                    "5",
		"-2^2":                          "-4",
		"2^3^2":                         "512",
		"2^-1":                          "0.5",
		"(-1)^99999999999999999999":     "-1",
		"0^0":                           "1",
		"123456789 × 987654321":         "121932631112635269",
		"2**100":                        "1267650600228229401496703205376",
		"2^1000":                        "≈ 1.07150860718627e+301",
		"1.5e6 / 1E3":                   "1500",
		"sqrt(16) + √(9)":               "7",
		"sqrt(2)^2":                     "≈ 2",
		"8^(1/3)":                       "≈ 2",
		"round(2.345, 2)":               "2.35",
		"round(-2.5)":                   "-3",
		"floor(-1.5) + ceil(-1.5)":      "-3",
		"min(3, 1, 2) + max(3, 1, 2)":   "4",
		"mod(-7, 3)":                    "2",
		"mod(7.5, 2)":                   "1.5",
		"abs(-3) * log(1000)":           "9",
		"round(2 * PI, 3)":              "6.283",
		"round(sin(30 * pi / 180), 10)": "0.5",
		"1/3 + 1/3 + 1/3":               "1",
		"1/10^20":                       "≈ 1e-20",
	} {
		if got, err := calculate(expr); err != nil || got != want {
			t.Errorf("%s = %q, %v; want %q", expr, got, err, want)
		}
	}
	for expr, want := range map[string]string{
		"":                       "ends too early",
		"2 +":                    "ends too early",
		"(1 + 2":                 "ends too early",
		"200 + 10%":              "not supported",
		"1,234 * 2":              "thousands",
		"2(3)":                   "position 2",
		"1 / (2 - 2)":            "by zero",
		"0^-1":                   "by zero",
		"mod(1, 0)":              "by zero",
		"9^9^9":                  "too large",
		"9^9999":                 "too large",
		"1e9999":                 "too large",
		"exp(9999)":              "too large",
		"sqrt(-1)":               "no real result",
		"x + 1":                  "unknown name",
		"secret(1)":              "unknown name",
		"round(1, 99)":           "decimals",
		"sqrt(1, 2)":             "number of values",
		".":                      "unreadable",
		strings.Repeat("1", 501): "too long",
	} {
		if got, err := calculate(expr); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%s = %q, %v; want error with %q", expr, got, err, want)
		}
	}
}

func FuzzCalculate(f *testing.F) {
	for _, s := range []string{"1+2*3", "round(2^0.5, 2)", "mod(5,3)^-2", "((1.5e3)))", "√ln(e)"} {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, expr string) { calculate(expr) })
}

// The calculator is offered without web search too, and its result is stored,
// sent to the browser, and not accepted as a web address.
func TestCalculatorInChat(t *testing.T) {
	call := strings.NewReplacer("web_search", calcToolName, `{\"que`, `{\"expression\":\"6*7\"}`).Replace(silentCallSSE)
	up, seen := scriptedUpstream(t, call, answerSSE)
	st := seedChat(t, message{Content: "q2"})
	out := chatOnce(t, st, up, chatBody(""))
	if !strings.Contains(out, `"result":"42"`) || !strings.Contains(out, "event: done") {
		t.Errorf("events:\n%s", out)
	}
	p := seen()
	if len(p) != 2 || len(p[0]["tools"].([]any)) != 2 || p[0]["tool_choice"] != "auto" {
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
	var pages pageReader
	pages.noteStep(steps[0])
	if pages.seen.Len() != 0 {
		t.Error("a calculated number counts as a seen address")
	}
}
