package explore

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strings"
)

// machine models the explored graph using ONLY externally observable outputs
// (StepResult.Canonical) and transition edges, for computing W-method
// distinguishing suffixes.
type machine struct {
	next   [][]int
	answer [][]string
	hasAns [][]bool
}

type plan struct {
	sequences [][]int
	checked   int
	capped    bool
	alike     int
	untaken   int
}

func machineOf(g *Graph) *machine {
	n := len(g.Actions)
	m := &machine{
		next:   make([][]int, len(g.States)),
		answer: make([][]string, len(g.States)),
		hasAns: make([][]bool, len(g.States)),
	}
	for i := range g.States {
		m.next[i] = make([]int, n)
		m.answer[i] = make([]string, n)
		m.hasAns[i] = make([]bool, n)
		for a := 0; a < n; a++ {
			m.next[i][a] = unset
		}
	}
	for _, t := range g.Transitions {
		if t.To != nil {
			m.next[t.From][t.Action] = *t.To
		}
	}
	for i, s := range g.States {
		for a := 0; a < n; a++ {
			if s.Failed != nil || a >= len(s.recorded) || !s.recorded[a] || a >= len(s.Answers) {
				continue
			}
			m.answer[i][a] = s.Answers[a].Canonical()
			m.hasAns[i][a] = true
		}
	}
	return m
}

func (m *machine) differ(a, b, act int) bool {
	if !m.hasAns[a][act] || !m.hasAns[b][act] {
		return false
	}
	return m.answer[a][act] != m.answer[b][act]
}

func (m *machine) separates(a, b int, seq []int) bool {
	x, y := a, b
	for _, act := range seq {
		if x == y {
			return false
		}
		if m.differ(x, y, act) {
			return true
		}
		px, py := m.next[x][act], m.next[y][act]
		if px == unset || py == unset {
			return false
		}
		x, y = px, py
	}
	return false
}

// separations computes, for every pair of states, the first action of a shortest
// distinguishing suffix by reverse BFS from 1-step observable differences.
type separations struct {
	m     *machine
	size  int
	first []int
}

func separationsOf(m *machine) *separations {
	size := len(m.next)
	actions := 0
	if size > 0 {
		actions = len(m.next[0])
	}
	first := make([]int, size*size)
	for i := range first {
		first[i] = unset
	}
	before := make([][][]int, size)
	for s := range before {
		before[s] = make([][]int, actions)
	}
	for s, row := range m.next {
		for a, to := range row {
			if to != unset {
				before[to][a] = append(before[to][a], s)
			}
		}
	}

	var queue [][2]int
	for a := 0; a < size; a++ {
		for b := a + 1; b < size; b++ {
			for act := 0; act < actions; act++ {
				if m.differ(a, b, act) {
					first[a*size+b] = act
					queue = append(queue, [2]int{a, b})
					break
				}
			}
		}
	}
	for len(queue) > 0 {
		a, b := queue[0][0], queue[0][1]
		queue = queue[1:]
		for act := 0; act < actions; act++ {
			for _, x := range before[a][act] {
				for _, y := range before[b][act] {
					lo, hi := min(x, y), max(x, y)
					if lo != hi && first[lo*size+hi] == unset {
						first[lo*size+hi] = act
						queue = append(queue, [2]int{lo, hi})
					}
				}
			}
		}
	}
	return &separations{m: m, size: size, first: first}
}

func (s *separations) known(a, b int) bool {
	return a != b && s.first[min(a, b)*s.size+max(a, b)] != unset
}

func (s *separations) suffix(a, b int) []int {
	x, y := a, b
	var seq []int
	for len(seq) < s.size*s.size {
		if !s.known(x, y) {
			return nil
		}
		act := s.first[min(x, y)*s.size+max(x, y)]
		seq = append(seq, act)
		if s.m.differ(x, y, act) {
			return seq
		}
		px, py := s.m.next[x][act], s.m.next[y][act]
		if px == unset || py == unset {
			return nil
		}
		x, y = px, py
	}
	return nil
}

func (s *separations) identify(target int, live []int) [][]int {
	type other struct {
		seq   []int
		state int
	}
	var others []other
	for _, u := range live {
		if u == target {
			continue
		}
		if seq := s.suffix(target, u); seq != nil {
			others = append(others, other{seq: seq, state: u})
		}
	}
	sort.SliceStable(others, func(i, j int) bool {
		if len(others[i].seq) != len(others[j].seq) {
			return len(others[i].seq) < len(others[j].seq)
		}
		return others[i].state < others[j].state
	})
	told := make([]bool, len(others))
	var set [][]int
	for i := range others {
		if told[i] {
			continue
		}
		for j := i; j < len(others); j++ {
			if !told[j] && s.m.separates(target, others[j].state, others[i].seq) {
				told[j] = true
			}
		}
		set = append(set, others[i].seq)
	}
	return set
}

