package frontend_test

import (
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	fe "github.com/MichaelKinsy/PiG/extensions/sdk/frontend"
	ternfe "github.com/MichaelKinsy/pigpen/piglets/pig-tern/frontend"
	"github.com/MichaelKinsy/pigpen/piglets/pig-tern/frontend/terntest"
	"github.com/stencil-hq/tern-sdk/go/tern"
	"github.com/stencil-hq/tern-sdk/go/tern/ui"
)

func TestDockHeaderSlotContextClicksAndRefresh(t *testing.T) {
	var mu sync.Mutex
	var activeTab = "scripts"
	var lastCtx ternfe.DockHeaderContext
	var refreshFn func()
	var clickedIDs []string
	var actionEvents []*tern.Action

	front := ternfe.FrontendWith(ternfe.Options{
		DockHeader: &ternfe.DockHeader{
			Role: "opencode.composer.tabs",
			SetRefresh: func(fn func()) {
				mu.Lock()
				refreshFn = fn
				mu.Unlock()
			},
			Nodes: func(ctx ternfe.DockHeaderContext) []tern.Element {
				mu.Lock()
				lastCtx = ctx
				cur := activeTab
				mu.Unlock()
				status := "idle"
				if ctx.Working {
					status = "busy"
				}
				return []tern.Element{
					ui.Row{
						Common: ui.Common{Key: "tabs", Role: "opencode.tabs"},
						Children: []tern.Element{
							ui.Button{
								Common: ui.Common{
									Key: "scripts",
									OnClick: func(ev *tern.Action) {
										mu.Lock()
										clickedIDs = append(clickedIDs, ev.ID)
										activeTab = "scripts"
										mu.Unlock()
										ctx.Refresh()
									},
								},
								Text: "Scripts",
							},
							ui.Button{
								Common: ui.Common{Key: "shell"},
								Text:   "Shell (" + status + ":" + cur + ")",
							},
						},
					},
				}
			},
			OnAction: func(ev *tern.Action) {
				mu.Lock()
				actionEvents = append(actionEvents, ev)
				activeTab = "shell"
				mu.Unlock()
				if fn := refreshFn; fn != nil {
					fn()
				}
			},
		},
	})

	host := terntest.NewHost(t)
	sess := host.Open(front, nil)
	host.ReplyHello(terntest.DefaultHelloFields)
	sess.InputReady()
	initialOps := host.ApplyOps()

	// DockHeader renders in the initial dock view when Nodes returns elements.
	hdr := terntest.NodeByID(initialOps, "dock.header")
	if hdr == nil || hdr["k"] != tern.KindCol || terntest.StringProp(hdr, "role") != "opencode.composer.tabs" {
		t.Fatalf("dock header = %#v (ops: %#v)", hdr, initialOps)
	}

	// Inserting editor + footer keeps dock.header directly above dock.editor.
	ops := host.ApplyOps(
		fe.Op{Kind: fe.Insert, Region: fe.RegionDock, ID: "editor", Index: 0, Node: fe.Editor{Sendable: true}},
		fe.Op{Kind: fe.Insert, Region: fe.RegionDock, ID: "footer", Index: 1, Node: fe.Footer{Model: "claude-4"}},
	)
	if ed := terntest.NodeByID(ops, "dock.editor"); ed == nil || ed["k"] != tern.KindEditor {
		t.Fatalf("dock.editor = %#v", ed)
	}
	for _, raw := range ops {
		arr, ok := raw.([]any)
		if ok && len(arr) >= 2 && arr[0] == "del" && arr[1] == "dock.header" {
			t.Fatalf("dock.header should not be deleted when editor mounts: %#v", ops)
		}
	}
	// Also verify fresh ordering when DockHeader becomes non-empty alongside an existing editor.
	var showHeader bool
	var refresh2 func()
	front2 := ternfe.FrontendWith(ternfe.Options{
		DockHeader: &ternfe.DockHeader{
			Role: "opencode.composer.tabs",
			SetRefresh: func(fn func()) {
				refresh2 = fn
			},
			Nodes: func(ctx ternfe.DockHeaderContext) []tern.Element {
				if !showHeader {
					return nil
				}
				return []tern.Element{ui.Text{Common: ui.Common{Key: "q"}, Text: "queued"}}
			},
		},
	})
	host2 := terntest.NewHost(t)
	host2.OpenReady(front2, nil)
	_ = host2.ApplyOps(
		fe.Op{Kind: fe.Insert, Region: fe.RegionDock, ID: "editor", Index: 0, Node: fe.Editor{Sendable: true}},
		fe.Op{Kind: fe.Insert, Region: fe.RegionDock, ID: "footer", Index: 1, Node: fe.Footer{Model: "claude-4"}},
	)
	showHeader = true
	refresh2()
	var ops2 []any
	for _, f := range host2.Frames() {
		if fops, ok := f.Body["ops"].([]any); ok {
			ops2 = append(ops2, fops...)
		}
	}
	// The add op for dock.header must specify before="dock.editor".
	insertedBeforeEditor := false
	for _, raw := range ops2 {
		arr, ok := raw.([]any)
		if !ok || len(arr) < 5 || arr[0] != "add" {
			continue
		}
		if arr[1] == "dock.header" && arr[2] == "dock" && arr[3] == "dock.editor" {
			insertedBeforeEditor = true
		}
	}
	if !insertedBeforeEditor {
		t.Fatalf("expected dock.header inserted before dock.editor, ops = %#v", ops2)
	}

	mu.Lock()
	ctx1 := lastCtx
	mu.Unlock()
	if ctx1.Cols != 137 || ctx1.Working || !ctx1.HasFooter || ctx1.Footer.Model != "claude-4" || ctx1.Refresh == nil {
		t.Fatalf("DockHeaderContext = %+v", ctx1)
	}

	// Click element with its own OnClick handler.
	host.Event(`{"ev":"action","sf":"pig","id":"dock.header.tabs.scripts","act":"click"}`)
	host.Sync()
	mu.Lock()
	gotClicks := append([]string(nil), clickedIDs...)
	mu.Unlock()
	if !reflect.DeepEqual(gotClicks, []string{"dock.header.tabs.scripts"}) {
		t.Fatalf("OnClick ids = %v", gotClicks)
	}

	// Click element without its own OnClick -> routed to DockHeader.OnAction, which refreshes.
	_ = host.Frames() // drain prior frames
	host.Event(`{"ev":"action","sf":"pig","id":"dock.header.tabs.shell","act":"click"}`)
	host.Sync()
	mu.Lock()
	gotActions := append([]*tern.Action(nil), actionEvents...)
	mu.Unlock()
	if len(gotActions) != 1 || gotActions[0].ID != "dock.header.tabs.shell" {
		t.Fatalf("OnAction events = %#v", gotActions)
	}

	// Check updated text emitted via refresh.
	frames := host.Frames()
	var refreshOps []any
	for _, f := range frames {
		if fops, ok := f.Body["ops"].([]any); ok {
			refreshOps = append(refreshOps, fops...)
		}
	}
	shellBtn := terntest.NodeByID(refreshOps, "dock.header.tabs.shell")
	if shellBtn == nil || terntest.StringProp(shellBtn, "text") != "Shell (idle:shell)" {
		// Check set op if node was patched in place rather than re-added.
		found := false
		for _, raw := range refreshOps {
			arr, ok := raw.([]any)
			if ok && len(arr) >= 3 && arr[0] == "set" && arr[1] == "dock.header.tabs.shell" {
				if p, ok := arr[2].(map[string]any); ok && p["text"] == "Shell (idle:shell)" {
					found = true
				}
			}
		}
		if !found {
			t.Fatalf("expected refreshed shell button text, got ops %#v", refreshOps)
		}
	}

	// Transition to working -> context reflects Working=true.
	_ = host.ApplyOps(fe.Op{
		Kind:   fe.Insert,
		Region: fe.RegionDock,
		ID:     "working",
		Index:  0,
		Node:   fe.Working{Kind: fe.WorkingAgent, Message: "Working"},
	})
	mu.Lock()
	ctxWorking := lastCtx
	mu.Unlock()
	if !ctxWorking.Working {
		t.Fatalf("expected Working=true in DockHeaderContext, got %+v", ctxWorking)
	}
}

