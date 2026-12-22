package frontend

import (
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	fe "github.com/MichaelKinsy/PiG/extensions/sdk/frontend"
	"github.com/MichaelKinsy/pigpen/piglets/pig-tern/frontend/terntest"
	"github.com/stencil-hq/tern/sdk/go/tern"
	"github.com/stencil-hq/tern/sdk/go/tern/ui"
)

// readyWithOpts opens a harness session with custom Options via FrontendWith,
// answers the hello, marks InputReady, and drains the empty first frame.
func readyWithOpts(t *testing.T, opts Options) (*harness, *int, *[]fe.FormSubmit) {
	t.Helper()
	host := terntest.NewHost(t)
	h := &harness{t: t, host: host, out: &terminal{}}
	var interrupts int
	var formSubmits []fe.FormSubmit
	env := fe.Env{
		Out: h.out,
		Getenv: func(key string) string {
			if key == "TERM_PROGRAM" {
				return "tern"
			}
			return ""
		},
		AppName: "pig",
		Version: "0.9.0",
		Fallback: func(reason string) {
			h.record(func() { h.fallbacks = append(h.fallbacks, reason) })
		},
		Edit:       func(edit fe.Edit) { h.record(func() { h.edits = append(h.edits, edit) }) },
		Undo:       func() { h.record(func() { h.undos++ }) },
		Send:       func(text string) { h.record(func() { h.sends = append(h.sends, text) }) },
		Act:        func(action fe.Action) { h.record(func() { h.actions = append(h.actions, action) }) },
		Click:      func(click fe.Click) { h.record(func() { h.clicks = append(h.clicks, click) }) },
		Interrupt:  func() { h.record(func() { interrupts++ }) },
		SubmitForm: func(sub fe.FormSubmit) { h.record(func() { formSubmits = append(formSubmits, sub) }) },
	}
	sess, err := FrontendWith(opts).Open(env)
	if err != nil || sess == nil {
		t.Fatalf("FrontendWith.Open = (%v, %v)", sess, err)
	}
	s := sess.(*session)
	s.keepalive = time.Hour
	s.unhandled = func(in tern.Input) {
		if r, ok := in.(*tern.Resize); ok {
			h.record(func() { h.resized = r.Cols })
		}
	}
	h.session = s
	host.Attach(s)
	h.eventually("the hello", func() bool { return strings.Contains(h.out.peek(), "\x1b_tsp;q;") })
	h.reply(`,"credits":64,"cols":137,"cell":{"w":8,"h":16}`)
	h.session.InputReady()
	h.apply()
	if got := h.frames(); len(got) != 1 {
		t.Fatalf("first frame = %#v", got)
	}
	return h, &interrupts, &formSubmits
}

func TestBrandHookSurfaceTitleWelcomeAndMark(t *testing.T) {
	var seenWelcome WelcomeContext
	h, _, _ := readyWithOpts(t, Options{
		Brand: &Brand{
			Name:    "hermes",
			Version: "1.4.2",
			Welcome: func(ctx WelcomeContext) (tern.WireNode, bool) {
				seenWelcome = ctx
				return tern.WireNode{
					ID: ctx.ID,
					K:  tern.KindCard,
					P:  map[string]any{"role": "hermes.welcome", "head": ctx.Name + " " + ctx.Version},
				}, true
			},
			Mark: func(mark fe.Mark) (string, bool) {
				if len(mark.Pixels) == 0 {
					return "", false
				}
				return ".pf-mark{outline:1px solid #f00}", true
			},
		},
	})

	// Check surface open title was set from Brand.Name.
	if got := h.session.surfaceTitle(); got != "hermes" {
		t.Fatalf("surfaceTitle = %q, want %q", got, "hermes")
	}

	// Send a mark + PiG startup header and assert custom stylesheet + welcome card.
	mark := fe.Mark{Width: 2, Height: 2, Pixels: []fe.MarkPixel{{X: 0, Y: 0, Color: "#112233"}}}
	headerLines := []string{"  pig v0.9.0", "  ctrl+o expand · esc interrupt"}
	if err := h.session.Apply(fe.Frame{
		Mark: &mark,
		Ops: []fe.Op{{
			Kind:   fe.Insert,
			Region: fe.RegionMain,
			ID:     "header",
			Index:  0,
			Node:   fe.Lines{Lines: headerLines, Click: &fe.Area{Row: 0, Column: 0, Rows: 2, Columns: 6}},
		}},
	}); err != nil {
		t.Fatal(err)
	}
	msgs := h.messages()
	var sawSheet bool
	var frameOps []any
	for _, m := range msgs {
		if m.verb == "s" && m.body["name"] == markSheetName {
			if m.body["css"] != ".pf-mark{outline:1px solid #f00}" {
				t.Fatalf("mark sheet css = %#v", m.body["css"])
			}
			sawSheet = true
		}
		if m.verb == "f" {
			frameOps = append(frameOps, m.body["ops"].([]any)...)
		}
	}
	if !sawSheet {
		t.Fatalf("expected custom mark stylesheet in %#v", msgs)
	}
	n := node(frameOps, "n.header")
	if n == nil || n["k"] != tern.KindCard || props(n)["role"] != "hermes.welcome" || props(n)["head"] != "hermes 1.4.2" {
		t.Fatalf("welcome node = %#v", n)
	}
	if seenWelcome.Name != "hermes" || seenWelcome.Version != "1.4.2" || len(seenWelcome.Mark.Pixels) != 1 {
		t.Fatalf("welcome ctx = %#v", seenWelcome)
	}
}