func seqLess(a, b []int) bool {
	for i := 0; i < len(a) && i < len(b); i++ {
		if a[i] != b[i] {
			return a[i] < b[i]
		}
	}
	return len(a) < len(b)
}

func startsWith(seq, prefix []int) bool {
	if len(prefix) > len(seq) {
		return false
	}
	for i := range prefix {
		if seq[i] != prefix[i] {
			return false
		}
	}
	return true
}

func withoutPrefixes(seqs [][]int) [][]int {
	sort.SliceStable(seqs, func(i, j int) bool { return seqLess(seqs[i], seqs[j]) })
	var unique [][]int
	for i, r := range seqs {
		if i > 0 && !seqLess(seqs[i-1], r) && !seqLess(r, seqs[i-1]) {
			continue
		}
		unique = append(unique, r)
	}
	var out [][]int
	for i, r := range unique {
		if i+1 < len(unique) && startsWith(unique[i+1], r) {
			continue
		}
		out = append(out, r)
	}
	return out
}

func (g *Graph) getPlan() *plan {
	if g.plan == nil {
		limit := g.MaxScenarios
		if limit <= 0 {
			limit = DefaultMaxScenarios
		}
		g.plan = g.planWithin(limit)
	}
	return g.plan
}

func (g *Graph) planWithin(limit int) *plan {
	n := len(g.Actions)
	var seqs [][]int
	for _, s := range g.States {
		if s.Failed != nil || n == 0 {
			seqs = append(seqs, append([]int(nil), s.Path...))
		}
	}
	after := func(t Transition) []int {
		s := g.States[t.From]
		return append(append([]int(nil), s.Path...), t.Action)
	}

	p := &plan{}
	taken := min(len(g.Transitions), max(limit-len(seqs), 0))
	if taken < len(g.Transitions) {
		p.capped = true
		p.untaken = len(g.Transitions) - taken
	}
	for _, t := range g.Transitions[:taken] {
		seqs = append(seqs, after(t))
	}
	if n == 0 || len(g.Transitions) == 0 || len(g.States) > CheckedStates {
		if len(g.States) > CheckedStates {
			p.capped = true
		}
		p.sequences = withoutPrefixes(seqs)
		return p
	}

	m := machineOf(g)
	seps := separationsOf(m)
	var live []int
	for _, s := range g.States {
		if s.Failed == nil {
			live = append(live, s.ID)
		}
	}
	for i, a := range live {
		for _, b := range live[i+1:] {
			if !seps.known(a, b) {
				p.alike++
			}
		}
	}

	type target struct {
		transition bool
		path       []int
		state      int
	}
	var targets []target
	for _, s := range g.States {
		if s.Failed == nil && len(s.Path) == 0 {
			targets = append(targets, target{false, nil, s.ID})
		}
	}
	for _, t := range g.Transitions {
		if t.To != nil {
			targets = append(targets, target{true, after(t), *t.To})
		}
	}

	budget := max(limit-len(seqs), 0)
	added := 0
	sets := make(map[int][][]int)
	for _, t := range targets {
		set, ok := sets[t.state]
		if !ok {
			set = seps.identify(t.state, live)
			sets[t.state] = set
		}
		if added+len(set) > budget {
			p.capped = true
			break
		}
		added += len(set)
		for _, suffix := range set {
			seqs = append(seqs, append(append([]int(nil), t.path...), suffix...))
		}
		if t.transition && len(set) > 0 {
			p.checked++
		}
	}

	p.sequences = withoutPrefixes(seqs)
	return p
}

// Scenarios returns all W-method verification action sequences (every transition
// followed by distinguishing suffixes separating its target state).
func (g *Graph) Scenarios() [][]Action {
	p := g.getPlan()
	out := make([][]Action, len(p.sequences))
	for i, seq := range p.sequences {
		out[i] = g.actionsFor(seq)
	}
	return out
}

// Summary returns the exploration summary metrics for g.
func (g *Graph) Summary() Summary {
	p := g.getPlan()
	return Summary{
		Name:        g.Name,
		States:      len(g.States),
		Transitions: len(g.Transitions),
		Scenarios:   len(p.sequences),
		Deepest:     g.Deepest,
		Actions:     len(g.Actions),
		Checked:     p.checked,
		Capped:      p.capped,
		StoppedBy:   g.StoppedBy,
		Unrecorded:  g.Unrecorded,
		Alike:       p.alike,
		Untaken:     p.untaken,
		Bounds:      g.Bounds,
		Seed:        g.Seed,
	}
}

