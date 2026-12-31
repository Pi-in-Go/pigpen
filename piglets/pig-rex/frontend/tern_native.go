package frontend

import (
	"strings"

	ternfe "github.com/MichaelKinsy/pigpen/piglets/pig-tern/frontend"
	fe "github.com/Pi-in-Go/PiG/extensions/sdk/frontend"
	"github.com/stencil-hq/tern/sdk/go/tern"
)

const (
	rexBrandName    = "pig-rex"
	rexBrandVersion = "0.1.0"
)

// Frontend is the factory symbol discovered by PiG's fused Piglet builder.
// Inside Tern (TERM_PROGRAM=tern, not inside a multiplexer, PIG_TUI_NATIVE!=0)
// it opens pig-tern's native session with pig-rex's brand; outside Tern it
// returns (nil, nil) so PiG's stock terminal UI runs unchanged.
func Frontend() fe.Frontend {
	return rexNativeFrontend{
		inner: ternfe.FrontendWith(ternfe.Options{
			Brand: &ternfe.Brand{
				Name:    rexBrandName,
				Version: rexBrandVersion,
				Welcome: rexWelcomeNode,
			},
			FooterFilter: rexFooterFilter,
			StructuredTranscript: fe.StructuredTranscriptOptions{
				Toasts:         true,
				AssistantTurns: true,
				FormCards:      true,
			},
		}),
	}
}

type rexNativeFrontend struct {
	inner fe.Frontend
}

func (f rexNativeFrontend) Open(env fe.Env) (fe.Session, error) {
	if env.Getenv == nil {
		return nil, nil
	}
	return f.inner.Open(env)
}

// rexWelcomeNode builds pig-rex's native Tern welcome card replacing PiG's
// clickable startup header (matching piglets/pig-rex/piglet.yaml:3-7).
func rexWelcomeNode(ctx ternfe.WelcomeContext) (tern.WireNode, bool) {
	name := strings.TrimSpace(ctx.Name)
	if name == "" {
		name = rexBrandName
	}
	head := name
	if v := strings.TrimSpace(ctx.Version); v != "" {
		head += " v" + strings.TrimPrefix(v, "v")
	}
	children := []tern.WireNode{
		{
			ID: ctx.ID + ".sub",
			K:  tern.KindText,
			P: map[string]any{
				"spans": []any{
					map[string]any{"t": "Rex multiplexer harness", "s": "muted"},
					map[string]any{"t": " · ", "s": "dim"},
					map[string]any{"t": "pigpen-rex", "s": "mono"},
					map[string]any{"t": " skill · ", "s": "dim"},
					map[string]any{"t": "/hotkeys", "s": "mono"},
					map[string]any{"t": " keys", "s": "dim"},
				},
			},
		},
	}
	return tern.WireNode{
		ID: ctx.ID,
		K:  tern.KindCard,
		P: map[string]any{
			"role": "rex.welcome",
			"head": head,
		},
		C: children,
	}, true
}

func rexFooterFilter(f fe.Footer) fe.Footer {
	if len(f.ExtensionStatuses) == 0 {
		return f
	}
	filtered := make([]string, 0, len(f.ExtensionStatuses))
	for _, s := range f.ExtensionStatuses {
		if trimmed := strings.TrimSpace(s); trimmed != "" {
			filtered = append(filtered, trimmed)
		}
	}
	f.ExtensionStatuses = filtered
	return f
}