func TestToolMapperHookAndFallback(t *testing.T) {
	h, _, _ := readyWithOpts(t, Options{
		ToolMapper: func(id string, tool fe.ToolCard) (ToolPresentation, bool) {
			switch tool.Name {
			case "todo":
				return ToolPresentation{
					Kind: tern.KindChecklist,
					Role: "hermes.todo",
					Props: map[string]any{
						"mode": "full",
						"phases": []any{
							map[string]any{"id": "p1", "items": []any{map[string]any{"id": "t1", "text": "Ship", "status": "active"}}},
						},
					},
				}, true
			case "run":
				return ToolPresentation{
					Kind:       tern.KindTool,
					Role:       "hermes.run",
					Title:      "Run",
					Target:     "go test",
					TargetKind: "command",
					Badges:     []any{map[string]any{"text": "custom", "tone": "accent"}},
					Body: []tern.WireNode{
						{ID: id + ".out", K: tern.KindCode, P: map[string]any{"text": "PASS", "lang": "text"}},
					},
				}, true
			default:
				return ToolPresentation{}, false
			}
		},
	})

	ops := h.applyOps(
		fe.Op{Kind: fe.Insert, Region: fe.RegionMain, ID: "t1", Index: 0, Node: fe.ToolCard{Name: "todo", Status: fe.ToolDone}},
		fe.Op{Kind: fe.Insert, Region: fe.RegionMain, ID: "t2", Index: 1, Node: fe.ToolCard{Name: "run", Status: fe.ToolDone}},
		fe.Op{Kind: fe.Insert, Region: fe.RegionMain, ID: "t3", Index: 2, Node: fe.ToolCard{Name: "read", Arguments: map[string]any{"path": "a.go"}, Status: fe.ToolDone, Output: "package a"}},
	)

	n1 := node(ops, "n.t1")
	if n1 == nil || n1["k"] != tern.KindChecklist || props(n1)["role"] != "hermes.todo" || props(n1)["mode"] != "full" {
		t.Fatalf("mapped checklist = %#v", n1)
	}
	n2 := node(ops, "n.t2")
	if n2 == nil || n2["k"] != tern.KindTool || props(n2)["role"] != "hermes.run" || props(n2)["title"] != "Run" || props(n2)["target"] != "go test" || props(n2)["targetKind"] != "command" {
		t.Fatalf("mapped tool = %#v", n2)
	}
	if out := node(ops, "n.t2.out"); out == nil || out["k"] != tern.KindCode || props(out)["text"] != "PASS" {
		t.Fatalf("mapped tool body = %#v", out)
	}
	// Unmatched tool falls back to built-in tool mapping.
	n3 := node(ops, "n.t3")
	if n3 == nil || n3["k"] != tern.KindTool || props(n3)["title"] != "Read" || props(n3)["target"] != "a.go" || props(n3)["targetKind"] != "path" {
		t.Fatalf("fallback tool = %#v", n3)
	}
}

func TestViewMappersHookLongestPrefixAndFallback(t *testing.T) {
	h, _, _ := readyWithOpts(t, Options{
		ViewMappers: map[string]ViewMapper{
			"hermes.": func(ctx ViewNodeContext) (tern.Node, bool) {
				if ctx.Node.ID == "hermes.skip" {
					return tern.Node{}, false
				}
				return tern.Node{Kind: tern.KindBadge, Props: map[string]any{"text": "generic:" + ctx.Node.ID}}, true
			},
			"hermes.status.": func(ctx ViewNodeContext) (tern.Node, bool) {
				return tern.Node{Kind: tern.KindBadge, Props: map[string]any{"role": "hermes.status.badge", "text": "specific:" + ctx.Node.Text}}, true
			},
		},
	})

	view := &fe.View{
		Seq: 1,
		Root: fe.ViewNode{
			Kind:  fe.ViewKindContainer,
			Width: 40,
			Rows:  3,
			Children: []fe.ViewNode{
				{ID: "hermes.status.ok", Kind: fe.ViewKindText, Text: "ready", Rows: 1, Width: 40},
				{ID: "hermes.other", Kind: fe.ViewKindText, Text: "info", Rows: 1, Width: 40},
				{ID: "hermes.skip", Kind: fe.ViewKindText, Text: "plain", Rows: 1, Width: 40},
			},
		},
	}
	ops := h.applyOps(fe.Op{
		Kind:   fe.Insert,
		Region: fe.RegionMain,
		ID:     "v1",
		Index:  0,
		Node:   fe.Lines{Lines: []string{"ready", "info", "plain"}, View: view},
	})

	// Specific prefix wins over shorter prefix.
	b0 := node(ops, "n.v1.0.0")
	if b0 == nil || b0["k"] != tern.KindBadge || props(b0)["role"] != "hermes.status.badge" || props(b0)["text"] != "specific:ready" {
		t.Fatalf("specific mapped child = %#v", b0)
	}
	b1 := node(ops, "n.v1.0.1")
	if b1 == nil || b1["k"] != tern.KindBadge || props(b1)["text"] != "generic:hermes.other" {
		t.Fatalf("generic mapped child = %#v", b1)
	}
	// Returning ok=false falls back to built-in D103 viewer (text node).
	b2 := node(ops, "n.v1.0.2")
	if b2 == nil || b2["k"] != tern.KindText || props(b2)["text"] != "plain" {
		t.Fatalf("fallback child = %#v", b2)
	}
}

