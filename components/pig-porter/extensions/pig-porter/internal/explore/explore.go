// Package explore implements a deterministic BFS + W-method stateful
// transition explorer for CLI, slash-command, and API state machines.
//
// Core BFS state-graph discovery, canonical state keying, W-method separating
// suffix generation, and prefix-subsumption planning are adapted from
// boracomet/go-anything (github.com/boracomet/go-anything, commit ce1aa28efa,
// MIT, internal/explore/{explore,plan}.go).
package explore

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strings"
)

const (
	// DefaultMaxRuns caps total Runner invocations during a single Explore call.
	DefaultMaxRuns = 30_000
	// DefaultMaxScenarios caps total W-method verification sequences in a Plan.
	DefaultMaxScenarios = 10_000
	// CheckedStates caps full W-method pairwise separation checking.
	CheckedStates = 2_000
	unset         = -1
)

// Bounds limits BFS state-graph exploration.
type Bounds struct {
	States int `json:"states"`
	Depth  int `json:"depth"`
}

// DefaultBounds returns the default exploration bounds (100 states, depth 8).
func DefaultBounds() Bounds {
	return Bounds{States: 100, Depth: 8}
}

// Bound names which exploration limit stopped BFS expansion.
type Bound string

const (
	BoundStates Bound = "states"
	BoundDepth  Bound = "depth"
	BoundRuns   Bound = "runs"
)

// Action represents one CLI command, slash command, or API operation.
type Action struct {
	Name string   `json:"name"`
	Args []string `json:"args,omitempty"`
}

// Key returns a canonical identifier for matching actions in specs and maps.
func (a Action) Key() string {
	if len(a.Args) == 0 {
		return a.Name
	}
	return fmt.Sprintf("%s(%s)", a.Name, strings.Join(a.Args, ", "))
}

// String renders Action in human-readable form.
func (a Action) String() string {
	return a.Key()
}

// StepResult captures the observable outcome of one Action execution.
type StepResult struct {
	Output     string         `json:"output,omitempty"`
	Error      string         `json:"error,omitempty"`
	State      map[string]any `json:"state,omitempty"`
	Unrecorded bool           `json:"unrecorded,omitempty"`
	Missing    bool           `json:"missing,omitempty"`
}

// Canonical returns a normalized string representation of StepResult's
// externally observable output/error (excluding hidden internal state).
func (s StepResult) Canonical() string {
	if s.Unrecorded {
		return "$unrecorded"
	}
	if s.Missing {
		return "$missing"
	}
	if s.Error != "" {
		return "error:" + s.Error
	}
	return "ok:" + s.Output
}

// RunResult holds the sequence of step outcomes and optional state snapshot
// produced by executing an action sequence from the initial state.
type RunResult struct {
	Steps      []StepResult   `json:"steps"`
	FinalState map[string]any `json:"finalState,omitempty"`
	Unrecorded bool           `json:"unrecorded,omitempty"`
}

// Runner executes a sequence of Actions starting from a fresh initial state.
type Runner interface {
	RunSequence(ctx context.Context, actions []Action) (RunResult, error)
}

// RunnerFunc adapts a function to the Runner interface.
type RunnerFunc func(ctx context.Context, actions []Action) (RunResult, error)

// RunSequence implements Runner.
func (f RunnerFunc) RunSequence(ctx context.Context, actions []Action) (RunResult, error) {
	return f(ctx, actions)
}

// Config configures one BFS + W-method state exploration run.
type Config struct {
	Name         string   `json:"name"`
	Bounds       Bounds   `json:"bounds"`
	Seed         int64    `json:"seed"`
	Actions      []Action `json:"actions"`
	Ignore       []string `json:"ignore,omitempty"`
	MaxRuns      int      `json:"maxRuns,omitempty"`
	MaxScenarios int      `json:"maxScenarios,omitempty"`
}

// State is one distinct reachable state discovered by BFS.
type State struct {
	ID       int            `json:"id"`
	Path     []int          `json:"path"`
	Fields   map[string]any `json:"fields,omitempty"`
	Answers  []StepResult   `json:"answers"`
	Failed   *StepResult    `json:"failed,omitempty"`
	recorded []bool
}

// Transition is an edge from state From via Action to state To (nil if unexplored).
type Transition struct {
	From   int  `json:"from"`
	Action int  `json:"action"`
	To     *int `json:"to"`
}

