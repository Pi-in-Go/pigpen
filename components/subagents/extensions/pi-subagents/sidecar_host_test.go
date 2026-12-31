package pi_subagents_test

// A resumed session gets its fleet back (sidecar.go): session_start re-attaches the session's runs — the async widget
// shows them and the status action reads them — session_shutdown leaves the sidecar behind for the next start, and a
// session without one starts with an empty fleet. The host runs in rpc mode so the widget's rows arrive as
// ui.setWidget calls the fake host records.

import (
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	sub "github.com/MichaelKinsy/pigpen/pi-subagents"
)

// resumeSidecar is a sidecar as a recovered session writes it: one paused run with its child session pinned and its
// launch recorded — no environment (the restore rebuilds it).
const resumeSidecar = `{
  "version": 1,
  "session": "s1",
  "next": 8,
  "runs": [
    {
      "id": "run-7",
      "mode": "single",
      "name": "delegate",
      "task": "the dialogs task",
      "cwd": "C:/work/dialogs",
      "startedAt": "2026-11-21T05:17:17Z",
      "endedAt": "2026-11-21T06:18:36Z",
      "turnNotice": "Background task",
      "sessionDir": "C:/sessions",
      "sessionId": "child-7",
      "child": {
        "bin": "pig",
        "args": ["--print", "--session-dir", "C:/sessions", "--session-id", "child-7"],
        "stdin": "Task: the dialogs task",
        "cwd": "C:/work/dialogs"
      },
      "steps": [
        {
          "agent": "delegate",
          "task": "the dialogs task",
          "state": "paused",
          "startedAt": "2026-11-21T05:17:18Z",
          "endedAt": "2026-11-21T06:18:36Z",
          "session": "C:/sessions/child-7.jsonl",
          "noticeKind": "Background task"
        }
      ]
    }
  ]
}
`

// widgetRows is the last rows the named widget was given; a content that is not an array clears it.
func widgetRows(t *testing.T, h *Host, key string) []string {
	t.Helper()
	var rows []string
	seen := false
	for _, c := range h.CallsTo("ui.setWidget") {
		if c.Args["key"] != key {
			continue
		}
		seen, rows = true, nil
		if l, ok := c.Args["content"].([]any); ok {
			for _, s := range l {
				rows = append(rows, s.(string))
			}
		}
	}
	if !seen {
		t.Fatalf("the %s widget was never set", key)
	}
	return rows
}

// TestResumeCwdWhenTheRunRecordedNone covers resume's `cwd` as the original's requestCwd (its effectiveCwd =
// target.cwd ?? requestCwd): a restored run that recorded no cwd runs where the call asks, and a directory that is
// not there is refused with the original's launch preflight text before any child starts.
func TestResumeCwdWhenTheRunRecordedNone(t *testing.T) {
	// an own child capture: the shared fake appends from the child's goroutine, so this test reads its records through
	// its own mutex and waits on a signal instead of polling the shared slice
	var mu sync.Mutex
	var got []sub.ChildRequest
	launched := make(chan struct{}, 4)
	sub.SetRunChild(t, func(_ <-chan struct{}, req sub.ChildRequest) (sub.ChildResult, error) {
		mu.Lock()
		got = append(got, req)
		mu.Unlock()
		launched <- struct{}{}
		return sub.ChildResult{Stdout: "ok"}, nil
	})
	// the same restored run without its recorded cwd: the child request's (last in its object) and the run's
	noCwd := strings.Replace(resumeSidecar, ",\n        \"cwd\": \"C:/work/dialogs\"", "", 1)
	noCwd = strings.Replace(noCwd, "      \"cwd\": \"C:/work/dialogs\",\n", "", 1)
	if strings.Contains(noCwd, "C:/work/dialogs") {
		t.Fatal("the fixture still records a cwd")
	}
	cwd := tmp(t)
	sessions := tmp(t)
	writeFile(t, filepath.Join(sessions, "s1.subagents.json"), noCwd)
	session := "s1"
	h := StartHost(t, Extension(), HostOptions{Cwd: cwd, Mode: "rpc", OnCallValue: func(method string, args map[string]any) (any, string) {
		switch method {
		case "getSessionFile":
			return map[string]any{"sessionFile": filepath.Join(sessions, session+".jsonl")}, ""
		case "sessionRead":
			switch args["method"] {
			case "getSessionDir":
				return sessions, ""
			case "getSessionId":
				return session, ""
			}
		}
		return map[string]any{}, ""
	}})
	h.Fire("session_start", map[string]any{"reason": "resume"})

	// the call's cwd is the revived run's, because the run recorded none
	asked := tmp(t)
	_, failure := h.Tool("subagent_resume", map[string]any{"id": "run-7", "message": "continue in the new tree", "options": map[string]any{"cwd": asked}})
	eq(t, failure, "", "resume with a cwd")
	select {
	case <-launched:
	case <-time.After(5 * time.Second):
		t.Fatal("the revived child never ran")
	}
	mu.Lock()
	last := got[len(got)-1]
	started := len(got)
	mu.Unlock()
	eq(t, last.Cwd, asked, "the revived child runs where the call asked")

	// a cwd that is not there is refused with the original's preflight text, and no child starts
	_, failure = h.Tool("subagent_resume", map[string]any{"id": "run-7", "message": "again", "options": map[string]any{"cwd": filepath.Join(cwd, "not-there-yet")}})
	if !strings.Contains(failure, "Subagent launch aborted: cwd does not exist: "+filepath.Join(cwd, "not-there-yet")) {
		t.Errorf("resume with a missing cwd: %q", failure)
	}
	mu.Lock()
	defer mu.Unlock()
	eq(t, len(got), started, "no child started")
}

