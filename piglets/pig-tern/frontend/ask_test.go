package frontend

import (
	"encoding/base64"
	"encoding/json"
	"reflect"
	"strings"
	"testing"

	fe "github.com/MichaelKinsy/PiG/extensions/sdk/frontend"
)

// blockedReport is PiG's program status report of a dialog it waits on.
func blockedReport(kind, title string) string {
	return "\x1b]7501;state=blocked:app=pig:kind=" + kind + ":msg=" + base64.StdEncoding.EncodeToString([]byte(title)) + "\x1b\\"
}

// block reports PiG blocked on a dialog and drops the report from the
// output.
func (h *harness) block(kind, title string) {
	h.session.ProgramStatus(blockedReport(kind, title))
	h.out.take()
}

func confirmSelector() fe.Selector {
	return fe.Selector{
		Title: "Run bash?", Description: "rm -rf build",
		Items:    []fe.SelectorItem{{ID: "0", Label: "Yes"}, {ID: "1", Label: "No"}},
		Selected: "0",
	}
}

func TestParseBlocked(t *testing.T) {
	for report, want := range map[string]blocked{
		blockedReport("permission", "Run bash?"):                       {kind: "permission", msg: "Run bash?"},
		"\x1b]7501;state=blocked:kind=question\x07":                    {kind: "question"},
		"\x1b]7501;state=blocked:app=pig:kind=auth:msg=TG9nIGlu\x1b\\": {kind: "auth", msg: "Log in"},
		"\x1b]7501;state=working:app=pig:msg=UnVuIGJhc2g/\x1b\\":       {},
		"\x1b]7501;state=clear\x1b\\":                                  {},
		"\x1b]9;4;0\x07":                                               {},
	} {
		if got := parseBlocked(report); got != want {
			t.Errorf("parseBlocked(%q) = %#v, want %#v", report, got, want)
		}
	}
}

// Only the dialog PiG is blocked on is an ask: a flat, titled list whose
// title the status names. A permission prompt with more options than a row
// of buttons holds asks as a question.
func TestOnlyTheBlockingDialogAsks(t *testing.T) {
	sel := confirmSelector()
	with := func(change func(*fe.Selector)) fe.Selector {
		s := sel
		s.Items = append([]fe.SelectorItem(nil), sel.Items...)
		change(&s)
		return s
	}
	permission := blocked{kind: "permission", msg: "Run bash?"}
	for _, c := range []struct {
		name string
		b    blocked
		sel  fe.Selector
		want string
	}{
		{"a permission prompt", permission, sel, askPermission},
		{"a question", blocked{kind: "question", msg: "Run bash?"}, sel, askQuestion},
		{"a title with a countdown", permission, with(func(s *fe.Selector) { s.Title = "Run bash? (5s)" }), askPermission},
		{"a status without a message", blocked{kind: "question"}, sel, askQuestion},
		{"many options", permission, with(func(s *fe.Selector) { s.Items = make([]fe.SelectorItem, 5) }), askQuestion},
		{"not blocked", blocked{}, sel, ""},
		{"a login", blocked{kind: "auth", msg: "Run bash?"}, sel, ""},
		{"another dialog's title", blocked{kind: "permission", msg: "Trust this folder?"}, sel, ""},
		{"a searchable list", permission, with(func(s *fe.Selector) { s.Searchable = true }), ""},
		{"tabs", permission, with(func(s *fe.Selector) { s.Tabs = []fe.SelectorTab{{ID: "all"}} }), ""},
		{"a confirm strip", permission, with(func(s *fe.Selector) { s.Confirm = "Delete?" }), ""},
		{"a tree", permission, with(func(s *fe.Selector) { s.Items[1].Depth = 1 }), ""},
		{"a checked item", permission, with(func(s *fe.Selector) { s.Items[0].Checked = true }), ""},
		{"no items", permission, with(func(s *fe.Selector) { s.Items = nil }), ""},
	} {
		if got := c.b.asks(c.sel); got != c.want {
			t.Errorf("%s: asks = %q, want %q", c.name, got, c.want)
		}
	}
}