// Graph is the explored state machine and its derived W-method verification plan.
type Graph struct {
	Name         string       `json:"name"`
	Bounds       Bounds       `json:"bounds"`
	Seed         int64        `json:"seed"`
	Actions      []Action     `json:"actions"`
	Ignore       []string     `json:"ignore,omitempty"`
	States       []State      `json:"states"`
	Transitions  []Transition `json:"transitions"`
	Deepest      int          `json:"deepest"`
	StoppedBy    []Bound      `json:"stoppedBy,omitempty"`
	Runs         int          `json:"runs"`
	Unrecorded   int          `json:"unrecorded"`
	MaxScenarios int          `json:"-"`
	plan         *plan
}

// Summary summarizes an explored state graph and W-method plan.
type Summary struct {
	Name        string  `json:"name"`
	States      int     `json:"states"`
	Transitions int     `json:"transitions"`
	Scenarios   int     `json:"scenarios"`
	Deepest     int     `json:"deepest"`
	Actions     int     `json:"actions"`
	Checked     int     `json:"checked"`
	Capped      bool    `json:"capped,omitempty"`
	StoppedBy   []Bound `json:"stoppedBy,omitempty"`
	Unrecorded  int     `json:"unrecorded,omitempty"`
	Alike       int     `json:"alike,omitempty"`
	Untaken     int     `json:"untaken,omitempty"`
	Bounds      Bounds  `json:"bounds"`
	Seed        int64   `json:"seed"`
}

type pendingNode struct {
	path []int
	via  *[2]int
}