func TestDockHeaderEmptyOrUnsetMatchesDefault(t *testing.T) {
	run := func(opts ternfe.Options) []any {
		host := terntest.NewHost(t)
		host.OpenReady(ternfe.FrontendWith(opts), nil)
		return host.ApplyOps(
			fe.Op{Kind: fe.Insert, Region: fe.RegionDock, ID: "editor", Index: 0, Node: fe.Editor{Sendable: true}},
			fe.Op{Kind: fe.Insert, Region: fe.RegionDock, ID: "footer", Index: 1, Node: fe.Footer{Model: "m1"}},
		)
	}

	baseline := run(ternfe.Options{})
	emptyHook := run(ternfe.Options{
		DockHeader: &ternfe.DockHeader{
			Nodes: func(ctx ternfe.DockHeaderContext) []tern.Element { return nil },
		},
	})
	if !reflect.DeepEqual(baseline, emptyHook) {
		t.Fatalf("empty DockHeader differed from baseline:\ngot:  %#v\nwant: %#v", emptyHook, baseline)
	}
}

func TestFormCardRendererTwoStageAndSubmitCancel(t *testing.T) {
	var mu sync.Mutex
	stage := "ask" // "ask" -> "feedback"
	reason := ""

	front := ternfe.FrontendWith(ternfe.Options{
		StructuredTranscript: fe.StructuredTranscriptOptions{FormCards: true},
		FormCardRenderer: &ternfe.FormCardRenderer{
			Build: func(ctx ternfe.FormCardContext) (tern.WireNode, bool) {
				if !strings.HasPrefix(ctx.Card.FormID, "perm:") {
					return tern.WireNode{}, false
				}
				mu.Lock()
				curStage := stage
				curReason := reason
				mu.Unlock()

				if curStage == "feedback" {
					return tern.WireNode{
						ID: ctx.ID,
						K:  tern.KindCard,
						P:  map[string]any{"role": "opencode.permission.reject", "head": "Reject with feedback"},
						C: []tern.WireNode{
							{ID: ctx.ID + ".reason", K: tern.KindInput, P: map[string]any{"text": curReason, "placeholder": "Why?"}},
							{ID: ctx.ID + ".confirm_reject", K: tern.KindButton, P: map[string]any{"text": "Send rejection", "actions": map[string]any{"click": "perm.confirm_reject"}}},
						},
					}, true
				}
				return tern.WireNode{
					ID: ctx.ID,
					K:  tern.KindCard,
					P:  map[string]any{"role": "opencode.permission", "head": ctx.Card.Title},
					C: []tern.WireNode{
						{ID: ctx.ID + ".allow", K: tern.KindButton, P: map[string]any{"text": "Allow", "actions": map[string]any{"click": "perm.allow"}}},
						{ID: ctx.ID + ".reject", K: tern.KindButton, P: map[string]any{"text": "Reject...", "actions": map[string]any{"click": "perm.reject"}}},
					},
				}, true
			},
			OnAction: func(ctx ternfe.FormCardContext, ev *tern.Action) {
				switch ev.Act {
				case "perm.allow":
					ctx.Submit(true, map[string]any{"decision": "allow"}, nil)
				case "perm.reject":
					mu.Lock()
					stage = "feedback"
					mu.Unlock()
					ctx.Refresh()
				case "perm.confirm_reject":
					mu.Lock()
					r := reason
					mu.Unlock()
					ctx.Submit(false, map[string]any{"decision": "reject"}, map[string]string{"reason": r})
				}
			},
			OnEdit: func(ctx ternfe.FormCardContext, ev *tern.Edit) {
				if ev.ID == ctx.ID+".reason" {
					mu.Lock()
					reason = ev.Text
					mu.Unlock()
				}
			},
		},
	})

	host := terntest.NewHost(t)
	host.OpenReady(front, nil)

	ops := host.ApplyOps(fe.Op{
		Kind:   fe.Insert,
		Region: fe.RegionMain,
		ID:     "form1",
		Index:  0,
		Node: fe.FormCard{
			FormID: "perm:bash-1",
			Title:  "Run bash command?",
		},
	})
	card := terntest.NodeByID(ops, "n.form1")
	if card == nil || card["k"] != tern.KindCard || terntest.StringProp(card, "role") != "opencode.permission" {
		t.Fatalf("stage 1 card = %#v", card)
	}

	// Click Reject... -> switches to stage 2 via ctx.Refresh().
	_ = host.Frames()
	host.Event(`{"ev":"action","sf":"pig","id":"n.form1.reject","act":"perm.reject"}`)
	host.Sync()
	frames := host.Frames()
	var stage2Ops []any
	for _, f := range frames {
		if fops, ok := f.Body["ops"].([]any); ok {
			stage2Ops = append(stage2Ops, fops...)
		}
	}
	card2 := terntest.NodeByID(stage2Ops, "n.form1")
	if card2 == nil || terntest.StringProp(card2, "role") != "opencode.permission.reject" {
		t.Fatalf("stage 2 card = %#v (ops: %#v)", card2, stage2Ops)
	}

	// Type feedback and confirm rejection -> SubmitForm receives Submitted=false + notes.
	host.Event(`{"ev":"edit","sf":"pig","id":"n.form1.reason","from":0,"to":0,"text":"too risky"}`)
	host.Event(`{"ev":"action","sf":"pig","id":"n.form1.confirm_reject","act":"perm.confirm_reject"}`)
	host.Sync()

	submits := host.FormSubmits()
	if len(submits) != 1 || submits[0].FormID != "perm:bash-1" || submits[0].Submitted || submits[0].Values["decision"] != "reject" || submits[0].Notes["reason"] != "too risky" {
		t.Fatalf("FormSubmits = %#v", submits)
	}
}