func TestSideRegionHook(t *testing.T) {
	h, _, _ := readyWithOpts(t, Options{
		SideRegion: &SideRegion{
			Side: ui.SideRight,
			Size: ui.SizeSM,
			Role: "slate.sidebar",
			Head: ui.T("Workspace"),
			Nodes: func(ctx SideRegionContext) []tern.Element {
				if !ctx.HasFooter {
					return nil
				}
				return []tern.Element{
					ui.Text{Common: ui.Common{Key: "model"}, Text: ctx.Footer.Model},
				}
			},
		},
	})

	// Initially no footer -> side region is omitted.
	ops := h.applyOps(fe.Op{Kind: fe.Insert, Region: fe.RegionDock, ID: "editor", Index: 0, Node: fe.Editor{Sendable: true}})
	if side := node(ops, "layer.side"); side != nil {
		t.Fatalf("side region should be omitted before footer: %#v", side)
	}

	// Inserting footer triggers side region overlay docked on right.
	ops = h.applyOps(fe.Op{Kind: fe.Insert, Region: fe.RegionDock, ID: "footer", Index: 1, Node: fe.Footer{Model: "claude-4"}})
	side := node(ops, "layer.side")
	if side == nil || side["k"] != tern.KindOverlay || props(side)["side"] != "right" || props(side)["role"] != "slate.sidebar" || props(side)["head"] != "Workspace" {
		t.Fatalf("side overlay = %#v", side)
	}
	modelNode := node(ops, "layer.side.model")
	if modelNode == nil || modelNode["k"] != tern.KindText || props(modelNode)["text"] != "claude-4" {
		t.Fatalf("side child = %#v", modelNode)
	}
}

