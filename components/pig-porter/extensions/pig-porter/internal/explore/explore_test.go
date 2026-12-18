package explore

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func hiddenSuffixMachine(buggy bool) Runner {
	return RunnerFunc(func(_ context.Context, actions []Action) (RunResult, error) {
		// 3-state machine:
		// S0 --step--> S1 --step--> S2 (self-loops on S2)
		// S0 and S1 have IDENTICAL immediate outputs:
		//   step  -> "ok"
		//   probe -> "zero"
		// S2 has:
		//   step  -> "ok"
		//   probe -> "one"
		// Buggy port keeps S1 stuck at S0 after the first `step`, so every 1-step
		// output matches S0, and only `[step, step, probe]` reveals the defect.
		state := 0
		steps := make([]StepResult, 0, len(actions))
		for _, a := range actions {
			switch a.Name {
			case "step":
				if buggy {
					if state == 0 {
						state = 0 // planted state-loss bug!
					} else if state < 2 {
						state++
					}
				} else if state < 2 {
					state++
				}
				steps = append(steps, StepResult{Output: "ok"})
			case "probe":
				if state == 2 {
					steps = append(steps, StepResult{Output: "one"})
				} else {
					steps = append(steps, StepResult{Output: "zero"})
				}
			case "noop":
				steps = append(steps, StepResult{Output: "noop"})
			default:
				steps = append(steps, StepResult{Error: "unknown"})
			}
		}
		return RunResult{
			Steps:      steps,
			FinalState: map[string]any{"phase": state},
		}, nil
	})
}

func TestExplore_BFSAndWMethodDistinguishingSuffix(t *testing.T) {
	cfg := Config{
		Name:   "ThreePhase",
		Bounds: Bounds{States: 20, Depth: 5},
		Seed:   42,
		Actions: []Action{
			{Name: "step"},
			{Name: "probe"},
			{Name: "noop"},
		},
	}

	g, err := Explore(context.Background(), cfg, hiddenSuffixMachine(false))
	if err != nil {
		t.Fatalf("Explore: %v", err)
	}
	if len(g.States) != 3 {
		t.Fatalf("states = %d, want 3", len(g.States))
	}
	if g.Summary().Alike != 0 {
		t.Fatalf("alike = %d, want 0 (all states distinguishable via W-method suffixes)", g.Summary().Alike)
	}

	// Verify S0 and S1 share identical 1-step answers, yet DistinguishingSuffix finds [step, probe].
	var s0, s1 int = -1, -1
	for _, st := range g.States {
		switch st.Fields["phase"] {
		case 0:
			s0 = st.ID
		case 1:
			s1 = st.ID
		}
	}
	if s0 < 0 || s1 < 0 {
		t.Fatalf("missing phase 0/1 states: %+v", g.States)
	}
	suffix := g.DistinguishingSuffix(s0, s1)
	if len(suffix) != 2 || suffix[0].Name != "step" || suffix[1].Name != "probe" {
		t.Fatalf("DistinguishingSuffix(S0, S1) = %v, want [step, probe]", suffix)
	}

	// Verify clean candidate passes 100%.
	cleanRep, err := Verify(context.Background(), g, hiddenSuffixMachine(false), hiddenSuffixMachine(false))
	if err != nil {
		t.Fatalf("Verify clean: %v", err)
	}
	if !cleanRep.OK() || cleanRep.Failed != 0 {
		t.Fatalf("expected clean candidate to pass: %+v", cleanRep)
	}

	// Verify buggy candidate fails via W-method suffix and shrinks to minimal [step, step, probe].
	buggyRep, err := Verify(context.Background(), g, hiddenSuffixMachine(false), hiddenSuffixMachine(true))
	if err != nil {
		t.Fatalf("Verify buggy: %v", err)
	}
	if buggyRep.OK() || len(buggyRep.Failures) == 0 {
		t.Fatalf("expected buggy candidate to fail W-method verification: %+v", buggyRep)
	}
	gotMin := strings.Join(buggyRep.Failures[0].MinimalSequence, " -> ")
	if gotMin != "step -> step -> probe" {
		t.Fatalf("minimal failing sequence = %q, want %q", gotMin, "step -> step -> probe")
	}
}

