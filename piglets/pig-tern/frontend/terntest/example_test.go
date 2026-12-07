package terntest_test

import (
	"testing"

	fe "github.com/MichaelKinsy/PiG/extensions/sdk/frontend"
	ternfe "github.com/MichaelKinsy/pigpen/piglets/pig-tern/frontend"
	"github.com/MichaelKinsy/pigpen/piglets/pig-tern/frontend/terntest"
	"github.com/stencil-hq/tern-sdk/go/tern"
	"github.com/stencil-hq/tern-sdk/go/tern/ui"
)

// TestFrontendWithCustomBrandAndToolMapper demonstrates how a piglet in another
// module can test its FrontendWith(Options{...}) integration against the
// in-process fake Tern host without a live Tern process.
func TestFrontendWithCustomBrandAndToolMapper(t *testing.T) {
	front := ternfe.FrontendWith(ternfe.Options{
		Brand: &ternfe.Brand{
			Name:    "my-harness",
			Version: "1.0.0",
		},
		ToolMapper: func(id string, tool fe.ToolCard) (ternfe.ToolPresentation, bool) {
			if tool.Name != "deploy" {
				return ternfe.ToolPresentation{}, false
			}
			return ternfe.ToolPresentation{
				Kind:       tern.KindTool,
				Role:       "my.tool.deploy",
				Title:      "Deploy",
				Target:     tool.Arguments["env"],
				TargetKind: "text",
				Badges:     []any{map[string]any{"text": "live", "tone": "success"}},
				Body: []tern.WireNode{
					{ID: id + ".log", K: tern.KindCode, P: map[string]any{"text": tool.Output, "lang": "text"}},
				},
			}, true
		},
	})

	// Outside Tern, the native frontend declines cleanly.
	nonTern := terntest.NewHost(t)
	if s, err := front.Open(nonTern.NonTernEnv(nil)); err != nil || s != nil {
		t.Fatalf("expected nil session outside Tern, got (%v, %v)", s, err)
	}

	// Inside a fake Tern pane, open the surface and send a frame with a tool card.
	host := terntest.NewHost(t)
	host.OpenReady(front, nil)

	ops := host.ApplyOps(fe.Op{
		Kind:   fe.Insert,
		Region: fe.RegionMain,
		ID:     "t1",
		Index:  0,
		Node: fe.ToolCard{
			Name:      "deploy",
			Arguments: map[string]any{"env": "prod"},
			Status:    fe.ToolDone,
			Output:    "rolled out v1.0.0",
		},
	})

	cards := terntest.NodesByRole(ops, "my.tool.deploy")
	if len(cards) != 1 {
		t.Fatalf("expected 1 deploy card, got %d in %#v", len(cards), ops)
	}
	card := cards[0]
	if card["k"] != tern.KindTool {
		t.Fatalf("card kind = %v, want %q", card["k"], tern.KindTool)
	}
	if got := terntest.StringProp(card, "title"); got != "Deploy" {
		t.Fatalf("card title = %q, want %q", got, "Deploy")
	}
	if got := terntest.StringProp(card, "target"); got != "prod" {
		t.Fatalf("card target = %q, want %q", got, "prod")
	}

	logNode := terntest.NodeByID(ops, "n.t1.log")
	if logNode == nil || logNode["k"] != tern.KindCode {
		t.Fatalf("expected code child n.t1.log, got %#v", logNode)
	}
	if got := terntest.StringProp(logNode, "text"); got != "rolled out v1.0.0" {
		t.Fatalf("log text = %q, want %q", got, "rolled out v1.0.0")
	}
}