func TestFormCardRendererFallbackMatchesDefault(t *testing.T) {
	formOp := fe.Op{
		Kind:   fe.Insert,
		Region: fe.RegionMain,
		ID:     "form1",
		Index:  0,
		Node: fe.FormCard{
			FormID:     "std-1",
			Title:      "Standard form",
			SubmitText: "Go",
			Sections: []fe.FormSection{{
				ID: "s0",
				Fields: []fe.FormField{{
					ID:      "env",
					Kind:    "select",
					Label:   "Env",
					Default: "dev",
					Options: []fe.FormOption{{Value: "dev", Label: "Dev"}, {Value: "prod", Label: "Prod"}},
				}},
			}},
		},
	}

	run := func(opts ternfe.Options) []any {
		opts.StructuredTranscript = fe.StructuredTranscriptOptions{FormCards: true}
		host := terntest.NewHost(t)
		host.OpenReady(ternfe.FrontendWith(opts), nil)
		return host.ApplyOps(formOp)
	}

	baseline := run(ternfe.Options{})
	fallback := run(ternfe.Options{
		FormCardRenderer: &ternfe.FormCardRenderer{
			Build: func(ctx ternfe.FormCardContext) (tern.WireNode, bool) {
				return tern.WireNode{}, false
			},
		},
	})
	if !reflect.DeepEqual(baseline, fallback) {
		t.Fatalf("FormCardRenderer ok=false differed from baseline:\ngot:  %#v\nwant: %#v", fallback, baseline)
	}
}

