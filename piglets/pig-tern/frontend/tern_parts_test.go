package frontend

import (
	"reflect"
	"strings"
	"testing"
	"time"

	fe "github.com/MichaelKinsy/PiG/extensions/sdk/frontend"
	"github.com/MichaelKinsy/pigpen/piglets/pig-tern/frontend/terntest"
	"github.com/stencil-hq/tern/sdk/go/tern"
)

// What Tern 1.0 needs of a chat holds in both looks: it reads the
// transcript, delivers a prompt, stops a turn and answers a question or an
// approval. The plain look says so with chatPart and composerPart; the omp
// look with omp's roles, which Tern reads as the same parts
// (lib/term/src/surface/part.rs), and with no part prop, since one would
// override the role.

// partProps are the props that name a part.
var partProps = []string{"chatPart", "composerPart"}

// marked reports the ids of the nodes ops add that carry a part prop.
func marked(ops []any) []string {
	var ids []string
	var walk func(n map[string]any)
	walk = func(n map[string]any) {
		for _, key := range partProps {
			if _, ok := props(n)[key]; ok {
				ids = append(ids, n["id"].(string))
				break
			}
		}
		kids, _ := n["c"].([]any)
		for _, kid := range kids {
			walk(kid.(map[string]any))
		}
	}
	for _, op := range ops {
		if op := op.([]any); op[0] == "add" {
			walk(op[4].(map[string]any))
		}
	}
	return ids
}

// The omp look asks PiG for the flat nodes and draws them with omp's
// roles alone: a prompt, a reply and a thought, as Tern reads them.
func TestOmpLookTranscriptReadsByRole(t *testing.T) {
	h, _, _ := readyWithOpts(t, Options{Omp: true})
	if got := h.session.StructuredTranscript(); got != (fe.StructuredTranscriptOptions{}) {
		t.Fatalf("structured transcript = %#v", got)
	}
	ops := h.applyOps(
		fe.Op{Kind: fe.Insert, Region: fe.RegionMain, ID: "u", Index: 0, Node: fe.MarkdownText{Role: fe.RoleUser, Text: "hi"}},
		fe.Op{Kind: fe.Insert, Region: fe.RegionMain, ID: "t", Index: 1, Node: fe.Thinking{Text: "hm"}},
		fe.Op{Kind: fe.Insert, Region: fe.RegionMain, ID: "a", Index: 2, Node: fe.MarkdownText{Role: fe.RoleAssistant, Text: "Hello"}},
	)
	if got := marked(ops); len(got) != 0 {
		t.Fatalf("nodes with a part prop = %v", got)
	}
	for id, want := range map[string]string{"n.u": "omp.user", "n.a": "omp.assistant"} {
		if n := node(ops, id); n == nil || props(n)["role"] != want {
			t.Fatalf("%s = %#v", id, n)
		}
	}
	if n := node(ops, "n.t"); n == nil || !strings.HasPrefix(terntest.StringProp(n, "role"), "omp.thinking") {
		t.Fatalf("thinking = %#v", n)
	}
	for id, text := range map[string]string{"n.u.md": "hi", "n.a.md": "Hello"} {
		if n := node(ops, id); n == nil || n["k"] != tern.KindMd || props(n)["text"] != text {
			t.Fatalf("%s = %#v", id, n)
		}
	}
}

// Tern delivers a prompt to a sendable field inside omp's composer
// (omp.editor) that holds the focus (app/tern/src/plugins/ops/agents.rs):
// the omp look's editor is that, and a send on it is PiG's.
func TestOmpLookTakesAPrompt(t *testing.T) {
	h, _, _ := readyWithOpts(t, Options{Omp: true})
	ops := h.applyOps(editorOp(fe.Insert, fe.Editor{Sendable: true}))
	if got := marked(ops); len(got) != 0 {
		t.Fatalf("nodes with a part prop = %v", got)
	}
	composer := node(ops, "dock.editor.editor")
	if composer == nil || props(composer)["role"] != "omp.editor" {
		t.Fatalf("composer = %#v", composer)
	}
	const field = "dock.editor.editor.line.input"
	if n := node(ops, field); n == nil || n["k"] != tern.KindEditor || props(n)["sendable"] != true {
		t.Fatalf("field = %#v", n)
	}
	if last := ops[len(ops)-1]; !reflect.DeepEqual(last, jsonOps(t, []any{"focus", field})[0]) {
		t.Fatalf("focus = %#v", last)
	}
	h.event(`{"ev":"send","sf":"pig","id":"` + field + `","text":"from Carly"}`)
	h.synced()
	h.mu.Lock()
	sends := append([]string(nil), h.sends...)
	h.mu.Unlock()
	if !reflect.DeepEqual(sends, []string{"from Carly"}) {
		t.Fatalf("sends = %q", sends)
	}
}

