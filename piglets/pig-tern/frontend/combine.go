package frontend

import (
	"slices"
	"sync"

	fe "github.com/Pi-in-Go/PiG/extensions/sdk/frontend"
)

// Or returns a dual-mode Frontend that tries native first and falls through to
// fallback whenever native declines (returns nil, nil) or fails to open, AND
// whenever native triggers Env.Fallback mid-run (for example on hello timeout
// or surface close).
//
// Mid-run fallback is handled seamlessly on PiG's owner loop: the combinator
// intercepts native's Env.Fallback call, closes native on the next owner-loop
// call (Apply, HandleInput, InputReady, Columns, Screen, ProgramStatus,
// Suspend, Resume, or Close), opens fallback with the original Env, replays
// InputReady if it already fired and replays the current frame tree state
// (theme, mark, session file, main/dock/overlay nodes) as a full Insert frame.
// If fallback itself declines or fails to open, the original Env.Fallback is
// invoked so PiG can fall back to its built-in ANSI renderer.
func Or(native, fallback fe.Frontend) fe.Frontend {
	if native == nil {
		return fallback
	}
	if fallback == nil {
		return native
	}
	return orFrontend{native: native, fallback: fallback}
}

type orFrontend struct {
	native, fallback fe.Frontend
}

func (o orFrontend) Open(env fe.Env) (fe.Session, error) {
	w := &orSession{
		origEnv:  env,
		fallback: o.fallback,
		regions: map[fe.Region][]trackedNode{
			fe.RegionMain:    nil,
			fe.RegionDock:    nil,
			fe.RegionOverlay: nil,
		},
	}
	nativeEnv := env
	nativeEnv.Fallback = func(reason string) {
		w.mu.Lock()
		if !w.wantFallback && !w.closed {
			w.wantFallback = true
			w.fallbackReason = reason
		}
		w.mu.Unlock()
	}
	sess, err := o.native.Open(nativeEnv)
	if err != nil || sess == nil {
		return o.fallback.Open(env)
	}
	w.active = sess
	return w, nil
}

type trackedNode struct {
	id   string
	node fe.Node
}

// orSession wraps native and switches transparently to fallback on mid-run
// Env.Fallback. PiG calls all Session methods on its owner loop; Env.Fallback
// may be called from any goroutine, so wantFallback/fallbackReason/closed are
// guarded by mu.
type orSession struct {
	origEnv  fe.Env
	fallback fe.Frontend

	active     fe.Session
	switched   bool
	inputReady bool
	suspended  bool

	// State mirror for replaying to fallback after mid-run switch.
	regions     map[fe.Region][]trackedNode
	theme       *fe.Theme
	mark        *fe.Mark
	sessionFile *string
	lastStatus  string

	mu             sync.Mutex
	wantFallback   bool
	fallbackReason string
	closed         bool
}

// hardwareCursorSession is a session that draws a hardware cursor.
type hardwareCursorSession interface {
	HardwareCursor() (row, col int, ok bool)
}

// Compile-time assertions that orSession exposes PiG's optional Session
// interfaces and delegates them dynamically to whichever session is active.
var (
	_ fe.ScreenSession               = (*orSession)(nil)
	_ fe.ProgramStatusSession        = (*orSession)(nil)
	_ fe.StructuredTranscriptSession = (*orSession)(nil)
	_ hardwareCursorSession          = (*orSession)(nil)
)

// maybeSwitch checks whether native requested fallback and, if so, closes
// native, opens fallback, and replays accumulated state. Must be called on
// PiG's owner loop.
func (w *orSession) maybeSwitch() {
	if w.switched {
		return
	}
	w.mu.Lock()
	want := w.wantFallback
	reason := w.fallbackReason
	closed := w.closed
	w.mu.Unlock()
	if !want || closed {
		return
	}
	w.switched = true
	if w.active != nil {
		_ = w.active.Close()
		w.active = nil
	}
	fb, err := w.fallback.Open(w.origEnv)
	if err != nil || fb == nil {
		if w.origEnv.Fallback != nil {
			w.origEnv.Fallback(reason)
		}
		return
	}
	w.active = fb
	// Replay full retained state as an initial frame.
	replay := w.buildReplayFrame()
	if len(replay.Ops) > 0 || replay.Theme != nil || replay.Mark != nil || replay.SessionFile != nil {
		_ = fb.Apply(replay)
	}
	if w.inputReady {
		fb.InputReady()
	}
	if w.suspended {
		fb.Suspend()
	}
	if w.lastStatus != "" {
		if ps, ok := fb.(fe.ProgramStatusSession); ok {
			ps.ProgramStatus(w.lastStatus)
		}
	}
}

