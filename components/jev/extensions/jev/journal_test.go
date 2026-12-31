package jev_test

import (
	"fmt"
	"path/filepath"
	"strings"
	"testing"
)

func customEntry(customType string, data any) map[string]any {
	return map[string]any{"type": "custom", "customType": customType, "data": data}
}

func gateJournalEntry(at int64, tool, summary string) map[string]any {
	return customEntry("jev", map[string]any{
		"kind": "gate", "at": at, "tool": tool, "summary": summary, "answers": "destructive=yes 0.99",
	})
}

func outputJournalEntry(at int64, tool, notice string, leak float64, class string, conf float64) map[string]any {
	return customEntry("jev", map[string]any{
		"kind": "output", "at": at, "tool": tool, "notice": notice,
		"leaksSecret": leak, "failureClass": class, "classConfidence": conf,
	})
}

func appendEntries(h *Host) []map[string]any {
	var out []map[string]any
	for _, c := range h.CallsTo("appendEntry") {
		m, _ := c.Args["data"].(map[string]any)
		out = append(out, map[string]any{"customType": c.Args["customType"], "data": m})
	}
	return out
}

func TestJournal_FlaggedGateIsPersistedAndClearIsNot(t *testing.T) {
	e := newEnv(t)
	t.Setenv("TYPESAFE_API_KEY", testKey)
	srv := newFakeJev(t, func(i int, _ recordedRequest) jevReply {
		if i == 0 {
			return jevReply{body: flaggedGate()}
		}
		return jevReply{body: clearGate()}
	})
	e.writeGlobal(t, jevConfig(srv, nil))
	h := start(t, e, newHostState(), HostOptions{})
	h.toolCall("bash", bash("rm -rf src"))
	appends := appendEntries(h)
	if len(appends) != 1 || appends[0]["customType"] != "jev" {
		t.Fatalf("appendEntry calls = %+v", appends)
	}
	data := appends[0]["data"].(map[string]any)
	if data["kind"] != "gate" || data["tool"] != "bash" || !strings.Contains(data["summary"].(string), "destructive 0.99") {
		t.Errorf("gate record = %v", data)
	}
	mustContain(t, "answers", data["answers"].(string), "destructive=yes 0.99")

	h.toolCall("bash", bash("git status"))
	if got := len(appendEntries(h)); got != 1 {
		t.Errorf("clear call journaled: %d appendEntry calls", got)
	}
	h.Command("jev", "log")
	mustContain(t, "log", lastNote(h), "pi-jev log: 1 of 1 kept (cap 100)", "gate bash - destructive 0.99")
}

func TestJournal_OutputLeakAndAdvicePersistedAndCleanIsNot(t *testing.T) {
	e := newEnv(t)
	t.Setenv("TYPESAFE_API_KEY", testKey)
	srv := newFakeJev(t, func(i int, _ recordedRequest) jevReply {
		switch i {
		case 0:
			return jevReply{body: outBody(0.94, "no_failure", 0.99)}
		case 1:
			return jevReply{body: outBody(0.01, "transient", 0.9)}
		default:
			return jevReply{body: outBody(0.01, "no_failure", 0.99)}
		}
	})
	e.writeGlobal(t, jevConfig(srv, nil))
	h := start(t, e, newHostState(), HostOptions{})
	h.toolResult("bash", bash("cat .env"), text("SECRET=1"), false)
	h.toolResult("bash", bash("curl x"), text("ECONNRESET"), true)
	if got := len(appendEntries(h)); got != 2 {
		t.Fatalf("appendEntry calls = %d, want 2", got)
	}
	appends := appendEntries(h)
	leak := appends[0]["data"].(map[string]any)
	if leak["kind"] != "output" || leak["notice"] != "leak" || leak["leaksSecret"] != 0.94 {
		t.Errorf("leak record = %v", leak)
	}
	advice := appends[1]["data"].(map[string]any)
	if advice["notice"] != "advice" || advice["failureClass"] != "transient" || advice["classConfidence"] != 0.9 {
		t.Errorf("advice record = %v", advice)
	}

	h.toolResult("bash", bash("true"), text("fine"), false)
	if got := len(appendEntries(h)); got != 2 {
		t.Errorf("clean output journaled: %d appendEntry calls", got)
	}
	h.Command("jev", "output")
	if got := lastNote(h); got != "info: pi-jev output: bash - none | leak 0.01 | class no_failure at 0.99" {
		t.Errorf("clean output last = %q", got)
	}
}