func TestToastMapperAndAssistantTurnFooterHooks(t *testing.T) {
	front := ternfe.FrontendWith(ternfe.Options{
		StructuredTranscript: fe.StructuredTranscriptOptions{
			Toasts:         true,
			AssistantTurns: true,
		},
		ToastMapper: func(id string, toast fe.Toast) (tern.WireNode, bool) {
			if toast.Source != "compaction" {
				return tern.WireNode{}, false
			}
			return tern.WireNode{
				ID: id,
				K:  tern.KindRule,
				P: map[string]any{
					"role":  "custom.compaction",
					"label": toast.Text,
				},
			}, true
		},
		AssistantTurnFooter: func(ctx ternfe.AssistantTurnContext) (tern.WireNode, bool) {
			if ctx.Turn.Streaming {
				return tern.WireNode{}, false
			}
			model := "unknown"
			if ctx.HasFooter && ctx.Footer.Model != "" {
				model = ctx.Footer.Model
			}
			dur := ""
			if ctx.Turn.TurnUsage != nil && ctx.Turn.TurnUsage.Duration > 0 {
				dur = ctx.Turn.TurnUsage.Duration.String()
			}
			return tern.WireNode{
				ID: ctx.ID + ".agent_footer",
				K:  tern.KindRow,
				P:  map[string]any{"role": "opencode.turn.footer"},
				C: []tern.WireNode{
					{ID: ctx.ID + ".agent_footer.txt", K: tern.KindText, P: map[string]any{"text": model + " · " + dur, "tone": "accent"}},
				},
			}, true
		},
	})

	host := terntest.NewHost(t)
	host.OpenReady(front, nil)

	ops := host.ApplyOps(
		fe.Op{Kind: fe.Insert, Region: fe.RegionDock, ID: "footer", Index: 0, Node: fe.Footer{Model: "sonnet-4"}},
		fe.Op{Kind: fe.Insert, Region: fe.RegionMain, ID: "t_compact", Index: 0, Node: fe.Toast{
			Level:  fe.ToastInfo,
			Text:   "Compacted 12 messages",
			Source: "compaction",
		}},
		fe.Op{Kind: fe.Insert, Region: fe.RegionMain, ID: "t_other", Index: 1, Node: fe.Toast{
			Level: fe.ToastWarning,
			Text:  "Retrying",
		}},
		fe.Op{Kind: fe.Insert, Region: fe.RegionMain, ID: "turn1", Index: 2, Node: fe.AssistantTurn{
			MessageID: "m1",
			Streaming: false,
			Parts: []fe.AssistantPart{
				{ID: "md", Markdown: &fe.MarkdownText{Role: fe.RoleAssistant, Text: "All set."}},
			},
			TurnUsage: &fe.TurnUsage{Input: 10, Output: 5, Duration: 2 * time.Second},
		}},
	)

	// Compaction toast mapped to KindRule.
	comp := terntest.NodeByID(ops, "n.t_compact")
	if comp == nil || comp["k"] != tern.KindRule || terntest.StringProp(comp, "role") != "custom.compaction" || terntest.StringProp(comp, "label") != "Compacted 12 messages" {
		t.Fatalf("compaction toast = %#v", comp)
	}
	// Non-matching toast fell back to default KindToast.
	other := terntest.NodeByID(ops, "n.t_other")
	if other == nil || other["k"] != tern.KindToast || terntest.StringProp(other, "role") != "pig.toast" || terntest.StringProp(other, "tone") != "warning" {
		t.Fatalf("default toast = %#v", other)
	}
	// AssistantTurn has custom footer child alongside default markdown & usage.
	turnFooter := terntest.NodeByID(ops, "n.turn1.agent_footer")
	if turnFooter == nil || turnFooter["k"] != tern.KindRow || terntest.StringProp(turnFooter, "role") != "opencode.turn.footer" {
		t.Fatalf("assistant turn footer = %#v", turnFooter)
	}
	txt := terntest.NodeByID(ops, "n.turn1.agent_footer.txt")
	if txt == nil || terntest.StringProp(txt, "text") != "sonnet-4 · 2s" || terntest.StringProp(txt, "tone") != "accent" {
		t.Fatalf("assistant turn footer text = %#v", txt)
	}
}