// Explore searches the state machine breadth-first within cfg.Bounds using run.
func Explore(ctx context.Context, cfg Config, run Runner) (*Graph, error) {
	if ctx == nil {
		return nil, errors.New("explore: nil context")
	}
	if run == nil {
		return nil, errors.New("explore: nil runner")
	}
	bounds := cfg.Bounds
	if bounds.States == 0 && bounds.Depth == 0 {
		bounds = DefaultBounds()
	}
	maxRuns := cfg.MaxRuns
	if maxRuns <= 0 {
		maxRuns = DefaultMaxRuns
	}
	maxScenarios := cfg.MaxScenarios
	if maxScenarios <= 0 {
		maxScenarios = DefaultMaxScenarios
	}

	actions := orderActionsDeterministically(cfg.Actions, cfg.Seed)
	g := &Graph{
		Name:         cfg.Name,
		Bounds:       bounds,
		Seed:         cfg.Seed,
		Actions:      actions,
		Ignore:       append([]string(nil), cfg.Ignore...),
		States:       []State{},
		Transitions:  []Transition{},
		MaxScenarios: maxScenarios,
	}

	stop := func(b Bound) {
		for _, s := range g.StoppedBy {
			if s == b {
				return
			}
		}
		g.StoppedBy = append(g.StoppedBy, b)
	}

	if bounds.States <= 0 {
		return g, nil
	}

	n := len(actions)
	width := max(n, 1)
	index := make(map[string]int)
	frontier := []pendingNode{{path: []int{}}}

	link := func(p pendingNode, to *int) {
		if p.via != nil {
			g.Transitions = append(g.Transitions, Transition{From: p.via[0], Action: p.via[1], To: to})
		}
	}

	for depth := 0; len(frontier) > 0; depth++ {
		if err := ctx.Err(); err != nil {
			return nil, fmt.Errorf("explore cancelled: %w", err)
		}

		// Each frontier node needs 1 baseline run (for state fields) + n action probes (when n > 0).
		runsPerNode := 1 + n
		if n == 0 {
			runsPerNode = 1
		}
		room := max(maxRuns-g.Runs, 0) / runsPerNode
		if len(frontier) > room {
			stop(BoundRuns)
			for _, p := range frontier[room:] {
				link(p, nil)
			}
			frontier = frontier[:room]
			if len(frontier) == 0 {
				break
			}
		}

		var next []pendingNode
		for _, p := range frontier {
			if err := ctx.Err(); err != nil {
				return nil, fmt.Errorf("explore cancelled: %w", err)
			}

			baseSeq := g.actionsFor(p.path)
			baseRes, err := run.RunSequence(ctx, baseSeq)
			if err != nil {
				return nil, fmt.Errorf("explore base sequence: %w", err)
			}
			g.Runs++

			var fields map[string]any
			if len(baseRes.FinalState) > 0 {
				fields = withoutFields(baseRes.FinalState, g.Ignore)
			}

			var failed *StepResult
			for idx := range baseRes.Steps {
				if baseRes.Steps[idx].Error != "" && len(p.path) == 0 {
					f := baseRes.Steps[idx]
					failed = &f
					break
				}
			}

			recorded := make([]bool, width)
			answers := make([]StepResult, n)
			anyRecorded := !baseRes.Unrecorded

			if n == 0 {
				recorded[0] = !baseRes.Unrecorded
			} else {
				anyRecorded = false
				for a := 0; a < n; a++ {
					seq := g.actionsFor(append(append([]int{}, p.path...), a))
					stepRes, err := run.RunSequence(ctx, seq)
					if err != nil {
						return nil, fmt.Errorf("explore step sequence: %w", err)
					}
					g.Runs++

					if stepRes.Unrecorded {
						g.Unrecorded++
						answers[a] = StepResult{Unrecorded: true}
						continue
					}
					recorded[a] = true
					anyRecorded = true
					if len(stepRes.Steps) > len(p.path) {
						answers[a] = stepRes.Steps[len(p.path)]
					} else {
						answers[a] = StepResult{Missing: true}
					}
				}
			}

			if !anyRecorded {
				if n == 0 {
					g.Unrecorded++
				}
				link(p, nil)
				continue
			}

			key := stateKey(failed, fields, answers)
			if known, ok := index[key]; ok {
				link(p, &known)
				continue
			}
			if len(g.States) >= bounds.States {
				stop(BoundStates)
				link(p, nil)
				continue
			}

			id := len(g.States)
			index[key] = id
			link(p, &id)
			if depth > g.Deepest {
				g.Deepest = depth
			}

			expand := failed == nil && n > 0
			if expand && depth < bounds.Depth {
				for a := 0; a < n; a++ {
					if recorded[a] {
						via := [2]int{id, a}
						next = append(next, pendingNode{
							path: append(append([]int{}, p.path...), a),
							via:  &via,
						})
					}
				}
			} else if expand {
				stop(BoundDepth)
				for a := 0; a < n; a++ {
					if recorded[a] {
						g.Transitions = append(g.Transitions, Transition{From: id, Action: a})
					}
				}
			}

			g.States = append(g.States, State{
				ID:       id,
				Path:     append([]int(nil), p.path...),
				Fields:   fields,
				Answers:  answers,
				Failed:   failed,
				recorded: recorded,
			})
		}
		frontier = next
	}

	return g, nil
}

func (g *Graph) actionsFor(path []int) []Action {
	out := make([]Action, len(path))
	for i, idx := range path {
		out[i] = g.Actions[idx]
	}
	return out
}

func orderActionsDeterministically(actions []Action, seed int64) []Action {
	out := make([]Action, len(actions))
	copy(out, actions)
	if seed == 0 || len(out) <= 1 {
		return out
	}
	rng := splitmix64(uint64(seed))
	for i := len(out) - 1; i > 0; i-- {
		rng = splitmix64(rng ^ uint64(i))
		j := int(rng % uint64(i+1))
		out[i], out[j] = out[j], out[i]
	}
	return out
}

func splitmix64(x uint64) uint64 {
	z := x + 0x9E3779B97F4A7C15
	z = (z ^ (z >> 30)) * 0xBF58476D1CE4E5B9
	z = (z ^ (z >> 27)) * 0x94D049BB133111EB
	return z ^ (z >> 31)
}