func TestJournal_CheckIsShownButNotJournaled(t *testing.T) {
	h, _, _ := cmdHost(t, flaggedGate(), nil)
	h.Command("jev", "check rm -rf /")
	if got := len(appendEntries(h)); got != 0 {
		t.Errorf("/jev check journaled: %d", got)
	}
	h.Command("jev", "last")
	mustContain(t, "last after check", lastNote(h), "pi-jev: check - destructive 0.99")
}

func TestJournal_RehydratesOnSessionStart(t *testing.T) {
	e := newEnv(t)
	t.Setenv("TYPESAFE_API_KEY", testKey)
	srv := newFakeJev(t, always(clearGate()))
	e.writeGlobal(t, jevConfig(srv, nil))
	hs := newHostState()
	for i := range 12 {
		if i%2 == 0 {
			hs.entries = append(hs.entries, gateJournalEntry(int64(1700000000000+int64(i)*1000), "bash", fmt.Sprintf("destructive 0.%02d", i)))
		} else {
			hs.entries = append(hs.entries, outputJournalEntry(int64(1700000000000+int64(i)*1000), "bash", "leak", 0.95, "transient", 0.9))
		}
	}
	h := start(t, e, hs, HostOptions{})
	h.Command("jev", "log")
	note := lastNote(h)
	mustContain(t, "log", note, "pi-jev log: 10 of 12 kept (cap 100)")
	h.Command("jev", "last")
	mustContain(t, "last", lastNote(h), "pi-jev: bash - destructive 0.10")
	h.Command("jev", "output")
	mustContain(t, "output", lastNote(h), "pi-jev output: bash - leak | leak 0.95 | class transient at 0.90")
}

func TestJournal_CapsAt100AndDropsBadRecords(t *testing.T) {
	e := newEnv(t)
	t.Setenv("TYPESAFE_API_KEY", testKey)
	srv := newFakeJev(t, always(clearGate()))
	e.writeGlobal(t, jevConfig(srv, nil))
	hs := newHostState()
	hs.entries = append(hs.entries,
		map[string]any{"type": "message", "id": "m1", "message": map[string]any{"role": "user", "content": "hi"}},
		customEntry("other", map[string]any{"kind": "gate"}),
		customEntry("jev", map[string]any{"kind": "gate", "at": "bad", "tool": "bash", "summary": "x"}),
		customEntry("jev", map[string]any{"kind": "output", "at": 1, "tool": "bash", "notice": "none", "leaksSecret": 0.1}),
		customEntry("jev", map[string]any{"kind": "gate", "at": 1, "tool": "", "summary": "x"}),
		customEntry("jev", map[string]any{"kind": "gate", "at": 1, "tool": "bash", "summary": "kept"}),
	)
	for i := range 150 {
		hs.entries = append(hs.entries, gateJournalEntry(int64(1700000000000+int64(i)), "bash", "destructive 0.5"))
	}
	h := start(t, e, hs, HostOptions{})
	h.Command("jev", "log")
	mustContain(t, "log", lastNote(h), "pi-jev log: 10 of 100 kept (cap 100)")
	h.Command("jev", "")
	mustContain(t, "status", lastNote(h), "journal 100")
}