func TestToastMapperAndAssistantTurnFooterFallbackMatchesDefault(t *testing.T) {
	opsIn := []fe.Op{
		{Kind: fe.Insert, Region: fe.RegionMain, ID: "t1", Index: 0, Node: fe.Toast{Level: fe.ToastInfo, Text: "Hello"}},
		{Kind: fe.Insert, Region: fe.RegionMain, ID: "turn1", Index: 1, Node: fe.AssistantTurn{
			MessageID: "m1",
			Parts:     []fe.AssistantPart{{ID: "md", Markdown: &fe.MarkdownText{Role: fe.RoleAssistant, Text: "Hi"}}},
			TurnUsage: &fe.TurnUsage{Input: 10, Output: 20, Duration: time.Second},
		}},
	}

	run := func(opts ternfe.Options) []any {
		opts.StructuredTranscript = fe.StructuredTranscriptOptions{Toasts: true, AssistantTurns: true}
		host := terntest.NewHost(t)
		host.OpenReady(ternfe.FrontendWith(opts), nil)
		return host.ApplyOps(opsIn...)
	}

	baseline := run(ternfe.Options{})
	fallback := run(ternfe.Options{
		ToastMapper: func(string, fe.Toast) (tern.WireNode, bool) {
			return tern.WireNode{}, false
		},
		AssistantTurnFooter: func(ternfe.AssistantTurnContext) (tern.WireNode, bool) {
			return tern.WireNode{}, false
		},
	})
	if !reflect.DeepEqual(baseline, fallback) {
		t.Fatalf("ToastMapper/AssistantTurnFooter ok=false differed from baseline:\ngot:  %#v\nwant: %#v", fallback, baseline)
	}
}