func TestStructuredTranscriptNodesToastAssistantTurnAndFormCard(t *testing.T) {
	h, _, submits := readyWithOpts(t, Options{
		StructuredTranscript: fe.StructuredTranscriptOptions{
			Toasts:         true,
			AssistantTurns: true,
			FormCards:      true,
		},
	})

	// Verify StructuredTranscriptSession opt-in reports configured options.
	var st fe.StructuredTranscriptSession = h.session
	if got := st.StructuredTranscript(); !got.Toasts || !got.AssistantTurns || !got.FormCards {
		t.Fatalf("StructuredTranscript() = %+v", got)
	}

	ops := h.applyOps(
		fe.Op{Kind: fe.Insert, Region: fe.RegionMain, ID: "toast1", Index: 0, Node: fe.Toast{
			Level:  fe.ToastWarning,
			Text:   "Rate limit approaching",
			Source: "provider",
		}},
		fe.Op{Kind: fe.Insert, Region: fe.RegionMain, ID: "turn1", Index: 1, Node: fe.AssistantTurn{
			MessageID: "m1",
			Streaming: false,
			Parts: []fe.AssistantPart{
				{ID: "th", Thinking: &fe.Thinking{Text: "Plan", Hidden: true}},
				{ID: "md", Markdown: &fe.MarkdownText{Role: fe.RoleAssistant, Text: "Done."}},
			},
			TurnUsage: &fe.TurnUsage{Input: 100, Output: 50, Cost: 0.01, Duration: 2 * time.Second},
		}},
		fe.Op{Kind: fe.Insert, Region: fe.RegionMain, ID: "form1", Index: 2, Node: fe.FormCard{
			FormID:     "f-deploy",
			Title:      "Deploy target",
			SubmitText: "Ship it",
			Sections: []fe.FormSection{{
				ID:    "s0",
				Title: "Environment",
				Fields: []fe.FormField{{
					ID:      "env",
					Kind:    "select",
					Label:   "Target",
					Default: "staging",
					Options: []fe.FormOption{{Value: "staging", Label: "Staging"}, {Value: "prod", Label: "Prod"}},
				}},
			}},
		}},
	)

	// A toast is a notice that stays in the transcript, not Tern's toast kind.
	tn := node(ops, "n.toast1")
	if tn == nil || tn["k"] != tern.KindAnsi || props(tn)["chatPart"] != "notice" || props(tn)["text"] != "Rate limit approaching" {
		t.Fatalf("toast node = %#v", tn)
	}

	// AssistantTurn assertions.
	at := node(ops, "n.turn1")
	if at == nil || at["k"] != tern.KindCol || props(at)["role"] != "pig.assistant" || props(at)["chatPart"] != "reply" {
		t.Fatalf("assistant turn = %#v", at)
	}
	// The parts keep PiG's ids (reply.go).
	if th := node(ops, "n.th"); th == nil || th["k"] != tern.KindSection || props(th)["chatPart"] != "thought" {
		t.Fatalf("assistant turn thinking = %#v", th)
	}
	if md := node(ops, "n.md"); md == nil || md["k"] != tern.KindMd || props(md)["text"] != "Done." {
		t.Fatalf("assistant turn md = %#v", md)
	}
	if usage := node(ops, "n.turn1.usage"); usage == nil || usage["k"] != tern.KindText || props(usage)["role"] != "pig.turn.usage" {
		t.Fatalf("assistant turn usage = %#v", usage)
	}

	// FormCard assertions and SubmitForm interaction.
	fc := node(ops, "n.form1")
	if fc == nil || fc["k"] != tern.KindCard || props(fc)["role"] != "pig.form" || props(fc)["head"] != "Deploy target" {
		t.Fatalf("form card = %#v", fc)
	}
	if sub := node(ops, "n.form1.submit"); sub == nil || sub["k"] != tern.KindButton || props(sub)["text"] != "Ship it" {
		t.Fatalf("form submit button = %#v", sub)
	}

	// Change field value and click Submit.
	h.event(`{"ev":"change","sf":"pig","id":"n.form1.f.env.ctrl","value":"prod"}`)
	h.event(`{"ev":"action","sf":"pig","id":"n.form1.submit","act":"form.submit"}`)
	h.synced()

	h.mu.Lock()
	gotSubmits := append([]fe.FormSubmit(nil), (*submits)...)
	h.mu.Unlock()
	if len(gotSubmits) != 1 || gotSubmits[0].FormID != "f-deploy" || !gotSubmits[0].Submitted || gotSubmits[0].Values["env"] != "prod" {
		t.Fatalf("form submits = %#v", gotSubmits)
	}
}

func TestNativeAutocompleteOverlay(t *testing.T) {
	h, _, _ := readyWithOpts(t, Options{})
	ops := h.applyOps(
		fe.Op{Kind: fe.Insert, Region: fe.RegionDock, ID: "editor", Index: 0, Node: fe.Editor{
			Text:     "/mo",
			Cursor:   3,
			Sendable: true,
			Autocomplete: &fe.Autocomplete{
				Prefix:   "/mo",
				Kind:     fe.AutocompleteSlash,
				IsSlash:  true,
				Selected: 0,
				Total:    2,
				Items: []fe.AutocompleteItem{
					{Value: "/model", Label: "/model", Description: "Pick model"},
					{Value: "/mode", Label: "/mode", Description: "Switch mode"},
				},
			},
		}},
		fe.Op{Kind: fe.Insert, Region: fe.RegionDock, ID: "dock.below", Index: 1, Node: fe.Lines{Lines: []string{"/model  Pick model"}}},
	)

	// Native overlay is mounted in layer, raw dock.below lines are suppressed.
	ov := node(ops, "layer.complete")
	if ov == nil || ov["k"] != tern.KindOverlay || props(ov)["role"] != "pig.autocomplete" {
		t.Fatalf("autocomplete overlay = %#v", ov)
	}
	if below := node(ops, "dock.dock.below"); below != nil {
		t.Fatalf("dock.below should be hidden while native autocomplete is open: %#v", below)
	}
	// Selecting an item sends Env.Edit replacing the prefix.
	h.event(`{"ev":"activate","sf":"pig","id":"layer.complete.list","item":"layer.complete.list./model"}`)
	h.synced()
	h.mu.Lock()
	edits := append([]fe.Edit(nil), h.edits...)
	h.mu.Unlock()
	if len(edits) != 1 || edits[0].Text != "/model" || edits[0].From != 0 || edits[0].To != 3 {
		t.Fatalf("autocomplete edits = %#v", edits)
	}
}