// DistinguishingSuffix returns the shortest action sequence distinguishing
// stateA from stateB, or nil if no explored action sequence separates them.
func (g *Graph) DistinguishingSuffix(stateA, stateB int) []Action {
	if stateA < 0 || stateA >= len(g.States) || stateB < 0 || stateB >= len(g.States) {
		return nil
	}
	seps := separationsOf(machineOf(g))
	idxSeq := seps.suffix(stateA, stateB)
	if len(idxSeq) == 0 {
		return nil
	}
	return g.actionsFor(idxSeq)
}

// FailureDetail describes a W-method discrepancy and its shrunk minimal counterexample.
type FailureDetail struct {
	OriginalSequence []string `json:"originalSequence"`
	MinimalSequence  []string `json:"minimalSequence"`
	StepIndex        int      `json:"stepIndex"`
	Expected         string   `json:"expected"`
	Observed         string   `json:"observed"`
}

// VerifyReport holds the results of running W-method verification against a candidate Runner.
type VerifyReport struct {
	TotalSequences int             `json:"totalSequences"`
	Passed         int             `json:"passed"`
	Failed         int             `json:"failed"`
	Failures       []FailureDetail `json:"failures,omitempty"`
}

// OK reports whether every W-method verification sequence matched the reference.
func (r *VerifyReport) OK() bool {
	return r != nil && r.Failed == 0
}

// Verify executes every W-method sequence from g against cand (comparing against
// ref when non-nil, or g.Simulate when ref is nil) and shrinks any failing
// transition sequence to a 1-minimal counterexample.
func Verify(ctx context.Context, g *Graph, ref, cand Runner) (*VerifyReport, error) {
	if ctx == nil {
		return nil, errors.New("explore verify: nil context")
	}
	if g == nil {
		return nil, errors.New("explore verify: nil graph")
	}
	if cand == nil {
		return nil, errors.New("explore verify: nil candidate runner")
	}

	seqs := g.Scenarios()
	rep := &VerifyReport{TotalSequences: len(seqs)}
	seenMinimal := make(map[string]bool)

	for _, seq := range seqs {
		if err := ctx.Err(); err != nil {
			return nil, fmt.Errorf("explore verify cancelled: %w", err)
		}

		failIdx, expStr, gotStr, mismatch, err := checkSequence(ctx, g, ref, cand, seq)
		if err != nil {
			return nil, err
		}
		if !mismatch {
			rep.Passed++
			continue
		}

		rep.Failed++
		minimal, mIdx, mExp, mGot, err := shrinkSequence(ctx, g, ref, cand, seq, failIdx, expStr, gotStr)
		if err != nil {
			return nil, err
		}
		minLabels := actionsToStrings(minimal)
		key := strings.Join(minLabels, "\x00")
		if !seenMinimal[key] {
			seenMinimal[key] = true
			rep.Failures = append(rep.Failures, FailureDetail{
				OriginalSequence: actionsToStrings(seq),
				MinimalSequence:  minLabels,
				StepIndex:        mIdx,
				Expected:         mExp,
				Observed:         mGot,
			})
		}
	}

	return rep, nil
}

func checkSequence(ctx context.Context, g *Graph, ref, cand Runner, seq []Action) (stepIdx int, expected, observed string, mismatch bool, err error) {
	var refRes RunResult
	if ref != nil {
		refRes, err = ref.RunSequence(ctx, seq)
		if err != nil {
			return 0, "", "", false, fmt.Errorf("explore verify reference run: %w", err)
		}
	} else {
		var ok bool
		refRes, ok = g.Simulate(seq)
		if !ok {
			return 0, "", "", false, nil
		}
	}

	candRes, err := cand.RunSequence(ctx, seq)
	if err != nil {
		return 0, "", "", false, fmt.Errorf("explore verify candidate run: %w", err)
	}

	limit := min(len(refRes.Steps), len(candRes.Steps))
	for i := 0; i < limit; i++ {
		exp := refRes.Steps[i].Canonical()
		got := candRes.Steps[i].Canonical()
		if exp != got {
			return i, exp, got, true, nil
		}
	}
	if len(refRes.Steps) != len(candRes.Steps) {
		return limit, fmt.Sprintf("steps=%d", len(refRes.Steps)), fmt.Sprintf("steps=%d", len(candRes.Steps)), true, nil
	}
	return 0, "", "", false, nil
}