func withoutFields(fields map[string]any, ignore []string) map[string]any {
	if len(fields) == 0 {
		return nil
	}
	drop := make(map[string]bool, len(ignore))
	for _, k := range ignore {
		drop[k] = true
	}
	out := make(map[string]any, len(fields))
	for k, v := range fields {
		if !drop[k] {
			out[k] = v
		}
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

func stateKey(failed *StepResult, fields map[string]any, answers []StepResult) string {
	if failed != nil {
		b, _ := json.Marshal(map[string]any{"failed": failed.Canonical()}) // best-effort: fixed primitive map
		return string(b)
	}
	ansKeys := make([]string, len(answers))
	for i, a := range answers {
		ansKeys[i] = a.Canonical()
	}
	// encoding/json sorts map keys deterministically.
	b, _ := json.Marshal(map[string]any{
		"fields":  fields,
		"answers": ansKeys,
	}) // best-effort: JSON-safe state snapshot
	return string(b)
}

// Simulate replays actions against the explored state graph when transitions are known.
func (g *Graph) Simulate(actions []Action) (RunResult, bool) {
	if len(g.States) == 0 {
		return RunResult{}, false
	}
	actionIndex := make(map[string]int, len(g.Actions))
	for i, a := range g.Actions {
		actionIndex[a.Key()] = i
	}
	next := make([][]int, len(g.States))
	for i := range next {
		next[i] = make([]int, len(g.Actions))
		for j := range next[i] {
			next[i][j] = unset
		}
	}
	for _, t := range g.Transitions {
		if t.To != nil {
			next[t.From][t.Action] = *t.To
		}
	}

	cur := 0
	steps := make([]StepResult, 0, len(actions))
	for _, a := range actions {
		aIdx, ok := actionIndex[a.Key()]
		if !ok || cur < 0 || cur >= len(g.States) || aIdx >= len(g.States[cur].Answers) {
			return RunResult{}, false
		}
		steps = append(steps, g.States[cur].Answers[aIdx])
		to := next[cur][aIdx]
		if to == unset {
			return RunResult{}, false
		}
		cur = to
	}
	return RunResult{
		Steps:      steps,
		FinalState: g.States[cur].Fields,
	}, true
}

// PathText renders a state's shortest reaching action sequence.
func (g *Graph) PathText(s State) string {
	if len(s.Path) == 0 {
		return "<init>"
	}
	parts := make([]string, len(s.Path))
	for i, idx := range s.Path {
		parts[i] = g.Actions[idx].String()
	}
	return strings.Join(parts, " -> ")
}

// SequenceText renders a slice of Actions as a readable transition path.
func SequenceText(actions []Action) string {
	if len(actions) == 0 {
		return "<empty>"
	}
	parts := make([]string, len(actions))
	for i, a := range actions {
		parts[i] = a.String()
	}
	return strings.Join(parts, " -> ")
}

// FormatJSON renders Summary + Graph metadata as indented JSON.
func (g *Graph) FormatJSON() (string, error) {
	payload := struct {
		Summary     Summary    `json:"summary"`
		States      []State    `json:"states"`
		Transitions []Transition `json:"transitions"`
		Scenarios   [][]string `json:"wMethodSequences"`
	}{
		Summary:     g.Summary(),
		States:      g.States,
		Transitions: g.Transitions,
		Scenarios:   g.ScenarioLabels(),
	}
	raw, err := json.MarshalIndent(payload, "", "  ")
	if err != nil {
		return "", fmt.Errorf("explore: marshal graph: %w", err)
	}
	return string(raw) + "\n", nil
}

// ScenarioLabels returns each W-method test sequence rendered as action labels.
func (g *Graph) ScenarioLabels() [][]string {
	seqs := g.Scenarios()
	out := make([][]string, len(seqs))
	for i, seq := range seqs {
		labels := make([]string, len(seq))
		for j, a := range seq {
			labels[j] = a.String()
		}
		out[i] = labels
	}
	return out
}

// CoverageRow reports transition and state-discovery counts per action.
type CoverageRow struct {
	Action      string `json:"action"`
	Transitions int    `json:"transitions"`
	Found       int    `json:"found"`
}

// Coverage computes per-action transition and new-state discovery metrics.
func (g *Graph) Coverage() []CoverageRow {
	rows := make([]CoverageRow, len(g.Actions))
	for i, a := range g.Actions {
		rows[i].Action = a.String()
	}
	for _, t := range g.Transitions {
		if t.Action >= 0 && t.Action < len(rows) {
			rows[t.Action].Transitions++
		}
	}
	for _, s := range g.States {
		if len(s.Path) > 0 {
			last := s.Path[len(s.Path)-1]
			if last >= 0 && last < len(rows) {
				rows[last].Found++
			}
		}
	}
	sort.SliceStable(rows, func(i, j int) bool {
		return rows[i].Action < rows[j].Action
	})
	return rows
}