// Tern's Stop is the composer's: the working row holds no control of its
// own, and the "interrupt" action Tern sends the editor reaches
// Env.Interrupt.
func TestTernStopCallsInterrupt(t *testing.T) {
	h, interrupts, _ := readyWithOpts(t, Options{})
	ops := h.applyOps(
		fe.Op{Kind: fe.Insert, Region: fe.RegionDock, ID: "working", Index: 0, Node: fe.Working{Kind: fe.WorkingAgent, Message: "Thinking", Interruptible: true}},
		fe.Op{Kind: fe.Insert, Region: fe.RegionDock, ID: "editor", Index: 1, Node: fe.Editor{Sendable: true}},
	)
	row := node(ops, "dock.working")
	if row == nil || row["k"] != tern.KindRow || props(row)["role"] != "pig.working" || node(ops, "dock.working.stop") != nil {
		t.Fatalf("interruptible working row = %#v", row)
	}
	if doc := shownBy(ops); doc["dock.editor"]["tone"] != "pending" {
		t.Fatalf("composer while PiG can abort = %#v", doc["dock.editor"])
	}
	h.event(`{"ev":"action","sf":"pig","id":"dock.editor","act":"interrupt"}`)
	h.synced()
	h.mu.Lock()
	got := *interrupts
	h.mu.Unlock()
	if got != 1 {
		t.Fatalf("interrupt count = %d, want 1", got)
	}
}

// fakeFallbackFrontend is an in-process fe.Frontend used to test Or(native, fallback).
type fakeFallbackFrontend struct {
	mu      sync.Mutex
	opened  int
	closed  int
	frames  []fe.Frame
	ready   bool
	decline bool
}

func (f *fakeFallbackFrontend) Open(env fe.Env) (fe.Session, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.decline {
		return nil, nil
	}
	f.opened++
	return &fakeFallbackSession{parent: f}, nil
}

type fakeFallbackSession struct {
	parent *fakeFallbackFrontend
}

func (s *fakeFallbackSession) InputReady() {
	s.parent.mu.Lock()
	s.parent.ready = true
	s.parent.mu.Unlock()
}

func (s *fakeFallbackSession) Columns() (int, int) { return 80, 80 }

func (s *fakeFallbackSession) Apply(frame fe.Frame) error {
	s.parent.mu.Lock()
	s.parent.frames = append(s.parent.frames, frame)
	s.parent.mu.Unlock()
	return nil
}

func (s *fakeFallbackSession) HandleInput(string) bool { return false }
func (s *fakeFallbackSession) Suspend()                {}
func (s *fakeFallbackSession) Resume()                 {}
func (s *fakeFallbackSession) Close() error {
	s.parent.mu.Lock()
	s.parent.closed++
	s.parent.mu.Unlock()
	return nil
}

func TestOrCombinatorDeclineAtOpen(t *testing.T) {
	fb := &fakeFallbackFrontend{}
	combined := Or(FrontendWith(Options{}), fb)

	// TERM_PROGRAM != "tern" -> native declines, fallback opens directly.
	sess, err := combined.Open(fe.Env{
		Out:     &terminal{},
		Getenv:  func(string) string { return "" },
		Version: "test",
	})
	if err != nil || sess == nil {
		t.Fatalf("Or.Open = (%v, %v)", sess, err)
	}
	if fb.opened != 1 {
		t.Fatalf("fallback opened = %d, want 1", fb.opened)
	}
	if err := sess.Apply(fe.Frame{Ops: []fe.Op{{Kind: fe.Insert, Region: fe.RegionMain, ID: "m1", Index: 0, Node: fe.Lines{Lines: []string{"hi"}}}}}); err != nil {
		t.Fatal(err)
	}
	if len(fb.frames) != 1 || len(fb.frames[0].Ops) != 1 || fb.frames[0].Ops[0].ID != "m1" {
		t.Fatalf("fallback frames = %#v", fb.frames)
	}
	if err := sess.Close(); err != nil {
		t.Fatal(err)
	}
	if fb.closed != 1 {
		t.Fatalf("fallback closed = %d, want 1", fb.closed)
	}
}