// Tern's Stop acts on the composer that has the tone "pending": the omp
// look's column has it while PiG works, and takes the "interrupt" action.
// omp's own Stop controls stay.
func TestOmpLookStopsFromTernsStop(t *testing.T) {
	h, interrupts, _ := readyWithOpts(t, Options{Omp: true})
	doc := shownBy(h.applyOps(editorOp(fe.Insert, fe.Editor{Sendable: true})))
	if tone, ok := doc["dock.editor.editor"]["tone"]; ok {
		t.Fatalf("idle composer tone = %v", tone)
	}
	ops := h.applyOps(workingOp(fe.Insert, fe.Working{Kind: fe.WorkingAgent, Message: "Working", Interruptible: true}))
	doc.Apply(ops)
	if doc["dock.editor.editor"]["tone"] != "pending" {
		t.Fatalf("composer while PiG works = %#v", doc["dock.editor.editor"])
	}
	if row := node(ops, "dock.activity.status.working"); row == nil || props(row)["role"] != "omp.working" || len(marked(ops)) != 0 {
		t.Fatalf("working row = %#v, marked %v", row, marked(ops))
	}
	for _, id := range []string{"dock.editor.editor.bar.stop", "dock.activity.status.working.stop"} {
		if node(ops, id) == nil {
			t.Fatalf("omp's %s is gone: %#v", id, ops)
		}
	}
	h.event(`{"ev":"action","sf":"pig","id":"dock.editor.editor","act":"interrupt"}`)
	h.synced()
	h.mu.Lock()
	got := *interrupts
	h.mu.Unlock()
	if got != 1 {
		t.Fatalf("interrupts after Tern's Stop = %d", got)
	}
	doc.Apply(h.applyOps(fe.Op{Kind: fe.Remove, Region: fe.RegionDock, ID: "working"}))
	if tone := doc["dock.editor.editor"]["tone"]; tone != nil {
		t.Fatalf("composer after the work = %v", tone)
	}
}

