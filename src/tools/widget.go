package tools

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"strconv"
	"strings"
	"unicode/utf8"
)

const WidgetToolName = "show_widget"

// Limits on what the model may put in a widget. A page can steer it, and every
// widget is resent with the history.
const (
	maxWidgetItems = 20
	maxTitleRunes  = 100
	maxLabelRunes  = 80
	maxValueRunes  = 80
	maxNoteRunes   = 160
	maxUnitRunes   = 20
)

// Widget is what the browser draws, checked and tidied. It only ever holds text
// and numbers: app.js builds the elements itself, so no HTML gets through.
type Widget struct {
	Kind  string       `json:"kind"`
	Title string       `json:"title,omitempty"`
	Unit  string       `json:"unit,omitempty"`
	Items []WidgetItem `json:"items"`
}

type WidgetItem struct {
	Label string `json:"label"`
	// Value is the text shown; Number is set for kinds that draw a bar.
	Value  string   `json:"value,omitempty"`
	Number *float64 `json:"number,omitempty"`
	Max    *float64 `json:"max,omitempty"`
	Note   string   `json:"note,omitempty"`
}

// widgetKinds says which kinds draw a bar, so need numbers.
var widgetKinds = map[string]bool{"stats": false, "facts": false, "timeline": false, "bars": true, "progress": true}

// WidgetTool is offered in every turn, like the calculator, but not in the round
// where the model must choose between searching and answering: it would then
// fill a widget with numbers it made up instead of looking them up.
var WidgetTool = map[string]any{
	"type": "function",
	"function": map[string]any{
		"name": WidgetToolName,
		"description": "Show data to the user as a small visual widget above your answer, whenever that is clearer than plain text: " +
			"stats for a few key figures, bars to compare amounts, progress for goals or shares of a whole, " +
			"timeline for events or steps in order, facts for a short profile of one thing. " +
			"Use only data from the user or from tool results, never invented or guessed numbers. " +
			"For many rows with several details each, a markdown table is better. " +
			"After it, write a short answer without repeating all of its data.",
		"parameters": map[string]any{
			"type": "object",
			"properties": map[string]any{
				"kind":  map[string]any{"type": "string", "enum": []string{"stats", "bars", "progress", "timeline", "facts"}},
				"title": map[string]any{"type": "string", "description": "Short heading, in the user's language"},
				"unit":  map[string]any{"type": "string", "description": "bars and progress only: unit of all their numbers, for example €, km or %"},
				"items": map[string]any{
					"type":        "array",
					"description": fmt.Sprintf("1 to %d entries", maxWidgetItems),
					"items": map[string]any{
						"type": "object",
						"properties": map[string]any{
							"label": map[string]any{"type": "string", "description": "Name of the figure; for timeline the date or time"},
							"value": map[string]any{"type": "string", "description": "The figure or text (at most 80 characters), with its unit, like 330 m. For bars and progress a plain number, like 1250.5"},
							"max":   map[string]any{"type": "number", "description": "progress only: the goal or whole. Left out: 100"},
							"note":  map[string]any{"type": "string", "description": "Optional short explanation; for timeline what happened"},
						},
						"required": []string{"label"},
					},
				},
			},
			"required": []string{"kind", "items"},
		},
	},
}

// widgetResult is what the model is told after a widget is shown.
const widgetResult = "The widget is now shown to the user, above your answer. Don't repeat its data as a table or list: " +
	"answer in a few sentences, adding only what the widget doesn't show."

