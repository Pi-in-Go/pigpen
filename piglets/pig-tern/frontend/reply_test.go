package frontend

import (
	"reflect"
	"testing"

	fe "github.com/MichaelKinsy/PiG/extensions/sdk/frontend"
)

// turnOp is an op on the assistant message "a" of main.
func turnOp(kind fe.OpKind, turn fe.AssistantTurn) fe.Op {
	return fe.Op{Kind: kind, Region: fe.RegionMain, ID: "a", Node: turn}
}

func thinkingPart(id, text string, streaming bool) fe.AssistantPart {
	return fe.AssistantPart{ID: id, Thinking: &fe.Thinking{Text: text, Streaming: streaming}}
}

func markdownPart(id, text string, streaming bool) fe.AssistantPart {
	return fe.AssistantPart{ID: id, Markdown: &fe.MarkdownText{Role: fe.RoleAssistant, Text: text, Streaming: streaming}}
}

// The member asks PiG for one node per assistant message, and for its
// notices as toasts.
func TestSessionAsksForAssistantTurns(t *testing.T) {
	var s fe.Session = newSession(fe.Env{Getenv: func(string) string { return "" }})
	structured, ok := s.(fe.StructuredTranscriptSession)
	if !ok || structured.StructuredTranscript() != (fe.StructuredTranscriptOptions{AssistantTurns: true, Toasts: true}) {
		t.Fatalf("structured transcript = %#v, %v", structured, ok)
	}
}

// An assistant message is one reply, the shape Tern's chat parts read: a
// col whose children are its thoughts, live while they stream, and its
// text. It streams by text appends on its last part, a part that starts
// is added to the reply, and the end of the message settles it.
func TestAssistantTurnIsOneReply(t *testing.T) {
	h := ready(t)
	ops := h.applyOps(turnOp(fe.Insert, fe.AssistantTurn{Streaming: true, Parts: []fe.AssistantPart{thinkingPart("a.0", "Read", true)}}))
	want := jsonOps(t, []any{"add", "n.a", "main", nil, map[string]any{"id": "n.a", "k": "col", "p": map[string]any{"role": "pig.assistant", "chatPart": "reply"}, "c": []any{
		map[string]any{"id": "n.a.0", "k": "section", "p": map[string]any{"head": "Thinking", "role": "pig.thinking", "chatPart": "thought", "collapsible": true, "collapsed": false, "live": true}, "c": []any{
			map[string]any{"id": "n.a.0.md", "k": "md", "p": map[string]any{"text": "Read", "stream": true}},
		}},
	}}})
	if !reflect.DeepEqual(ops, want) {
		t.Fatalf("insert =\n%#v\nwant\n%#v", ops, want)
	}
	for _, tc := range []struct {
		name string
		turn fe.AssistantTurn
		want []any
	}{
		{"a thought grows", fe.AssistantTurn{Streaming: true, Parts: []fe.AssistantPart{thinkingPart("a.0", "Read the file", true)}},
			jsonOps(t, []any{"text", "n.a.0.md", "append", " the file"})},
		{"the text starts", fe.AssistantTurn{Streaming: true, Parts: []fe.AssistantPart{thinkingPart("a.0", "Read the file first.", false), markdownPart("a.1", "It", true)}},
			jsonOps(t,
				[]any{"text", "n.a.0.md", "append", " first."},
				[]any{"set", "n.a.0.md", map[string]any{"stream": false}},
				[]any{"set", "n.a.0", map[string]any{"collapsed": false, "live": false}},
				[]any{"add", "n.a.1", "n.a", nil, map[string]any{"id": "n.a.1", "k": "md", "p": map[string]any{"text": "It", "stream": true}}},
			)},
		{"the text grows", fe.AssistantTurn{Streaming: true, Parts: []fe.AssistantPart{thinkingPart("a.0", "Read the file first.", false), markdownPart("a.1", "It holds", true)}},
			jsonOps(t, []any{"text", "n.a.1", "append", " holds"})},
		{"the message ends", fe.AssistantTurn{Parts: []fe.AssistantPart{thinkingPart("a.0", "Read the file first.", false), markdownPart("a.1", "It holds a list.", false)}},
			jsonOps(t,
				[]any{"text", "n.a.1", "append", " a list."},
				[]any{"set", "n.a.1", map[string]any{"stream": false}},
				[]any{"settle", "n.a"},
			)},
		{"the user hides thinking", fe.AssistantTurn{Parts: []fe.AssistantPart{
			{ID: "a.0", Thinking: &fe.Thinking{Text: "Read the file first.", Hidden: true}}, markdownPart("a.1", "It holds a list.", false)}},
			jsonOps(t,
				[]any{"set", "n.a.0", map[string]any{"collapsed": true, "live": false}},
				[]any{"settle", "n.a"},
			)},
	} {
		if got := h.applyOps(turnOp(fe.Update, tc.turn)); !reflect.DeepEqual(got, tc.want) {
			t.Fatalf("%s: ops =\n%#v\nwant\n%#v", tc.name, got, tc.want)
		}
	}
}