// The dialog PiG is blocked on asks in the omp look too, in the editor's
// slot of omp's dock: a permission prompt as omp's permission sheet, whose
// buttons choose, and a question as a questionnaire, whose answer chooses.
// The editor that comes back takes the focus again, so a prompt reaches it.
func TestOmpLookAsksInTheDock(t *testing.T) {
	h, _, _ := readyWithOpts(t, Options{Omp: true})
	h.applyOps(editorOp(fe.Insert, fe.Editor{Sendable: true}))

	h.block(askPermission, "Run bash?")
	ops := h.applyOps(
		fe.Op{Kind: fe.Remove, Region: fe.RegionDock, ID: "editor"},
		selectorOp(fe.Insert, "selector.1", confirmSelector()),
	)
	const ask = "dock.editor.selector.1"
	sheet := node(ops, ask)
	if sheet == nil || props(sheet)["role"] != ompPermissionRole || props(sheet)["ask"] != true || props(sheet)["composerPart"] != "composer" {
		t.Fatalf("permission ask = %#v in %#v", sheet, ops)
	}
	if add := opsOn(ops, ask)[0].([]any); add[2] != "dock.editor" {
		t.Fatalf("ask added to %v", add[2])
	}
	if len(terntest.NodesByRole(ops, ompButtonRole)) != 2 || len(terntest.NodesByKind(ops, tern.KindPicker)) != 0 {
		t.Fatalf("permission buttons = %#v", ops)
	}
	h.event(`{"ev":"action","sf":"pig","id":"` + ask + `.actions.0","act":"click"}`)
	h.synced()
	h.mu.Lock()
	actions := append([]fe.Action(nil), h.actions...)
	h.actions = nil
	h.mu.Unlock()
	if want := []fe.Action{{Node: "selector.1", Kind: fe.Choose, Item: "0"}}; !reflect.DeepEqual(actions, want) {
		t.Fatalf("approval = %#v", actions)
	}

	// PiG reports that it works again, then swaps the dialog for the editor.
	h.session.ProgramStatus("\x1b]7501;state=working:app=pig\x1b\\")
	h.out.take()
	ops = h.applyOps(
		fe.Op{Kind: fe.Remove, Region: fe.RegionDock, ID: "selector.1"},
		editorOp(fe.Insert, fe.Editor{Sendable: true}),
	)
	if last := ops[len(ops)-1]; !reflect.DeepEqual(last, jsonOps(t, []any{"focus", "dock.editor.editor.line.input"})[0]) {
		t.Fatalf("focus after the ask = %#v", ops)
	}

	h.block(askQuestion, "Which branch?")
	question := fe.Selector{Title: "Which branch?", Items: []fe.SelectorItem{{ID: "main", Label: "main"}, {ID: "dev", Label: "dev"}}, Selected: "main"}
	ops = h.applyOps(
		fe.Op{Kind: fe.Remove, Region: fe.RegionDock, ID: "editor"},
		selectorOp(fe.Insert, "selector.2", question),
	)
	const asked = "dock.editor.selector.2"
	if n := node(ops, asked); n == nil || props(n)["ask"] != true || props(n)["role"] != nil {
		t.Fatalf("question ask = %#v", n)
	}
	if n := node(ops, asked+".questions"); n == nil || n["k"] != tern.KindQuestions {
		t.Fatalf("questionnaire = %#v", ops)
	}
	h.event(`{"ev":"change","sf":"pig","id":"` + asked + `.questions","item":"` + askItem + `","value":"dev"}`)
	h.synced()
	h.mu.Lock()
	actions = append([]fe.Action(nil), h.actions...)
	h.mu.Unlock()
	if want := []fe.Action{{Node: "selector.2", Kind: fe.Choose, Item: "dev"}}; !reflect.DeepEqual(actions, want) {
		t.Fatalf("answer = %#v", actions)
	}
}

// A selector PiG is not blocked on stays omp's picker sheet in the layer.
func TestOmpLookKeepsItsPickers(t *testing.T) {
	h, _, _ := readyWithOpts(t, Options{Omp: true})
	h.applyOps(editorOp(fe.Insert, fe.Editor{Sendable: true}))
	ops := h.applyOps(
		fe.Op{Kind: fe.Remove, Region: fe.RegionDock, ID: "editor"},
		selectorOp(fe.Insert, "selector.1", confirmSelector()),
	)
	if n := node(ops, "layer.selector.1"); n == nil || node(ops, "dock.editor.selector.1") != nil || len(marked(ops)) != 0 {
		t.Fatalf("picker = %#v", ops)
	}
}

// A library frontend without the omp look gets the plain look's parts
// whatever else it sets: turns and notices are asked for beside its own
// options, and the composer, the working row and the footer are marked.
func TestLibraryFrontendKeepsTheParts(t *testing.T) {
	h, _, _ := readyWithOpts(t, Options{StructuredTranscript: fe.StructuredTranscriptOptions{FormCards: true}})
	if got := h.session.StructuredTranscript(); got != (fe.StructuredTranscriptOptions{AssistantTurns: true, Toasts: true, FormCards: true}) {
		t.Fatalf("structured transcript = %#v", got)
	}
	ops := h.applyOps(
		fe.Op{Kind: fe.Insert, Region: fe.RegionMain, ID: "u", Index: 0, Node: fe.MarkdownText{Role: fe.RoleUser, Text: "hi"}},
		workingOp(fe.Insert, fe.Working{Kind: fe.WorkingAgent, Message: "Working"}),
		editorOp(fe.Insert, fe.Editor{Sendable: true}),
	)
	for id, want := range map[string][2]string{
		"n.u":          {"chatPart", "prompt"},
		"dock.working": {"chatPart", "working"},
		"dock.editor":  {"composerPart", "composer"},
	} {
		if n := node(ops, id); n == nil || props(n)[want[0]] != want[1] {
			t.Fatalf("%s = %#v", id, n)
		}
	}
}