// shrinkSequence deterministically minimizes a failing transition sequence:
// first by shortest failing prefix, then by 1-minimal single-action deletion.
func shrinkSequence(
	ctx context.Context,
	g *Graph,
	ref, cand Runner,
	seq []Action,
	failIdx int,
	expStr, gotStr string,
) (best []Action, bestIdx int, bestExp, bestGot string, err error) {
	best = append([]Action(nil), seq...)
	bestIdx = failIdx
	bestExp = expStr
	bestGot = gotStr

	// 1. Prefix shrinking: find shortest prefix that still triggers a mismatch.
	for k := 1; k < len(best); k++ {
		idx, exp, got, mm, cerr := checkSequence(ctx, g, ref, cand, best[:k])
		if cerr != nil {
			return nil, 0, "", "", cerr
		}
		if mm {
			best = append([]Action(nil), best[:k]...)
			bestIdx = idx
			bestExp = exp
			bestGot = got
			break
		}
	}

	// 2. 1-minimal deletion passes: drop intermediate actions if failure persists.
	for len(best) > 1 {
		reduced := false
		for i := 0; i < len(best); i++ {
			trial := make([]Action, 0, len(best)-1)
			trial = append(trial, best[:i]...)
			trial = append(trial, best[i+1:]...)
			idx, exp, got, mm, cerr := checkSequence(ctx, g, ref, cand, trial)
			if cerr != nil {
				return nil, 0, "", "", cerr
			}
			if mm {
				best = trial
				bestIdx = idx
				bestExp = exp
				bestGot = got
				reduced = true
				break
			}
		}
		if !reduced {
			break
		}
	}
	return best, bestIdx, bestExp, bestGot, nil
}

func actionsToStrings(actions []Action) []string {
	out := make([]string, len(actions))
	for i, a := range actions {
		out[i] = a.String()
	}
	return out
}

// Report combines exploration graph, summary, and optional W-method verification.
type Report struct {
	Graph        *Graph        `json:"graph"`
	Summary      Summary       `json:"summary"`
	Verification *VerifyReport `json:"verification,omitempty"`
}

// OK reports whether exploration succeeded and any candidate verification passed.
func (r *Report) OK() bool {
	if r == nil || r.Graph == nil {
		return false
	}
	if r.Verification != nil {
		return r.Verification.OK()
	}
	return true
}

// FormatJSON renders Report as indented JSON.
func (r *Report) FormatJSON() (string, error) {
	raw, err := json.MarshalIndent(r, "", "  ")
	if err != nil {
		return "", fmt.Errorf("explore: marshal report: %w", err)
	}
	return string(raw) + "\n", nil
}

// FormatMarkdown renders Report as a structured Markdown summary.
func (r *Report) FormatMarkdown() string {
	var b strings.Builder
	s := r.Summary
	b.WriteString("# Porter Stateful Transition Exploration Report\n\n")
	fmt.Fprintf(&b, "- **Machine:** `%s`\n", s.Name)
	fmt.Fprintf(&b, "- **States:** %d | **Transitions:** %d | **Max Depth:** %d | **W-Method Sequences:** %d (checked=%d)\n",
		s.States, s.Transitions, s.Deepest, s.Scenarios, s.Checked)
	fmt.Fprintf(&b, "- **Bounds:** states=%d, depth=%d, seed=%d\n", s.Bounds.States, s.Bounds.Depth, s.Seed)
	if len(s.StoppedBy) > 0 {
		stops := make([]string, len(s.StoppedBy))
		for i, sb := range s.StoppedBy {
			stops[i] = string(sb)
		}
		fmt.Fprintf(&b, "- **Stopped By:** %s\n", strings.Join(stops, ", "))
	}
	if s.Alike > 0 {
		fmt.Fprintf(&b, "- **Indistinguishable State Pairs:** %d\n", s.Alike)
	}

	if r.Graph != nil && len(r.Graph.States) > 0 {
		b.WriteString("\n## Discovered States\n\n| State | Shortest Reaching Sequence |\n| --- | --- |\n")
		for _, st := range r.Graph.States {
			path := strings.ReplaceAll(r.Graph.PathText(st), "|", `\|`)
			fmt.Fprintf(&b, "| `S%d` | `%s` |\n", st.ID, path)
		}
	}

	if r.Verification != nil {
		verdict := "PASS"
		if !r.Verification.OK() {
			verdict = "FAIL"
		}
		fmt.Fprintf(&b, "\n## W-Method Verification: **%s** (%d/%d sequences passed)\n",
			verdict, r.Verification.Passed, r.Verification.TotalSequences)
		if len(r.Verification.Failures) > 0 {
			b.WriteString("\n| Minimal Failing Sequence | Step | Expected | Observed |\n| --- | ---: | --- | --- |\n")
			for _, f := range r.Verification.Failures {
				seq := strings.ReplaceAll(strings.Join(f.MinimalSequence, " -> "), "|", `\|`)
				exp := strings.ReplaceAll(f.Expected, "|", `\|`)
				got := strings.ReplaceAll(f.Observed, "|", `\|`)
				fmt.Fprintf(&b, "| `%s` | %d | `%s` | `%s` |\n", seq, f.StepIndex, exp, got)
			}
		}
	}
	return b.String()
}
