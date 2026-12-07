package terntest_test

import (
	"testing"

	fe "github.com/MichaelKinsy/PiG/extensions/sdk/frontend"
	ternfe "github.com/MichaelKinsy/pigpen/piglets/pig-tern/frontend"
	"github.com/MichaelKinsy/pigpen/piglets/pig-tern/frontend/terntest"
	"github.com/stencil-hq/tern-sdk/go/tern"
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