func TestFooterFilterStripsStripSegmentsAndKeepsRawInHooks(t *testing.T) {
	var sideRawStatuses []string
	var dockRawStatuses []string
	front := ternfe.FrontendWith(ternfe.Options{
		FooterFilter: func(f fe.Footer) fe.Footer {
			kept := make([]string, 0, len(f.ExtensionStatuses))
			for _, st := range f.ExtensionStatuses {
				if strings.HasPrefix(st, "codex-state:") {
					continue
				}
				kept = append(kept, st)
			}
			f.ExtensionStatuses = kept
			return f
		},
		SideRegion: &ternfe.SideRegion{
			Role: "codex.side",
			Nodes: func(ctx ternfe.SideRegionContext) []tern.Element {
				if !ctx.HasFooter {
					return nil
				}
				sideRawStatuses = append([]string(nil), ctx.Footer.ExtensionStatuses...)
				return []tern.Element{ui.Text{Common: ui.Common{Key: "st"}, Text: "ok"}}
			},
		},
		DockHeader: &ternfe.DockHeader{
			Role: "codex.header",
			Nodes: func(ctx ternfe.DockHeaderContext) []tern.Element {
				if !ctx.HasFooter {
					return nil
				}
				dockRawStatuses = append([]string(nil), ctx.Footer.ExtensionStatuses...)
				return []tern.Element{ui.Text{Common: ui.Common{Key: "hdr"}, Text: "ok"}}
			},
		},
	})

	host := terntest.NewHost(t)
	host.OpenReady(front, nil)

	rawStatuses := []string{`codex-state:{"mode":"plan"}`, "sandbox:on"}
	ops := host.ApplyOps(
		fe.Op{Kind: fe.Insert, Region: fe.RegionDock, ID: "footer", Index: 0, Node: fe.Footer{
			Cwd:               "~/work",
			Model:             "gpt-5",
			ExtensionStatuses: rawStatuses,
		}},
	)

	// Filtered status strip only draws "sandbox:on" at dock.footer.status.0; no status.1.
	st0 := terntest.NodeByID(ops, "dock.footer.status.0")
	if st0 == nil || terntest.StringProp(st0, "text") != "sandbox:on" {
		t.Fatalf("dock.footer.status.0 = %#v, want sandbox:on", st0)
	}
	if st1 := terntest.NodeByID(ops, "dock.footer.status.1"); st1 != nil {
		t.Fatalf("unexpected dock.footer.status.1 = %#v", st1)
	}
	// Hook contexts still receive the raw, unfiltered ExtensionStatuses.
	if !reflect.DeepEqual(sideRawStatuses, rawStatuses) {
		t.Fatalf("SideRegion raw statuses = %v, want %v", sideRawStatuses, rawStatuses)
	}
	if !reflect.DeepEqual(dockRawStatuses, rawStatuses) {
		t.Fatalf("DockHeader raw statuses = %v, want %v", dockRawStatuses, rawStatuses)
	}

	// Updating to remove the visible status restructures cleanly (0 visible statuses).
	ops = host.ApplyOps(
		fe.Op{Kind: fe.Update, Region: fe.RegionDock, ID: "footer", Index: 0, Node: fe.Footer{
			Cwd:               "~/work",
			Model:             "gpt-5",
			ExtensionStatuses: []string{`codex-state:{"mode":"build"}`},
		}},
	)
	deleted := false
	for _, raw := range ops {
		arr, ok := raw.([]any)
		if ok && len(arr) >= 2 && arr[0] == "del" && arr[1] == "dock.footer.status.0" {
			deleted = true
		}
	}
	if !deleted {
		t.Fatalf("expected dock.footer.status.0 deleted when all statuses filtered out, ops = %#v", ops)
	}
}