// A message that only called tools is an empty reply, which Tern folds
// with the work around it, and its tool calls stay nodes of main after
// it: the work fold groups main's children, and cx.agents gives a tool
// after a reply to that reply.
func TestToolOnlyTurnIsAnEmptyReplyBeforeItsTools(t *testing.T) {
	h := ready(t)
	ops := h.applyOps(
		turnOp(fe.Insert, fe.AssistantTurn{}),
		fe.Op{Kind: fe.Insert, Region: fe.RegionMain, ID: "t", Index: 1, Node: fe.ToolCard{Name: "bash", Status: fe.ToolRunning}},
	)
	if len(ops) != 3 || !reflect.DeepEqual(ops[1], jsonOps(t, []any{"settle", "n.a"})[0]) {
		t.Fatalf("ops = %#v", ops)
	}
	reply, tool := ops[0].([]any), ops[2].([]any)
	if n := reply[4].(map[string]any); reply[2] != "main" || n["k"] != "col" || n["c"] != nil || !reflect.DeepEqual(props(n), map[string]any{"role": "pig.assistant", "chatPart": "reply"}) {
		t.Fatalf("reply = %#v", reply)
	}
	if tool[1] != "n.t" || tool[2] != "main" || tool[3] != nil || tool[4].(map[string]any)["k"] != "tool" {
		t.Fatalf("tool = %#v", tool)
	}
}

// A message that stopped short (the user aborted it, or its request
// failed) is an interrupted reply that ends in PiG's error line, so Tern
// takes it for no answer. A part that still arrives goes before the line,
// and a message that recovers loses both.
func TestStoppedTurnIsAnInterruptedReply(t *testing.T) {
	h := ready(t)
	aborted := []string{"\x1b[31mOperation aborted\x1b[39m"}
	ops := h.applyOps(turnOp(fe.Insert, fe.AssistantTurn{Parts: []fe.AssistantPart{markdownPart("a.0", "It", false)}, TerminalError: aborted}))
	reply := node(ops, "n.a")
	if props(reply)["interrupted"] != true || len(reply["c"].([]any)) != 2 ||
		!reflect.DeepEqual(reply["c"].([]any)[1], map[string]any{"id": "n.a.e", "k": "ansi", "p": map[string]any{"text": aborted[0]}}) {
		t.Fatalf("aborted = %#v", ops)
	}

	h = ready(t)
	streaming := fe.AssistantTurn{Streaming: true, Parts: []fe.AssistantPart{markdownPart("a.0", "It", true)}}
	h.applyOps(turnOp(fe.Insert, streaming))
	stopped := fe.AssistantTurn{Parts: []fe.AssistantPart{markdownPart("a.0", "It", false)}, TerminalError: aborted}
	want := jsonOps(t,
		[]any{"set", "n.a.0", map[string]any{"stream": false}},
		[]any{"set", "n.a", map[string]any{"interrupted": true}},
		[]any{"add", "n.a.e", "n.a", nil, map[string]any{"id": "n.a.e", "k": "ansi", "p": map[string]any{"text": aborted[0]}}},
		[]any{"settle", "n.a"},
	)
	if ops := h.applyOps(turnOp(fe.Update, stopped)); !reflect.DeepEqual(ops, want) {
		t.Fatalf("stop =\n%#v\nwant\n%#v", ops, want)
	}
	stopped.Parts = append(stopped.Parts, markdownPart("a.1", "late", false))
	if ops := h.applyOps(turnOp(fe.Update, stopped)); len(ops) != 2 || ops[0].([]any)[1] != "n.a.1" || ops[0].([]any)[3] != "n.a.e" {
		t.Fatalf("a part after the error line = %#v", ops)
	}
	stopped.TerminalError = nil
	want = jsonOps(t,
		[]any{"set", "n.a", map[string]any{"interrupted": false}},
		[]any{"del", "n.a.e"},
		[]any{"settle", "n.a"},
	)
	if ops := h.applyOps(turnOp(fe.Update, stopped)); !reflect.DeepEqual(ops, want) {
		t.Fatalf("recovered =\n%#v\nwant\n%#v", ops, want)
	}
}

