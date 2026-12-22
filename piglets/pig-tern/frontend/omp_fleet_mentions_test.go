package frontend

import (
	"reflect"
	"testing"

	fe "github.com/MichaelKinsy/PiG/extensions/sdk/frontend"
)

func fleetMark(t string, from, to int, href, status string) map[string]any {
	return map[string]any{"t": t, "from": from, "to": to, "href": href, "status": status}
}

// upstream: packages/coding-agent/test/fleet/fleet-threads.test.ts, "chip
// agent:// and proc:// references to known items as their ids, leaving bare
// names and unknown ids as written".
func TestOmpFleetMentionsChipOnlyExplicitReferences(t *testing.T) {
	known := map[string]ompFleetKnown{
		"UxDialogs": {kind: "agent", status: "running"},
		"bg_4":      {kind: "job", status: "failed"},
		"Main":      {kind: "agent", status: "running"},
	}
	text := "UxDialogs: agent://UxDialogs is editing; proc://bg_4 failed. Main, agent://Gone and agent://all wait."
	out, marks, ok := ompFleetMentions(text, known)
	want := []any{
		fleetMark("UxDialogs", 11, 20, "agent://UxDialogs", "running"),
		fleetMark("bg_4", 33, 37, "job://bg_4", "failed"),
	}
	if !ok || out != "UxDialogs: UxDialogs is editing; bg_4 failed. Main, agent://Gone and agent://all wait." || !reflect.DeepEqual(marks, want) {
		t.Fatalf("mentions = %q %#v %v", out, marks, ok)
	}
	// A bare word that names an item is prose.
	if out, marks, ok := ompFleetMentions("UxDialogs is editing; bg_4 failed. Main waits.", known); ok || marks != nil || out != "UxDialogs is editing; bg_4 failed. Main waits." {
		t.Fatalf("bare names = %q %#v %v", out, marks, ok)
	}
}

// upstream: "chip a code span holding just a reference, leaving other code,
// links, longer URLs and resource paths as written".
func TestOmpFleetMentionsCodeSpansLinksAndPaths(t *testing.T) {
	agents := map[string]ompFleetKnown{
		"run":      {kind: "agent", status: "done"},
		"run.lint": {kind: "agent", status: "running"},
	}
	kept := "`agent://run --help`, agent://run/output, x.dev/agent://run, [run](agent://run) and\n```sh\n`agent://run`\n```\n"
	out, marks, ok := ompFleetMentions(kept+"`agent://run.lint` ends after agent://run.", agents)
	text := kept + "run.lint ends after run."
	want := []any{
		fleetMark("run.lint", len(kept), len(kept)+8, "agent://run.lint", "running"),
		fleetMark("run", len(text)-4, len(text)-1, "agent://run", "done"),
	}
	if !ok || out != text || !reflect.DeepEqual(marks, want) {
		t.Fatalf("mentions = %q %#v %v", out, marks, ok)
	}
	// HTML and its content are not prose; offsets count UTF-16 units.
	out, marks, ok = ompFleetMentions("<b>agent://run</b> 😀 agent://run", agents)
	if !ok || out != "<b>agent://run</b> 😀 run" || !reflect.DeepEqual(marks, []any{fleetMark("run", 22, 25, "agent://run", "done")}) {
		t.Fatalf("html and astral = %q %#v %v", out, marks, ok)
	}
}

// A settled reply chips the references to the session's agents and jobs, a
// streaming one does not yet, and a click on a chip opens the item.
func TestOmpReplyChipsFleetReferences(t *testing.T) {
	snap := AgentHubSnapshot{Agents: []AgentHubItem{{ID: "Scout", Status: "running"}}}
	hud := ProgressHudSnapshot{Jobs: []JobHudItem{{ID: "bg_1", Status: "failed"}}}
	h, _, _ := readyWithOpts(t, Options{
		Omp:                 true,
		AgentHubSnapshot:    func() AgentHubSnapshot { return snap },
		ProgressHudSnapshot: func() ProgressHudSnapshot { return hud },
	})
	const text = "Scout is on it: agent://Scout, and proc://bg_1 failed."
	ops := h.applyOps(fe.Op{Kind: fe.Insert, Region: fe.RegionMain, ID: "a", Index: 0, Node: fe.MarkdownText{Role: fe.RoleAssistant, Text: text, Streaming: true}})
	if n := node(ops, "n.a.md"); n == nil || props(n)["text"] != text || props(n)["marks"] != nil {
		t.Fatalf("streaming reply = %#v", n)
	}
	doc := shownBy(ops)
	doc.Apply(h.applyOps(fe.Op{Kind: fe.Update, Region: fe.RegionMain, ID: "a", Index: 0, Node: fe.MarkdownText{Role: fe.RoleAssistant, Text: text}}))
	got := doc["n.a.md"]
	want := jsonOps(t, []any{
		fleetMark("Scout", 16, 21, "agent://Scout", "running"),
		fleetMark("bg_1", 27, 31, "job://bg_1", "failed"),
	})[0]
	if got["text"] != "Scout is on it: Scout, and bg_1 failed." || !reflect.DeepEqual(got["marks"], want) {
		t.Fatalf("settled reply = %#v", got)
	}
	h.applyOps(editorOp(fe.Insert, fe.Editor{Sendable: true}))
	h.event(`{"ev":"action","sf":"pig","id":"n.a.md","act":"fleet.thread","value":"bg_1"}`)
	h.synced()
	h.mu.Lock()
	sends := append([]string(nil), h.sends...)
	h.mu.Unlock()
	if !reflect.DeepEqual(sends, []string{"/jobs"}) {
		t.Fatalf("sends after a job chip = %q", sends)
	}
}