func TestFooterFilterUnsetMatchesDefault(t *testing.T) {
	footerOp := fe.Op{
		Kind:   fe.Insert,
		Region: fe.RegionDock,
		ID:     "footer",
		Index:  0,
		Node:   fe.Footer{Cwd: "~/work", Model: "m1", ExtensionStatuses: []string{"alpha", "beta"}},
	}
	run := func(opts ternfe.Options) []any {
		host := terntest.NewHost(t)
		host.OpenReady(ternfe.FrontendWith(opts), nil)
		return host.ApplyOps(footerOp)
	}
	baseline := run(ternfe.Options{})
	identity := run(ternfe.Options{FooterFilter: func(f fe.Footer) fe.Footer { return f }})
	if !reflect.DeepEqual(baseline, identity) {
		t.Fatalf("identity FooterFilter differed from unset:\ngot:  %#v\nwant: %#v", identity, baseline)
	}
}

func TestOnKeyHookConsumesChordsAndPassesThroughUnhandled(t *testing.T) {
	var seen []string
	var sawEditor, sawWorking bool

	front := ternfe.FrontendWith(ternfe.Options{
		OnKey: func(ev ternfe.KeyEvent) bool {
			seen = append(seen, ev.Key.String())
			sawEditor = ev.HasEditor
			sawWorking = ev.Working
			switch {
			case ev.Key.Is("shift+tab"):
				ev.Send("/plan")
				return true
			case ev.Key.Is("ctrl+p"):
				ev.Send("/commands")
				return true
			case ev.Key.Is("f2"):
				return true
			}
			return false
		},
	})

	host := terntest.NewHost(t)
	sess := host.OpenReady(front, nil)
	_ = host.ApplyOps(
		fe.Op{Kind: fe.Insert, Region: fe.RegionDock, ID: "editor", Index: 0, Node: fe.Editor{Sendable: true}},
	)

	// Shift+Tab (CSI Z), Ctrl+P (0x10), F2 (SS3 Q) are consumed by OnKey.
	if !sess.HandleInput("\x1b[Z") {
		t.Fatal("expected Shift+Tab to be consumed by OnKey")
	}
	if !sess.HandleInput("\x10") {
		t.Fatal("expected Ctrl+P to be consumed by OnKey")
	}
	if !sess.HandleInput("\x1bOQ") {
		t.Fatal("expected F2 to be consumed by OnKey")
	}
	// Unhandled key ('a') passes through (HandleInput returns false).
	if sess.HandleInput("a") {
		t.Fatal("expected unhandled 'a' to pass through")
	}

	if !sawEditor || sawWorking {
		t.Fatalf("KeyEvent flags: HasEditor=%v Working=%v, want true false", sawEditor, sawWorking)
	}
	if !reflect.DeepEqual(seen, []string{"shift+tab", "ctrl+p", "f2", "a"}) {
		t.Fatalf("seen chords = %v", seen)
	}
	if sends := host.Sends(); !reflect.DeepEqual(sends, []string{"/plan", "/commands"}) {
		t.Fatalf("Sends = %v, want [/plan /commands]", sends)
	}

	// With OnKey unset, the same keys pass through to PiG untouched.
	hostDefault := terntest.NewHost(t)
	sessDefault := hostDefault.OpenReady(ternfe.FrontendWith(ternfe.Options{}), nil)
	for _, seq := range []string{"\x1b[Z", "\x10", "\x1bOQ"} {
		if sessDefault.HandleInput(seq) {
			t.Fatalf("unset OnKey should not consume %q", seq)
		}
	}
}