// TestFrontendWithDockHeaderFormCardToastAndTurnFooter demonstrates using
// Options.DockHeader, Options.FormCardRenderer, Options.ToastMapper, and
// Options.AssistantTurnFooter together in an adopter test.
func TestFrontendWithDockHeaderFormCardToastAndTurnFooter(t *testing.T) {
	var clickedTab string
	front := ternfe.FrontendWith(ternfe.Options{
		DockHeader: &ternfe.DockHeader{
			Role: "my.composer.tabs",
			Nodes: func(ctx ternfe.DockHeaderContext) []tern.Element {
				if !ctx.HasFooter {
					return nil
				}
				return []tern.Element{
					ui.Button{
						Common: ui.Common{
							Key:     "tab_shell",
							OnClick: func(*tern.Action) { clickedTab = "shell" },
						},
						Text: "Shell",
					},
				}
			},
		},
		FormCardRenderer: &ternfe.FormCardRenderer{
			Build: func(ctx ternfe.FormCardContext) (tern.WireNode, bool) {
				return tern.WireNode{
					ID: ctx.ID,
					K:  tern.KindCard,
					P:  map[string]any{"role": "my.approval", "head": ctx.Card.Title},
					C: []tern.WireNode{
						{ID: ctx.ID + ".yes", K: tern.KindButton, P: map[string]any{"text": "1. Approve", "actions": map[string]any{"click": "approve"}}},
					},
				}, true
			},
			OnAction: func(ctx ternfe.FormCardContext, ev *tern.Action) {
				if ev.Act == "approve" {
					ctx.Submit(true, map[string]any{"choice": 1}, nil)
				}
			},
		},
		ToastMapper: func(id string, toast fe.Toast) (tern.WireNode, bool) {
			if toast.Source != "compaction" {
				return tern.WireNode{}, false
			}
			return tern.WireNode{ID: id, K: tern.KindRule, P: map[string]any{"role": "my.compaction", "label": toast.Text}}, true
		},
		AssistantTurnFooter: func(ctx ternfe.AssistantTurnContext) (tern.WireNode, bool) {
			return tern.WireNode{ID: ctx.ID + ".meta", K: tern.KindText, P: map[string]any{"role": "my.turn.footer", "text": "Build · 1s"}}, true
		},
		StructuredTranscript: fe.StructuredTranscriptOptions{Toasts: true, AssistantTurns: true, FormCards: true},
	})

	host := terntest.NewHost(t)
	host.OpenReady(front, nil)
	ops := host.ApplyOps(
		fe.Op{Kind: fe.Insert, Region: fe.RegionDock, ID: "footer", Index: 1, Node: fe.Footer{Model: "m1"}},
		fe.Op{Kind: fe.Insert, Region: fe.RegionDock, ID: "editor", Index: 0, Node: fe.Editor{Sendable: true}},
		fe.Op{Kind: fe.Insert, Region: fe.RegionMain, ID: "c1", Index: 0, Node: fe.Toast{Text: "Compacted", Source: "compaction"}},
		fe.Op{Kind: fe.Insert, Region: fe.RegionMain, ID: "a1", Index: 1, Node: fe.AssistantTurn{Parts: []fe.AssistantPart{{ID: "md", Markdown: &fe.MarkdownText{Role: fe.RoleAssistant, Text: "Hi"}}}}},
		fe.Op{Kind: fe.Insert, Region: fe.RegionMain, ID: "f1", Index: 2, Node: fe.FormCard{FormID: "approve-1", Title: "Approve edit?"}},
	)
	if n := terntest.NodeByID(ops, "dock.header"); n == nil || terntest.StringProp(n, "role") != "my.composer.tabs" {
		t.Fatalf("dock.header = %#v", n)
	}
	if n := terntest.NodeByID(ops, "n.c1"); n == nil || n["k"] != tern.KindRule {
		t.Fatalf("compaction rule = %#v", n)
	}
	if n := terntest.NodeByID(ops, "n.a1.meta"); n == nil || terntest.StringProp(n, "role") != "my.turn.footer" {
		t.Fatalf("turn footer = %#v", n)
	}
	host.Event(`{"ev":"action","sf":"pig","id":"dock.header.tab_shell","act":"click"}`)
	host.Event(`{"ev":"action","sf":"pig","id":"n.f1.yes","act":"approve"}`)
	host.Sync()
	if clickedTab != "shell" {
		t.Fatalf("clickedTab = %q, want shell", clickedTab)
	}
	submits := host.FormSubmits()
	if len(submits) != 1 || submits[0].FormID != "approve-1" || !submits[0].Submitted {
		t.Fatalf("FormSubmits = %#v", submits)
	}
}