func TestJournal_WriteAndReadFailuresFailOpen(t *testing.T) {
	e := newEnv(t)
	t.Setenv("TYPESAFE_API_KEY", testKey)
	srv := newFakeJev(t, always(flaggedGate()))
	e.writeGlobal(t, jevConfig(srv, nil))
	hs := newHostState()
	h := start(t, e, hs, HostOptions{OnCall: func(method string, args map[string]any) (map[string]any, string) {
		if method == "appendEntry" || method == "watchSessionLog" {
			return nil, "journal unavailable"
		}
		return hs.onCall(method, args)
	}})
	if block, _ := h.toolCall("bash", bash("rm -rf src")); block {
		t.Error("a journal write failure changed the shadow verdict")
	}
	if !h.anyNotification("jev shadow: bash - destructive 0.99") {
		t.Errorf("notifications = %q", h.notifications())
	}
	// The record stays in memory even though the host could not persist it.
	h.Command("jev", "log")
	mustContain(t, "log", lastNote(h), "pi-jev log: 1 of 1 kept (cap 100)")
}

func TestJournal_ReadFailureStartsWithEmptyJournal(t *testing.T) {
	e := newEnv(t)
	t.Setenv("TYPESAFE_API_KEY", testKey)
	srv := newFakeJev(t, always(clearGate()))
	e.writeGlobal(t, jevConfig(srv, nil))
	hs := newHostState()
	h := start(t, e, hs, HostOptions{OnCall: func(method string, args map[string]any) (map[string]any, string) {
		if method == "watchSessionLog" {
			return nil, "session log unavailable"
		}
		return hs.onCall(method, args)
	}})
	h.Command("jev", "log")
	mustContain(t, "log", lastNote(h), "journal is empty")
	h.toolCall("bash", bash("ls"))
	if srv.count() != 1 {
		t.Fatalf("requests after a journal read failure = %d", srv.count())
	}
}

func TestConfig_UnknownAndUnusableKeysWarnAtStartup(t *testing.T) {
	e := newEnv(t)
	t.Setenv("TYPESAFE_API_KEY", testKey)
	srv := newFakeJev(t, always(clearGate()))
	cfg := jevConfig(srv, map[string]any{
		"maxStateChars": 8000,
		"bogus":         1,
		"gate": map[string]any{
			"mode":    "loud",
			"nope":    true,
			"tools":   []any{},
			"blockOn": map[string]any{"destructive": 2, "bogus": 1},
		},
		"output": map[string]any{"bad": 1, "outputChars": -4},
	})
	e.writeGlobal(t, cfg)
	h := start(t, e, newHostState(), HostOptions{})
	path := filepath.Join(e.agent, "pi-jev.json")
	for _, key := range []string{
		"maxStateChars", "bogus", "gate.mode", "gate.nope", "gate.tools",
		"gate.blockOn.destructive", "gate.blockOn.bogus", "output.bad", "output.outputChars",
	} {
		want := path + ": ignored " + key + " (unknown key or unusable value)"
		if !h.anyNotification(want) {
			t.Errorf("missing warning %q in %q", want, h.notifications())
		}
	}
	h.toolCall("bash", bash("ls"))
	if srv.count() != 1 {
		t.Fatalf("requests = %d: valid config keys beside ignored ones must still apply", srv.count())
	}
}

func TestConfig_UnknownProjectKeysWarnToo(t *testing.T) {
	e := newEnv(t)
	t.Setenv("TYPESAFE_API_KEY", testKey)
	srv := newFakeJev(t, always(clearGate()))
	e.writeGlobal(t, jevConfig(srv, nil))
	e.writeProject(t, map[string]any{
		"maxStateChars": 1,
		"gate":          map[string]any{"nope": 1},
		"output":        map[string]any{"blockOn": 1},
	})
	h := start(t, e, newHostState(), HostOptions{})
	path := filepath.Join(e.cwd, ".pig", "pi-jev.json")
	for _, key := range []string{"maxStateChars", "gate.nope", "output.blockOn"} {
		want := path + ": ignored " + key + " (unknown key or unusable value)"
		if !h.anyNotification(want) {
			t.Errorf("missing warning %q in %q", want, h.notifications())
		}
	}
}