// parseWidget checks the model's arguments. Its errors go back to the model, so
// they say how to do it right.
func parseWidget(arguments string) (*Widget, error) {
	var in struct {
		Kind  string `json:"kind"`
		Title string `json:"title"`
		Unit  string `json:"unit"`
		Items []struct {
			Label string          `json:"label"`
			Value json.RawMessage `json:"value"`
			Max   *float64        `json:"max"`
			Note  string          `json:"note"`
		} `json:"items"`
	}
	if json.Unmarshal([]byte(arguments), &in) != nil {
		return nil, errors.New("show_widget needs kind and items, with text or numbers only")
	}
	w := &Widget{Kind: strings.ToLower(strings.TrimSpace(in.Kind))}
	bars, ok := widgetKinds[w.Kind]
	if !ok {
		return nil, errors.New("kind must be stats, bars, progress, timeline or facts")
	}
	if len(in.Items) == 0 || len(in.Items) > maxWidgetItems {
		return nil, fmt.Errorf("items must have 1 to %d entries", maxWidgetItems)
	}
	var err error
	if w.Title, err = widgetText("title", in.Title, maxTitleRunes); err != nil {
		return nil, err
	}
	if w.Unit, err = widgetText("unit", in.Unit, maxUnitRunes); err != nil {
		return nil, err
	}
	for i, item := range in.Items {
		n := i + 1
		var out WidgetItem
		if out.Label, err = widgetText(fmt.Sprintf("label of item %d", n), item.Label, maxLabelRunes); err != nil {
			return nil, err
		}
		if out.Note, err = widgetText(fmt.Sprintf("note of item %d", n), item.Note, maxNoteRunes); err != nil {
			return nil, err
		}
		if out.Label == "" {
			return nil, fmt.Errorf("item %d needs a label", n)
		}
		text, number, err := widgetValue(item.Value)
		if err != nil {
			return nil, fmt.Errorf("value of item %d: %v", n, err)
		}
		if out.Value, err = widgetText(fmt.Sprintf("value of item %d", n), text, maxValueRunes); err != nil {
			return nil, err
		}
		if bars {
			if number == nil {
				return nil, fmt.Errorf("item %d needs a plain number as value for %s, without units (put the unit in unit)", n, w.Kind)
			}
			out.Number = number
		}
		if w.Kind == "progress" {
			limit := 100.0
			if item.Max != nil {
				limit = *item.Max
			}
			if !(limit > 0) || math.IsInf(limit, 0) {
				return nil, fmt.Errorf("max of item %d must be above 0", n)
			}
			out.Max = &limit
		}
		if !bars && out.Value == "" && out.Note == "" {
			return nil, fmt.Errorf("item %d needs a value or a note", n)
		}
		w.Items = append(w.Items, out)
	}
	return w, nil
}

// widgetValue reads a value that may be a number or text. Text that is a plain
// number also counts as one, since models often quote numbers.
func widgetValue(raw json.RawMessage) (string, *float64, error) {
	raw = bytes.TrimSpace(raw)
	if len(raw) == 0 || string(raw) == "null" {
		return "", nil, nil
	}
	var text string
	if raw[0] == '"' {
		if json.Unmarshal(raw, &text) != nil {
			return "", nil, errors.New("not valid text")
		}
	} else {
		var f float64
		if json.Unmarshal(raw, &f) != nil {
			return "", nil, errors.New("must be text or a number")
		}
		text = string(raw)
	}
	f, err := strconv.ParseFloat(strings.TrimSpace(text), 64)
	if err != nil || math.IsInf(f, 0) || math.IsNaN(f) {
		return strings.TrimSpace(text), nil, nil
	}
	return strconv.FormatFloat(f, 'f', -1, 64), &f, nil
}

// widgetText tidies one piece of text: whitespace runs become one space, control
// characters are refused, and it must fit its limit.
func widgetText(what, s string, limit int) (string, error) {
	if !utf8.ValidString(s) {
		return "", fmt.Errorf("%s is not valid text", what)
	}
	s = strings.Join(strings.Fields(s), " ")
	for _, r := range s {
		if r < 0x20 || r == 0x7f {
			return "", fmt.Errorf("%s has control characters", what)
		}
	}
	if utf8.RuneCountInString(s) > limit {
		return "", fmt.Errorf("%s is longer than %d characters", what, limit)
	}
	return s, nil
}