// What a reply holds after its parts follows them as the reply grows: the
// footer of Options.AssistantTurnFooter stays last while parts are added
// before it, and a finished turn's usage, shown to a frontend that asked
// for turns itself, joins without the reply being sent again.
func TestReplyTailFollowsItsParts(t *testing.T) {
	h, _, _ := readyWithOpts(t, Options{
		StructuredTranscript: fe.StructuredTranscriptOptions{AssistantTurns: true},
		AssistantTurnFooter: func(ctx AssistantTurnContext) (tern.WireNode, bool) {
			return tern.WireNode{K: tern.KindText, P: map[string]any{"text": "model x"}}, true
		},
	})
	turn := fe.AssistantTurn{Streaming: true, Parts: []fe.AssistantPart{thinkingPart("a.0", "Hm", true)}}
	doc := shownBy(h.applyOps(turnOp(fe.Insert, turn)))
	if doc["n.a.footer"]["text"] != "model x" || doc["n.a"]["chatPart"] != "reply" {
		t.Fatalf("insert = %#v", doc)
	}

	turn.Parts = []fe.AssistantPart{thinkingPart("a.0", "Hm", false), markdownPart("a.1", "Hel", true)}
	ops := h.applyOps(turnOp(fe.Update, turn))
	added := opsOn(ops, "n.a.1")
	if len(added) != 1 || added[0].([]any)[3] != "n.a.footer" || len(opsOn(ops, "n.a.footer")) != 0 || len(opsOn(ops, "n.a")) != 0 {
		t.Fatalf("a new part goes before the tail, which stays: %#v", ops)
	}

	turn.Parts = []fe.AssistantPart{thinkingPart("a.0", "Hm", false), markdownPart("a.1", "Hello", true)}
	if ops := h.applyOps(turnOp(fe.Update, turn)); !reflect.DeepEqual(ops, jsonOps(t, []any{"text", "n.a.1", "append", "lo"})) {
		t.Fatalf("stream = %#v", ops)
	}

	turn.Streaming = false
	turn.Parts = []fe.AssistantPart{thinkingPart("a.0", "Hm", false), markdownPart("a.1", "Hello", false)}
	turn.TurnUsage = &fe.TurnUsage{Input: 100, Output: 50, Duration: 2 * time.Second}
	ops = h.applyOps(turnOp(fe.Update, turn))
	if len(opsOn(ops, "n.a")) != 1 || opsOn(ops, "n.a")[0].([]any)[0] != "settle" {
		t.Fatalf("the reply is patched, not sent again: %#v", ops)
	}
	usage, footer := node(ops, "n.a.usage"), node(ops, "n.a.footer")
	if usage == nil || props(usage)["role"] != "pig.turn.usage" || footer == nil {
		t.Fatalf("tail of the finished turn = %#v", ops)
	}
	var order []string
	for _, op := range ops {
		if op := op.([]any); op[0] == "add" {
			order = append(order, op[1].(string))
		}
	}
	if !reflect.DeepEqual(order, []string{"n.a.usage", "n.a.footer"}) {
		t.Fatalf("tail order = %v", order)
	}
}

// The plain member shows no usage line in a reply: Tern reads a reply's
// text as the assistant's message.
func TestPlainReplyHoldsNoUsage(t *testing.T) {
	h := ready(t)
	ops := h.applyOps(turnOp(fe.Insert, fe.AssistantTurn{
		Parts:     []fe.AssistantPart{markdownPart("a.0", "Done.", false)},
		TurnUsage: &fe.TurnUsage{Input: 100, Output: 50, Duration: 2 * time.Second},
	}))
	if reply := node(ops, "n.a"); reply == nil || len(reply["c"].([]any)) != 1 || node(ops, "n.a.usage") != nil {
		t.Fatalf("reply = %#v", ops)
	}
}