func TestOrCombinatorMidRunFallbackOnHelloTimeout(t *testing.T) {
	fb := &fakeFallbackFrontend{}
	out := &terminal{}
	var hostFallbacks []string
	combined := Or(FrontendWith(Options{}), fb)

	sess, err := combined.Open(fe.Env{
		Out: out,
		Getenv: func(key string) string {
			if key == "TERM_PROGRAM" {
				return "tern"
			}
			return ""
		},
		Version: "test",
		Fallback: func(reason string) {
			hostFallbacks = append(hostFallbacks, reason)
		},
	})
	if err != nil || sess == nil {
		t.Fatalf("Or.Open = (%v, %v)", sess, err)
	}
	orSess := sess.(*orSession)
	nativeSess := orSess.active.(*session)

	// Intercept the hello timeout timer so the test triggers it deterministically.
	var fireTimeout func()
	var mu sync.Mutex
	nativeSess.mu.Lock()
	nativeSess.afterFunc = func(_ time.Duration, fn func()) *time.Timer {
		mu.Lock()
		fireTimeout = fn
		mu.Unlock()
		timer := time.NewTimer(time.Hour)
		timer.Stop()
		return timer
	}
	nativeSess.mu.Unlock()

	// Apply initial frame while native is still waiting for hello.
	msgOp := fe.Op{Kind: fe.Insert, Region: fe.RegionMain, ID: "u1", Index: 0, Node: fe.MarkdownText{Role: fe.RoleUser, Text: "hello"}}
	edOp := fe.Op{Kind: fe.Insert, Region: fe.RegionDock, ID: "editor", Index: 0, Node: fe.Editor{Text: "draft", Sendable: true}}
	if err := sess.Apply(fe.Frame{Ops: []fe.Op{msgOp, edOp}}); err != nil {
		t.Fatal(err)
	}
	sess.InputReady()

	if fb.opened != 0 {
		t.Fatalf("fallback opened too early: %d", fb.opened)
	}

	// Trigger hello timeout -> native calls Env.Fallback -> orSession records switch.
	mu.Lock()
	fn := fireTimeout
	mu.Unlock()
	if fn == nil {
		t.Fatal("expected hello timeout to be armed after InputReady")
	}
	fn()

	// Wait for connect goroutine to call nativeEnv.Fallback.
	deadline := time.Now().Add(3 * time.Second)
	for {
		orSess.mu.Lock()
		want := orSess.wantFallback
		orSess.mu.Unlock()
		if want {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("timed out waiting for native fallback")
		}
		time.Sleep(time.Millisecond)
	}

	// Next owner-loop Apply switches to fallback and replays the full tree.
	replyOp := fe.Op{Kind: fe.Insert, Region: fe.RegionMain, ID: "a1", Index: 1, Node: fe.MarkdownText{Role: fe.RoleAssistant, Text: "world"}}
	if err := sess.Apply(fe.Frame{Ops: []fe.Op{replyOp}}); err != nil {
		t.Fatal(err)
	}

	if fb.opened != 1 || !fb.ready {
		t.Fatalf("fallback opened=%d ready=%v, want 1, true", fb.opened, fb.ready)
	}
	if len(hostFallbacks) != 0 {
		t.Fatalf("host Fallback should not fire when fallback frontend succeeded: %v", hostFallbacks)
	}
	// Replay frame should have u1, a1 in main and editor in dock, with no duplicate Apply.
	if len(fb.frames) != 1 {
		t.Fatalf("expected 1 replayed frame, got %d: %#v", len(fb.frames), fb.frames)
	}
	var gotIDs []string
	for _, op := range fb.frames[0].Ops {
		gotIDs = append(gotIDs, string(op.Region)+":"+op.ID)
	}
	wantIDs := []string{"main:u1", "main:a1", "dock:editor"}
	if !reflect.DeepEqual(gotIDs, wantIDs) {
		t.Fatalf("replayed op ids = %v, want %v", gotIDs, wantIDs)
	}

	if err := sess.Close(); err != nil {
		t.Fatal(err)
	}
	if fb.closed != 1 {
		t.Fatalf("fallback closed = %d, want 1", fb.closed)
	}
}

func TestOpenWithNilGetenvDeclinesSafely(t *testing.T) {
	var notified []bool
	sess, err := FrontendWith(Options{
		OnSurface: func(native bool) { notified = append(notified, native) },
	}).Open(fe.Env{Out: &terminal{}, Getenv: nil})
	if err != nil || sess != nil {
		t.Fatalf("Open(nil Getenv) = (%v, %v), want (nil, nil)", sess, err)
	}
	if !reflect.DeepEqual(notified, []bool{false}) {
		t.Fatalf("OnSurface = %v, want [false]", notified)
	}
}

func TestToolGrouperFoldsUpdatesAndRestoresRuns(t *testing.T) {
	h, _, _ := readyWithOpts(t, Options{
		ToolGrouper: &ToolGrouper{
			Match: func(tool fe.ToolCard) (string, bool) {
				if tool.Name == "read" || tool.Name == "grep" {
					return "context", true
				}
				return "", false
			},
			MinRun: 2,
			Build: func(leaderID, key string, entries []ToolGroupEntry) (tern.WireNode, bool) {
				return tern.WireNode{
					ID: leaderID,
					K:  tern.KindTool,
					P: map[string]any{
						"role":   "slate.tool.group",
						"title":  key,
						"target": entries[0].Tool.Name + "+" + entries[len(entries)-1].Tool.Name,
						"meta":   []any{len(entries)},
					},
				}, true
			},
		},
	})

	// Single tool stays ungrouped.
	ops := h.applyOps(
		fe.Op{Kind: fe.Insert, Region: fe.RegionMain, ID: "t1", Index: 0, Node: fe.ToolCard{Name: "read", Arguments: map[string]any{"path": "a.go"}, Status: fe.ToolDone}},
	)
	if n := node(ops, "n.t1"); n == nil || props(n)["role"] == "slate.tool.group" {
		t.Fatalf("single tool should not group: %#v", n)
	}

	// Second consecutive matching tool folds the run at leader n.t1 and hides follower n.t2.
	ops = h.applyOps(
		fe.Op{Kind: fe.Insert, Region: fe.RegionMain, ID: "t2", Index: 1, Node: fe.ToolCard{Name: "grep", Arguments: map[string]any{"pattern": "foo"}, Status: fe.ToolDone}},
	)
	doc := shownBy(ops)
	if grp := node(ops, "n.t1"); grp == nil || grp["k"] != tern.KindTool || props(grp)["role"] != "slate.tool.group" || props(grp)["target"] != "read+grep" {
		t.Fatalf("grouped leader = %#v", grp)
	}
	if doc["n.t2"]["hidden"] != true {
		t.Fatalf("grouped follower should be hidden: %#v", doc["n.t2"])
	}

	// Removing t2 shrinks the run below MinRun and restores t1 to standalone.
	ops = h.applyOps(
		fe.Op{Kind: fe.Remove, Region: fe.RegionMain, ID: "t2", Index: 1},
	)
	restored := node(ops, "n.t1")
	if restored == nil || restored["k"] != tern.KindTool || props(restored)["role"] == "slate.tool.group" || props(restored)["title"] != "Read" {
		t.Fatalf("restored leader = %#v", restored)
	}
}