func TestResumeReattachesTheFleet(t *testing.T) {
	cwd := tmp(t)
	sessions := tmp(t)
	writeFile(t, filepath.Join(sessions, "s1.subagents.json"), resumeSidecar)
	session := "s1"
	h := StartHost(t, Extension(), HostOptions{Cwd: cwd, Mode: "rpc", OnCallValue: func(method string, args map[string]any) (any, string) {
		switch method {
		case "getSessionFile":
			return map[string]any{"sessionFile": filepath.Join(sessions, session+".jsonl")}, ""
		case "sessionRead":
			switch args["method"] {
			case "getSessionDir":
				return sessions, ""
			case "getSessionId":
				return session, ""
			}
		}
		return map[string]any{}, ""
	}})

	h.Fire("session_start", map[string]any{"reason": "resume"})

	// the async widget shows the restored run again
	rows := widgetRows(t, h, "subagent-async")
	if len(rows) == 0 || !strings.Contains(strings.Join(rows, "\n"), "paused") {
		t.Errorf("the async widget does not show the restored run: %q", rows)
	}

	// the status action reads it: the run, its paused state and the hint to revive its child session
	raw, failure := h.Tool("subagent_status", map[string]any{"id": "run-7"})
	eq(t, failure, "", "status")
	for _, want := range []string{"Run: run-7", "State: paused", "Revive: subagent"} {
		if !strings.Contains(string(raw), want) {
			t.Errorf("status is missing %q: %s", want, raw)
		}
	}

	// the session's shutdown leaves the sidecar for the next resume to find
	h.Fire("session_shutdown", map[string]any{"reason": "quit"})
	data, err := os.ReadFile(filepath.Join(sessions, "s1.subagents.json"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(data), `"state": "paused"`) || !strings.Contains(string(data), "run-7") {
		t.Errorf("the shutdown damaged the sidecar: %s", data)
	}

	// a session with no sidecar starts clean
	session = "s2"
	h.Fire("session_start", map[string]any{"reason": "startup"})
	if rows := widgetRows(t, h, "subagent-async"); len(rows) != 0 {
		t.Errorf("a session without a sidecar starts with rows: %q", rows)
	}
	if _, failure := h.Tool("subagent_status", map[string]any{"id": "run-7"}); !strings.Contains(failure, "not found") {
		t.Errorf("run-7 leaked into the new session: %q", failure)
	}
	h.Fire("session_shutdown", map[string]any{"reason": "quit"})
}