// A message whose parts are no longer the ones sent is replaced whole, in
// its place, and its text then streams into the new last part.
func TestTurnWithOtherPartsIsReplaced(t *testing.T) {
	h := ready(t)
	h.applyOps(
		turnOp(fe.Insert, fe.AssistantTurn{Streaming: true, Parts: []fe.AssistantPart{thinkingPart("a.0", "Hm", false), markdownPart("a.1", "It", true)}}),
		fe.Op{Kind: fe.Insert, Region: fe.RegionMain, ID: "t", Index: 1, Node: fe.ToolCard{Name: "bash", Status: fe.ToolRunning}},
	)
	ops := h.applyOps(turnOp(fe.Update, fe.AssistantTurn{Streaming: true, Parts: []fe.AssistantPart{markdownPart("a.0", "It", true)}}))
	if len(ops) != 2 || !reflect.DeepEqual(ops[0], jsonOps(t, []any{"del", "n.a"})[0]) || ops[1].([]any)[3] != "n.t" || node(ops, "n.a.0")["k"] != "md" {
		t.Fatalf("replace = %#v", ops)
	}
	ops = h.applyOps(turnOp(fe.Update, fe.AssistantTurn{Streaming: true, Parts: []fe.AssistantPart{markdownPart("a.0", "It is", true)}}))
	if want := jsonOps(t, []any{"text", "n.a.0", "append", " is"}); !reflect.DeepEqual(ops, want) {
		t.Fatalf("stream after the replace = %#v", ops)
	}
}

// With omp's roles the reply and its thoughts take them on the same shape,
// and no part of their own: Tern reads omp's roles as the parts, and a part
// prop would override the role.
func TestOmpRolesAssistantTurn(t *testing.T) {
	h := readyOmpRoles(t)
	ops := h.applyOps(turnOp(fe.Insert, fe.AssistantTurn{Streaming: true, Parts: []fe.AssistantPart{thinkingPart("a.0", "Hm", false), markdownPart("a.1", "Hel", true)}}))
	want := jsonOps(t, []any{"add", "n.a", "main", nil, map[string]any{"id": "n.a", "k": "col", "p": map[string]any{"role": "omp.assistant"}, "c": []any{
		map[string]any{"id": "n.a.0", "k": "section", "p": map[string]any{"head": "Thinking", "role": "omp.thinking", "collapsible": true, "collapsed": false, "live": false}, "c": []any{
			map[string]any{"id": "n.a.0.md", "k": "md", "p": map[string]any{"text": "Hm", "stream": false}},
		}},
		map[string]any{"id": "n.a.1", "k": "md", "p": map[string]any{"text": "Hel", "stream": true}},
	}}})
	if !reflect.DeepEqual(ops, want) {
		t.Fatalf("insert =\n%#v\nwant\n%#v", ops, want)
	}
	ops = h.applyOps(turnOp(fe.Update, fe.AssistantTurn{Streaming: true, Parts: []fe.AssistantPart{thinkingPart("a.0", "Hm", false), markdownPart("a.1", "Hello", true)}}))
	if want := jsonOps(t, []any{"text", "n.a.1", "append", "lo"}); !reflect.DeepEqual(ops, want) {
		t.Fatalf("stream = %#v", ops)
	}
}
