package pi_subagents_test

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	sub "github.com/MichaelKinsy/pigpen/pi-subagents"
)

// The status tool's context usage end to end: the child's session transcript gives the window and tokens, and the
// host's model registry gives the context limit.
func TestStatusToolShowsContextUsage(t *testing.T) {
	cwd := tmp(t)
	withTempHome(t)
	t.Setenv("PIG_SUBAGENT", "")
	prevDir := sub.ChildSessionDirFor()
	sub.SetChildSessionDir(tmp(t))
	t.Cleanup(func() { sub.SetChildSessionDir(prevDir) })
	writeFile(t, filepath.Join(cwd, ".pi", "agents", "helper.md"), agentMD("helper", "Helps", "You help."))
	sub.SetRunChild(t, func(done <-chan struct{}, req sub.ChildRequest) (sub.ChildResult, error) {
		dir, id := "", ""
		for i := 0; i+1 < len(req.Args); i++ {
			switch req.Args[i] {
			case "--session-dir":
				dir = req.Args[i+1]
			case "--session-id":
				id = req.Args[i+1]
			}
		}
		if dir != "" && id != "" {
			body := `{"type":"session","id":"c1","version":3,"timestamp":"2024-01-01T00:00:00Z","cwd":"/w"}` + "\n" +
				`{"type":"message","id":"m1","timestamp":"2024-01-01T00:00:01Z","message":{"role":"user","content":[{"type":"text","text":"Task: t"}]}}` + "\n" +
				`{"type":"message","id":"m2","timestamp":"2024-01-01T00:00:02Z","message":{"role":"assistant","content":[{"type":"text","text":"ok"}],"stopReason":"stop","model":"p/m","usage":{"input":40000,"output":1160000,"cacheRead":44000,"cacheWrite":0,"totalTokens":1244000}}}` + "\n"
			_ = os.WriteFile(filepath.Join(dir, "2024-01-01T00-00-00-000Z_"+id+".jsonl"), []byte(body), 0o644)
		}
		return sub.ChildResult{Stdout: "ok"}, nil
	})
	h := StartHost(t, Extension(), HostOptions{Cwd: cwd, OnCallValue: func(method string, args map[string]any) (any, string) {
		if method == "getModel" {
			return map[string]any{"contextWindow": 200000}, ""
		}
		return map[string]any{}, ""
	}})
	raw, failure := h.Tool("subagent", map[string]any{"agent": "helper", "task": "t", "async": true})
	eq(t, failure, "", "async launch")
	content := toolContent(t, raw)
	start := strings.Index(content, "[")
	end := strings.Index(content, "]")
	if start < 0 || end < start {
		t.Fatalf("no run id in receipt: %s", content)
	}
	id := content[start+1 : end]
	deadline := time.Now().Add(2 * time.Second)
	for {
		raw, failure = h.Tool("subagent_status", map[string]any{"id": id})
		eq(t, failure, "", "status")
		content = toolContent(t, raw)
		if strings.Contains(content, "State: complete") && strings.Contains(content, "ctx 84k/200k (42%)") {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("status never showed the context usage:\n%s", content)
		}
		time.Sleep(5 * time.Millisecond)
	}
	if !strings.Contains(content, "1.2M tok") {
		t.Errorf("status lacks tokens spent:\n%s", content)
	}
}