func (w *orSession) buildReplayFrame() fe.Frame {
	var ops []fe.Op
	for _, reg := range []fe.Region{fe.RegionMain, fe.RegionDock, fe.RegionOverlay} {
		for i, item := range w.regions[reg] {
			ops = append(ops, fe.Op{
				Kind:   fe.Insert,
				Region: reg,
				ID:     item.id,
				Index:  i,
				Node:   item.node,
			})
		}
	}
	return fe.Frame{
		Ops:         ops,
		Theme:       w.theme,
		Mark:        w.mark,
		SessionFile: w.sessionFile,
	}
}

func (w *orSession) trackFrame(frame fe.Frame) {
	if frame.Theme != nil {
		cp := *frame.Theme
		w.theme = &cp
	}
	if frame.Mark != nil {
		cp := *frame.Mark
		cp.Pixels = slices.Clone(cp.Pixels)
		w.mark = &cp
	}
	if frame.SessionFile != nil {
		cp := *frame.SessionFile
		w.sessionFile = &cp
	}
	for _, op := range frame.Ops {
		list := w.regions[op.Region]
		switch op.Kind {
		case fe.Insert:
			idx := op.Index
			if idx < 0 {
				idx = 0
			}
			if idx > len(list) {
				idx = len(list)
			}
			list = slices.Insert(list, idx, trackedNode{id: op.ID, node: op.Node})
		case fe.Update:
			if op.Index >= 0 && op.Index < len(list) && list[op.Index].id == op.ID {
				list[op.Index].node = op.Node
			} else {
				for i := range list {
					if list[i].id == op.ID {
						list[i].node = op.Node
						break
					}
				}
			}
		case fe.Remove:
			if op.Index >= 0 && op.Index < len(list) && list[op.Index].id == op.ID {
				list = slices.Delete(list, op.Index, op.Index+1)
			} else {
				for i := range list {
					if list[i].id == op.ID {
						list = slices.Delete(list, i, i+1)
						break
					}
				}
			}
		}
		w.regions[op.Region] = list
	}
}

func (w *orSession) InputReady() {
	w.inputReady = true
	w.maybeSwitch()
	if w.active != nil {
		w.active.InputReady()
	}
}

func (w *orSession) Columns() (main, dock int) {
	w.maybeSwitch()
	if w.active != nil {
		return w.active.Columns()
	}
	return 0, 0
}

func (w *orSession) Apply(frame fe.Frame) error {
	if !w.switched {
		w.trackFrame(frame)
		w.maybeSwitch()
		if w.switched {
			// maybeSwitch already replayed the full retained tree including frame.
			return nil
		}
	}
	if w.active == nil {
		return nil
	}
	err := w.active.Apply(frame)
	// If Apply synchronously triggered fallback, switch immediately so the
	// caller's next interaction sees fallback.
	if !w.switched {
		w.maybeSwitch()
	}
	return err
}

func (w *orSession) HandleInput(data string) bool {
	w.maybeSwitch()
	if w.active == nil {
		return false
	}
	taken := w.active.HandleInput(data)
	if !w.switched {
		w.maybeSwitch()
	}
	return taken
}

func (w *orSession) Suspend() {
	w.suspended = true
	w.maybeSwitch()
	if w.active != nil {
		w.active.Suspend()
	}
}

func (w *orSession) Resume() {
	w.suspended = false
	w.maybeSwitch()
	if w.active != nil {
		w.active.Resume()
	}
}

func (w *orSession) Close() error {
	w.mu.Lock()
	w.closed = true
	w.mu.Unlock()
	if w.active == nil {
		return nil
	}
	err := w.active.Close()
	w.active = nil
	return err
}

func (w *orSession) Screen() (fe.Screen, bool) {
	w.maybeSwitch()
	if ss, ok := w.active.(fe.ScreenSession); ok {
		return ss.Screen()
	}
	return fe.Screen{}, false
}

func (w *orSession) ProgramStatus(report string) {
	w.lastStatus = report
	w.maybeSwitch()
	if ps, ok := w.active.(fe.ProgramStatusSession); ok {
		ps.ProgramStatus(report)
	}
}

func (w *orSession) StructuredTranscript() fe.StructuredTranscriptOptions {
	w.maybeSwitch()
	if st, ok := w.active.(fe.StructuredTranscriptSession); ok {
		return st.StructuredTranscript()
	}
	return fe.StructuredTranscriptOptions{}
}

func (w *orSession) HardwareCursor() (row, col int, ok bool) {
	w.maybeSwitch()
	if hc, ok := w.active.(hardwareCursorSession); ok {
		return hc.HardwareCursor()
	}
	return 0, 0, false
}

// LastHandledResizeCols delegates to the active session when it supports
// handler-drain synchronization for terntest.Host.Sync.
func (w *orSession) LastHandledResizeCols() int {
	if s, ok := w.active.(interface{ LastHandledResizeCols() int }); ok {
		return s.LastHandledResizeCols()
	}
	return 0
}