func TestSideRegionContextAndRefreshTrigger(t *testing.T) {
	var mu sync.Mutex
	var refreshFn func()
	var label = "v1"
	var lastCtx SideRegionContext

	h, _, _ := readyWithOpts(t, Options{
		SideRegion: &SideRegion{
			Role: "hermes.side",
			SetRefresh: func(fn func()) {
				mu.Lock()
				refreshFn = fn
				mu.Unlock()
			},
			Nodes: func(ctx SideRegionContext) []tern.Element {
				mu.Lock()
				lastCtx = ctx
				cur := label
				mu.Unlock()
				return []tern.Element{
					ui.Text{Common: ui.Common{Key: "lbl"}, Text: cur},
				}
			},
		},
	})

	sf := "/tmp/session.jsonl"
	start := time.Date(2026, 12, 7, 10, 0, 0, 0, time.UTC)
	end := start.Add(3 * time.Second)
	if err := h.session.Apply(fe.Frame{
		SessionFile: &sf,
		Ops: []fe.Op{
			{Kind: fe.Insert, Region: fe.RegionDock, ID: "footer", Index: 0, Node: fe.Footer{SessionID: "sess-42", Model: "m1"}},
			{Kind: fe.Insert, Region: fe.RegionDock, ID: "working", Index: 1, Node: fe.Working{Kind: fe.WorkingAgent, Message: "Go", StartedAt: start}},
		},
	}); err != nil {
		t.Fatal(err)
	}
	_ = h.frames()

	mu.Lock()
	ctx1 := lastCtx
	mu.Unlock()
	if ctx1.SessionID != "sess-42" || ctx1.SessionFile != sf || !ctx1.Working || !ctx1.WorkingSince.Equal(start) {
		t.Fatalf("working SideRegionContext = %+v", ctx1)
	}

	// End working + update footer with LastTurnEndedAt -> TurnCount=1, LastTurnDuration=3s.
	h.applyOps(
		fe.Op{Kind: fe.Update, Region: fe.RegionDock, ID: "footer", Index: 0, Node: fe.Footer{SessionID: "sess-42", Model: "m1", LastTurnEndedAt: end}},
		fe.Op{Kind: fe.Remove, Region: fe.RegionDock, ID: "working", Index: 1},
	)
	mu.Lock()
	ctx2 := lastCtx
	fn := refreshFn
	label = "v2"
	mu.Unlock()
	if ctx2.TurnCount != 1 || ctx2.LastTurnDuration != 3*time.Second || ctx2.Working {
		t.Fatalf("post-turn SideRegionContext = %+v", ctx2)
	}
	if fn == nil {
		t.Fatal("expected SetRefresh to be wired")
	}

	// Trigger async refresh and assert the updated side-region text is sent.
	fn()
	ops := h.applyOps() // drain any queued ops; refresh flushed directly
	_ = ops
	// refreshSideRegion flushed directly; check messages from refresh via a second trigger:
	mu.Lock()
	label = "v3"
	mu.Unlock()
	fn()
	var refreshOps []any
	for _, f := range h.frames() {
		refreshOps = append(refreshOps, f.body["ops"].([]any)...)
	}
	if len(refreshOps) == 0 {
		t.Fatal("expected refreshSideRegion to emit frame ops")
	}
	doc := shownBy(refreshOps)
	if doc["layer.side.lbl"]["text"] != "v3" {
		t.Fatalf("refreshed side label = %#v, want v3", doc["layer.side.lbl"])
	}
}

