package explore

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"strings"
)

// SpecTransition defines one transition from a SpecState on a given action.
type SpecTransition struct {
	Next   string `json:"next"`
	Output string `json:"output,omitempty"`
	Error  string `json:"error,omitempty"`
}

// SpecState defines one state in a JSON state-machine spec.
type SpecState struct {
	Fields      map[string]any            `json:"fields,omitempty"`
	Transitions map[string]SpecTransition `json:"transitions"`
}

// MachineSpec is the built-in JSON state-machine specification loaded by
// `porter explore --spec FILE`.
type MachineSpec struct {
	Version        int                  `json:"version"`
	Name           string               `json:"name"`
	InitialState   string               `json:"initialState"`
	Actions        []Action             `json:"actions"`
	Ignore         []string             `json:"ignore,omitempty"`
	States         map[string]SpecState `json:"states"`
	CandidateStart string               `json:"candidateInitialState,omitempty"`
	Candidate      map[string]SpecState `json:"candidateStates,omitempty"`
}

// LoadSpec reads and validates a JSON MachineSpec from path.
func LoadSpec(path string) (*MachineSpec, error) {
	if strings.TrimSpace(path) == "" {
		return nil, errors.New("explore spec: path is required")
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("explore spec: read %q: %w", path, err)
	}
	var ms MachineSpec
	if err := json.Unmarshal(raw, &ms); err != nil {
		return nil, fmt.Errorf("explore spec: parse %q: %w", path, err)
	}
	if strings.TrimSpace(ms.Name) == "" {
		ms.Name = "state-machine"
	}
	if strings.TrimSpace(ms.InitialState) == "" {
		return nil, fmt.Errorf("explore spec %q: initialState is required", path)
	}
	if _, ok := ms.States[ms.InitialState]; !ok {
		return nil, fmt.Errorf("explore spec %q: initialState %q not found in states", path, ms.InitialState)
	}
	if len(ms.Actions) == 0 {
		return nil, fmt.Errorf("explore spec %q: actions must not be empty", path)
	}
	return &ms, nil
}

// NewSpecRunner returns a Runner executing transitions defined in states starting
// from initialState.
func NewSpecRunner(initialState string, states map[string]SpecState) Runner {
	return RunnerFunc(func(ctx context.Context, actions []Action) (RunResult, error) {
		if err := ctx.Err(); err != nil {
			return RunResult{}, err
		}
		cur := initialState
		steps := make([]StepResult, 0, len(actions))

		for _, act := range actions {
			st, ok := states[cur]
			if !ok {
				return RunResult{}, fmt.Errorf("state %q missing from spec", cur)
			}
			tr, ok := lookupTransition(st.Transitions, act)
			if !ok {
				steps = append(steps, StepResult{
					Error: fmt.Sprintf("unsupported action %s in state %s", act.Key(), cur),
				})
				continue
			}
			if tr.Next != "" {
				cur = tr.Next
			}
			steps = append(steps, StepResult{
				Output: tr.Output,
				Error:  tr.Error,
			})
		}

		finalFields := map[string]any{"_state": cur}
		if st, ok := states[cur]; ok && len(st.Fields) > 0 {
			finalFields = make(map[string]any, len(st.Fields)+1)
			for k, v := range st.Fields {
				finalFields[k] = v
			}
			if _, hasState := finalFields["_state"]; !hasState {
				finalFields["_state"] = cur
			}
		}

		return RunResult{
			Steps:      steps,
			FinalState: finalFields,
		}, nil
	})
}

func lookupTransition(transitions map[string]SpecTransition, act Action) (SpecTransition, bool) {
	if tr, ok := transitions[act.Key()]; ok {
		return tr, true
	}
	if len(act.Args) > 0 {
		spaceKey := act.Name + " " + strings.Join(act.Args, " ")
		if tr, ok := transitions[spaceKey]; ok {
			return tr, true
		}
	}
	if tr, ok := transitions[act.Name]; ok {
		return tr, true
	}
	if tr, ok := transitions["*"]; ok {
		return tr, true
	}
	return SpecTransition{}, false
}

// RunSpec loads specPath, explores the reference state machine with bounds and
// seed, and (if candidateStates are present) verifies the candidate with W-method
// distinguishing suffixes and minimal counterexample shrinking.
func RunSpec(ctx context.Context, specPath string, bounds Bounds, seed int64) (*Report, error) {
	if ctx == nil {
		return nil, errors.New("explore: nil context")
	}
	ms, err := LoadSpec(specPath)
	if err != nil {
		return nil, err
	}
	if bounds.States <= 0 {
		bounds.States = DefaultBounds().States
	}
	if bounds.Depth <= 0 {
		bounds.Depth = DefaultBounds().Depth
	}

	refRunner := NewSpecRunner(ms.InitialState, ms.States)
	g, err := Explore(ctx, Config{
		Name:    ms.Name,
		Bounds:  bounds,
		Seed:    seed,
		Actions: ms.Actions,
		Ignore:  ms.Ignore,
	}, refRunner)
	if err != nil {
		return nil, err
	}

	rep := &Report{
		Graph:   g,
		Summary: g.Summary(),
	}

	if len(ms.Candidate) > 0 {
		candStart := ms.CandidateStart
		if strings.TrimSpace(candStart) == "" {
			candStart = ms.InitialState
		}
		candRunner := NewSpecRunner(candStart, ms.Candidate)
		ver, err := Verify(ctx, g, refRunner, candRunner)
		if err != nil {
			return nil, err
		}
		rep.Verification = ver
	}
	return rep, nil
}