// A permission prompt is an ask composer in the dock, never a sheet in the
// layer, shaped as the permission sheet Tern's needs-you cards and Lock
// Screen read (attention.rs find_overlay_prompt): the question, then the
// options as buttons from the last to the first, so Tern lists PiG's first
// option first. The selected option is the primary button. Cancel is not
// one of the options.
func TestPermissionPromptIsAnAskComposer(t *testing.T) {
	h := dockWithLines(t)
	h.block("permission", "Run bash?")
	ops := h.applyOps(selectorOp(fe.Insert, "selector.1", confirmSelector()))
	if len(ops) != 2 || !reflect.DeepEqual(ops[1], []any{"focus", nil}) {
		t.Fatalf("ops = %#v", ops)
	}
	add := ops[0].([]any)
	if add[0] != "add" || add[1] != "dock.selector.1" || add[2] != "dock" {
		t.Fatalf("ask op = %#v", add)
	}
	want := jsonOps(t, map[string]any{
		"id": "dock.selector.1", "k": "col",
		"p": map[string]any{"key": "selector.1", "composerPart": "composer", "ask": true, "role": "omp.overlay.permission", "gap": "sm"},
		"c": []any{
			map[string]any{"id": "dock.selector.1.question", "k": "text", "p": map[string]any{"key": "question", "role": "omp.ask.question", "text": "Run bash?"}},
			map[string]any{"id": "dock.selector.1.detail", "k": "text", "p": map[string]any{"key": "detail", "tone": "muted", "text": "rm -rf build"}},
			map[string]any{
				"id": "dock.selector.1.actions", "k": "row",
				"p": map[string]any{"key": "actions", "composerPart": "actions", "role": "omp.actions", "gap": "sm"},
				"c": []any{
					map[string]any{"id": "dock.selector.1.actions.fill", "k": "spacer", "p": map[string]any{"key": "fill", "grow": 1}},
					map[string]any{"id": "dock.selector.1.actions.cancel", "k": "button", "p": map[string]any{
						"key": "cancel", "text": "Cancel", "keys": []any{"esc"}, "variant": "quiet", "size": "sm", "actions": map[string]any{"click": "click"}}},
					map[string]any{"id": "dock.selector.1.actions.1", "k": "button", "p": map[string]any{
						"key": "1", "role": "omp.btn", "text": "No", "size": "sm", "actions": map[string]any{"click": "click"}}},
					map[string]any{"id": "dock.selector.1.actions.0", "k": "button", "p": map[string]any{
						"key": "0", "role": "omp.btn", "text": "Yes", "keys": []any{"enter"}, "variant": "primary", "size": "sm", "actions": map[string]any{"click": "click"}}},
				},
			},
		},
	})[0]
	if !reflect.DeepEqual(add[4], want) {
		got, _ := json.Marshal(add[4])
		t.Fatalf("ask = %s", got)
	}

	// PiG moves the selection on a key: the primary button follows.
	sel := confirmSelector()
	sel.Selected = "1"
	ops = h.applyOps(selectorOp(fe.Update, "selector.1", sel))
	if want := jsonOps(t,
		[]any{"set", "dock.selector.1.actions.0", map[string]any{"keys": nil, "variant": nil}},
		[]any{"set", "dock.selector.1.actions.1", map[string]any{"keys": []any{"enter"}, "variant": "primary"}},
	); !reflect.DeepEqual(ops, want) {
		t.Fatalf("move = %#v", ops)
	}

	// A button's click, Tern's own or one a card or a Lock Screen sends,
	// chooses its option; Cancel dismisses.
	for _, id := range []string{"dock.selector.1.actions.0", "dock.selector.1.actions.1", "dock.selector.1.actions.cancel"} {
		if !h.event(`{"ev":"action","sf":"pig","id":"` + id + `","act":"click"}`) {
			t.Fatalf("click on %s not taken", id)
		}
	}
	h.synced()
	if want := []fe.Action{
		{Node: "selector.1", Kind: fe.Choose, Item: "0"},
		{Node: "selector.1", Kind: fe.Choose, Item: "1"},
		{Node: "selector.1", Kind: fe.Dismiss},
	}; !reflect.DeepEqual(h.actions, want) {
		t.Fatalf("actions = %#v", h.actions)
	}

	// PiG reports it is no longer blocked before it removes the dialog,
	// which stays an ask until then.
	h.session.ProgramStatus("\x1b]7501;state=working:app=pig\x1b\\")
	h.out.take()
	sel.Selected = "0"
	ops = h.applyOps(selectorOp(fe.Update, "selector.1", sel))
	if len(ops) != 2 || ops[0].([]any)[0] != "set" {
		t.Fatalf("update after the answer = %#v", ops)
	}
	ops = h.applyOps(fe.Op{Kind: fe.Remove, Region: fe.RegionDock, ID: "selector.1", Index: 1})
	if want := jsonOps(t, []any{"del", "dock.selector.1"}); !reflect.DeepEqual(ops, want) {
		t.Fatalf("remove = %#v", ops)
	}
}