func TestExplore_BoundsAndSeedDeterminism(t *testing.T) {
	cfg := Config{
		Name:   "Bounded",
		Bounds: Bounds{States: 2, Depth: 1},
		Seed:   7,
		Actions: []Action{
			{Name: "step"},
			{Name: "probe"},
			{Name: "noop"},
		},
	}

	g1, err := Explore(context.Background(), cfg, hiddenSuffixMachine(false))
	if err != nil {
		t.Fatalf("Explore g1: %v", err)
	}
	g2, err := Explore(context.Background(), cfg, hiddenSuffixMachine(false))
	if err != nil {
		t.Fatalf("Explore g2: %v", err)
	}

	if len(g1.States) != 2 {
		t.Fatalf("states = %d, want 2", len(g1.States))
	}
	if len(g1.StoppedBy) == 0 {
		t.Fatalf("expected StoppedBy to record bound")
	}

	j1, _ := g1.FormatJSON()
	j2, _ := g2.FormatJSON()
	if j1 != j2 {
		t.Fatalf("same seed produced non-deterministic JSON:\n%s\nvs\n%s", j1, j2)
	}
}

func TestExplore_JSONSpecModeAndShrinking(t *testing.T) {
	dir := t.TempDir()
	specPath := filepath.Join(dir, "machine.json")

	specData := MachineSpec{
		Version:      1,
		Name:         "slash-plan-mode",
		InitialState: "idle",
		Actions: []Action{
			{Name: "/plan", Args: []string{"on"}},
			{Name: "/plan", Args: []string{"off"}},
			{Name: "run"},
		},
		States: map[string]SpecState{
			"idle": {
				Fields: map[string]any{"mode": "idle"},
				Transitions: map[string]SpecTransition{
					"/plan(on)":  {Next: "armed", Output: "ok"},
					"/plan(off)": {Next: "idle", Output: "ok"},
					"run":        {Next: "idle", Output: "executed"},
				},
			},
			"armed": {
				Fields: map[string]any{"mode": "armed"},
				Transitions: map[string]SpecTransition{
					"/plan(on)":  {Next: "armed", Output: "ok"},
					"/plan(off)": {Next: "idle", Output: "ok"},
					"run":        {Next: "armed", Output: "planned-only"},
				},
			},
		},
		Candidate: map[string]SpecState{
			"idle": {
				Fields: map[string]any{"mode": "idle"},
				Transitions: map[string]SpecTransition{
					// Bug: /plan(on) forgets to transition to armed!
					"/plan(on)":  {Next: "idle", Output: "ok"},
					"/plan(off)": {Next: "idle", Output: "ok"},
					"run":        {Next: "idle", Output: "executed"},
				},
			},
			"armed": {
				Fields: map[string]any{"mode": "armed"},
				Transitions: map[string]SpecTransition{
					"/plan(on)":  {Next: "armed", Output: "ok"},
					"/plan(off)": {Next: "idle", Output: "ok"},
					"run":        {Next: "armed", Output: "planned-only"},
				},
			},
		},
	}

	raw, err := json.MarshalIndent(specData, "", "  ")
	if err != nil {
		t.Fatalf("marshal spec: %v", err)
	}
	if err := os.WriteFile(specPath, raw, 0o644); err != nil {
		t.Fatalf("write spec: %v", err)
	}

	rep, err := RunSpec(context.Background(), specPath, Bounds{States: 20, Depth: 4}, 123)
	if err != nil {
		t.Fatalf("RunSpec: %v", err)
	}
	if rep.OK() {
		t.Fatalf("expected RunSpec to fail on buggy candidate, got OK")
	}
	if rep.Verification == nil || len(rep.Verification.Failures) != 1 {
		t.Fatalf("expected 1 unique minimal failure, got %+v", rep.Verification)
	}
	minSeq := strings.Join(rep.Verification.Failures[0].MinimalSequence, " -> ")
	if minSeq != "/plan(on) -> run" {
		t.Fatalf("minimal sequence = %q, want %q", minSeq, "/plan(on) -> run")
	}
	md := rep.FormatMarkdown()
	if !strings.Contains(md, "slash-plan-mode") || !strings.Contains(md, "/plan(on) -> run") {
		t.Fatalf("unexpected markdown:\n%s", md)
	}
}