func TestWorkingRendererAndTurnReceiptHooks(t *testing.T) {
	start := time.Date(2026, 12, 7, 12, 0, 0, 0, time.UTC)
	end := start.Add(1500 * time.Millisecond)

	h, interrupts, _ := readyWithOpts(t, Options{
		WorkingRenderer: func(ctx WorkingContext) (tern.Element, bool) {
			return ui.Row{
				Common: ui.Common{Key: ctx.ID, Role: "custom.working"},
				Children: []tern.Element{
					ui.Text{Common: ui.Common{Key: "msg"}, Text: "busy:" + ctx.Working.Message},
					ui.Button{
						Common: ui.Common{
							Key:     "abort",
							OnClick: func(*tern.Action) { ctx.Interrupt() },
						},
						Text: "Abort",
					},
				},
			}, true
		},
		TurnReceipt: func(ctx TurnReceiptContext) (tern.Element, bool) {
			return ui.Text{
				Common: ui.Common{Key: "receipt", Role: "custom.receipt"},
				Text:   ctx.Duration.String(),
			}, true
		},
	})

	ops := h.applyOps(
		fe.Op{Kind: fe.Insert, Region: fe.RegionDock, ID: "working", Index: 0, Node: fe.Working{
			Kind:          fe.WorkingAgent,
			Message:       "Running",
			StartedAt:     start,
			Interruptible: true,
		}},
	)
	w := node(ops, "dock.working")
	if w == nil || w["k"] != tern.KindRow || props(w)["role"] != "custom.working" {
		t.Fatalf("custom working = %#v", w)
	}
	if msg := node(ops, "dock.working.msg"); msg == nil || props(msg)["text"] != "busy:Running" {
		t.Fatalf("custom working msg = %#v", msg)
	}
	if rcpt := node(ops, "dock.receipt"); rcpt != nil {
		t.Fatalf("turn receipt should not show while working: %#v", rcpt)
	}

	// Click custom abort button -> Env.Interrupt called.
	h.event(`{"ev":"action","sf":"pig","id":"dock.working.abort","act":"click"}`)
	h.synced()
	h.mu.Lock()
	gotInt := *interrupts
	h.mu.Unlock()
	if gotInt != 1 {
		t.Fatalf("interrupts = %d, want 1", gotInt)
	}

	// End working -> TurnReceipt appears in dock with computed duration.
	ops = h.applyOps(
		fe.Op{Kind: fe.Insert, Region: fe.RegionDock, ID: "footer", Index: 0, Node: fe.Footer{LastTurnEndedAt: end}},
		fe.Op{Kind: fe.Remove, Region: fe.RegionDock, ID: "working", Index: 1},
	)
	rcpt := node(ops, "dock.receipt")
	if rcpt == nil || rcpt["k"] != tern.KindText || props(rcpt)["role"] != "custom.receipt" || props(rcpt)["text"] != "1.5s" {
		t.Fatalf("turn receipt = %#v", rcpt)
	}
}

// OnHello says whether Tern answered the hello: an answer is a Tern, and a
// hello that times out is what a TERM_PROGRAM=tern another emulator inherited
// looks like. Close alone reports nothing.
func TestOnHelloReportsTheAnswerAndTheSilence(t *testing.T) {
	var mu sync.Mutex
	var got []bool
	opts := Options{OnHello: func(answered bool) { mu.Lock(); got = append(got, answered); mu.Unlock() }}
	seen := func() []bool { mu.Lock(); defer mu.Unlock(); return append([]bool(nil), got...) }

	h, _, _ := readyWithOpts(t, opts)
	h.eventually("the answer", func() bool { return len(seen()) == 1 })
	if !reflect.DeepEqual(seen(), []bool{true}) {
		t.Fatalf("answered hello = %v", seen())
	}

	mu.Lock()
	got = nil
	mu.Unlock()
	silent := &harness{t: t, host: terntest.NewHost(t), out: &terminal{}}
	env := silent.host.Env(nil)
	env.Out = silent.out
	sess, err := FrontendWith(opts).Open(env)
	if err != nil || sess == nil {
		t.Fatalf("Open = (%v, %v)", sess, err)
	}
	s := sess.(*session)
	var timeout func()
	s.afterFunc = func(_ time.Duration, f func()) *time.Timer {
		timeout = f
		return time.NewTimer(time.Hour)
	}
	silent.session = s
	silent.host.Attach(s)
	silent.eventually("the hello", func() bool { return strings.Contains(silent.out.peek(), "\x1b_tsp;q;") })
	s.InputReady()
	timeout()
	silent.eventually("the silence", func() bool { return len(seen()) == 1 })
	if !reflect.DeepEqual(seen(), []bool{false}) {
		t.Fatalf("unanswered hello = %v", seen())
	}
	_ = s.Close()

	mu.Lock()
	got = nil
	mu.Unlock()
	closed := terntest.NewHost(t)
	cenv := closed.Env(nil)
	cenv.Out = &terminal{}
	csess, err := FrontendWith(opts).Open(cenv)
	if err != nil || csess == nil {
		t.Fatalf("Open = (%v, %v)", csess, err)
	}
	closed.Attach(csess)
	_ = csess.Close()
	<-csess.(*session).connectDone
	if len(seen()) != 0 {
		t.Fatalf("a closed session reported its hello: %v", seen())
	}
}