// A question is an ask composer around Tern's questionnaire, which Tern
// reads without a role (attention.rs find_questions_prompt): the items are
// the one question's choices and the selection its answer. A changed answer,
// from a click on a choice or from a card, chooses the item. No omp role
// goes out.
func TestQuestionIsAQuestionnaireInAnAskComposer(t *testing.T) {
	h := dockWithLines(t)
	h.block("question", "Which database?")
	sel := fe.Selector{
		Title:    "Which database?",
		Items:    []fe.SelectorItem{{ID: "0", Label: "SQLite", Detail: "One file"}, {ID: "1", Label: "Postgres"}},
		Selected: "0",
	}
	ops := h.applyOps(selectorOp(fe.Insert, "selector.1", sel))
	wire, _ := json.Marshal(ops)
	if strings.Contains(string(wire), "omp.") || strings.Contains(string(wire), "layer.") {
		t.Fatalf("a question's ops = %s", wire)
	}
	composer := node(ops, "dock.selector.1")
	if p := props(composer); composer["k"] != "col" || p["composerPart"] != "composer" || p["ask"] != true {
		t.Fatalf("composer = %#v", composer)
	}
	questions := node(ops, "dock.selector.1.questions")
	want := jsonOps(t, map[string]any{
		"key": "questions", "variant": "inline", "hint": askHint,
		"answers": map[string]any{"answer": "0"},
		"items": []any{map[string]any{"id": "answer", "prompt": "Which database?", "choices": []any{
			map[string]any{"value": "0", "label": "SQLite", "detail": "One file"},
			map[string]any{"value": "1", "label": "Postgres"},
		}}},
	})[0]
	if questions["k"] != "questions" || !reflect.DeepEqual(questions["p"], want) {
		t.Fatalf("questions = %#v", questions)
	}
	if p := props(node(ops, "dock.selector.1.actions")); p["composerPart"] != "actions" {
		t.Fatalf("actions = %#v", p)
	}

	sel.Selected = "1"
	ops = h.applyOps(selectorOp(fe.Update, "selector.1", sel))
	if want := jsonOps(t, []any{"set", "dock.selector.1.questions", map[string]any{"answers": map[string]any{"answer": "1"}}}); !reflect.DeepEqual(ops, want) {
		t.Fatalf("move = %#v", ops)
	}

	// What Tern sends for an answer from a card (attention.rs
	// Prompt::events): the change, then the questionnaire's submit.
	at := `"sf":"pig","id":"dock.selector.1.questions"`
	for _, event := range []string{
		`{"ev":"change",` + at + `,"item":"answer","value":"1"}`,
		`{"ev":"action",` + at + `,"act":"submit","value":{"answer":"1"}}`,
		`{"ev":"change",` + at + `,"item":"other","value":"0"}`,
		`{"ev":"change",` + at + `,"item":"answer","value":["0"]}`,
		`{"ev":"action","sf":"pig","id":"dock.selector.1.actions.cancel","act":"click"}`,
	} {
		if !h.event(event) {
			t.Fatalf("event %s not taken", event)
		}
	}
	h.synced()
	if want := []fe.Action{
		{Node: "selector.1", Kind: fe.Choose, Item: "1"},
		{Node: "selector.1", Kind: fe.Dismiss},
	}; !reflect.DeepEqual(h.actions, want) {
		t.Fatalf("actions = %#v", h.actions)
	}
}

// A selector PiG is not blocked on, such as /model opened while a dialog's
// status still shows, is a picker sheet as before.
func TestOtherSelectorsStayPickerSheets(t *testing.T) {
	h := dockWithLines(t)
	h.block("permission", "Run bash?")
	ops := h.applyOps(selectorOp(fe.Insert, "selector.1", sampleSelector()))
	if n := node(ops, "layer.selector.1"); n == nil || n["k"] != "picker" {
		t.Fatalf("ops = %#v", ops)
	}
}
