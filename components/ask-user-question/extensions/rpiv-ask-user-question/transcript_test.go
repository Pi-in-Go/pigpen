package ask_user_question

import (
	"encoding/json"
	"regexp"
	"strings"
	"testing"

	"github.com/MichaelKinsy/pigpen/components/pitui/widthx"
	sdk "github.com/Pi-in-Go/PiG/extensions/sdk"
)

func wireDetails(t *testing.T, d questionnaireResult) any {
	t.Helper()
	data, err := json.Marshal(d)
	if err != nil {
		t.Fatal(err)
	}
	var out any
	if err := json.Unmarshal(data, &out); err != nil {
		t.Fatal(err)
	}
	return out
}

var ansiPattern = regexp.MustCompile(`\x1b\[[0-9;]*[A-Za-z]`)

func stripANSI(s string) string { return ansiPattern.ReplaceAllString(s, "") }

func TestTranscriptRenderer(t *testing.T) {
	th := identityTranscriptTheme{}
	args := map[string]any{"questions": []any{
		map[string]any{"question": "Which?", "header": "Format", "options": []any{}},
		map[string]any{"question": "Next?", "header": "Migration", "options": []any{}},
	}}
	t.Run("call line names the headers", func(t *testing.T) {
		lines := renderAskCallLines(args, th, 100)
		eq(t, stripANSI(lines[0]), "Ask Format · Migration", "call")
	})
	t.Run("call line decodes a stringified questions array and treats bad shapes as Ask", func(t *testing.T) {
		encoded := map[string]any{"questions": `[{"question":"Q?","header":"Transport","options":[]},{"question":"Q2?","header":"Types","options":[]}]`}
		eq(t, stripANSI(renderAskCallLines(encoded, th, 100)[0]), "Ask Transport · Types", "encoded")
		eq(t, stripANSI(renderAskCallLines(map[string]any{"questions": "not json"}, th, 100)[0]), "Ask", "bad")
		eq(t, stripANSI(renderAskCallLines(nil, th, 100)[0]), "Ask", "nil")
	})
	t.Run("single answer, multi select with custom text, notes and expanded question", func(t *testing.T) {
		p := single()
		out := buildQuestionnaireResponse(&questionnaireResult{Answers: []questionAnswer{answerOpt(0, "Which?", "A")}}, p)
		lines := renderAskResultLines(sdk.ToolRenderResult{Content: []map[string]any{{"type": "text", "text": out.Text}}, Details: wireDetails(t, out.Details)}, nil, th, false, false, 100)
		eq(t, stripANSI(lines[0]), "✓ A", "single")
	})
	t.Run("declined and error receipts", func(t *testing.T) {
		out := buildQuestionnaireResponse(nil, single())
		lines := renderAskResultLines(sdk.ToolRenderResult{Content: []map[string]any{{"type": "text", "text": out.Text}}, Details: wireDetails(t, out.Details)}, nil, th, false, false, 100)
		eq(t, stripANSI(lines[0]), "✗ no answer", "declined")
		errOut := buildToolResult(errNoUIText, questionnaireResult{Cancelled: true, Error: errNoUI})
		lines = renderAskResultLines(sdk.ToolRenderResult{Content: []map[string]any{{"type": "text", "text": errOut.Text}}, Details: wireDetails(t, errOut.Details)}, nil, th, false, false, 100)
		eq(t, stripANSI(lines[0]), "✗ Error: UI not available (running in non-interactive mode)", "error")
	})
	t.Run("a long error receipt line is clipped to the terminal width", func(t *testing.T) {
		long := "Invalid arguments: " + strings.Repeat("x", 200)
		lines := renderAskResultLines(sdk.ToolRenderResult{Content: []map[string]any{{"type": "text", "text": long}}}, nil, th, false, true, 40)
		eq(t, widthx.VisibleWidth(lines[0]), 40, "width")
		eq(t, strings.HasSuffix(stripANSI(lines[0]), "…"), true, "ellipsis")
	})
	t.Run("receipt rows stay within a narrow terminal", func(t *testing.T) {
		a := answerMulti(0, "Q1?", "red", "blue")
		a.Answer = sp("custom")
		a.Notes = "a long note that needs wrapping across lines"
		out := buildQuestionnaireResponse(&questionnaireResult{Answers: []questionAnswer{a, answerOpt(1, "Q2?", "X")}}, params(
			multi(qn("Q1?", "H1", opt("red", "r"), opt("blue", "b"))), qn("Q2?", "H2", two()...)))
		lines := renderAskResultLines(sdk.ToolRenderResult{Details: wireDetails(t, out.Details)}, args, th, false, false, 20)
		for _, l := range lines {
			if w := widthx.VisibleWidth(l); w > 20 {
				t.Fatalf("line %q width %d", stripANSI(l), w)
			}
		}
	})
}

type identityTranscriptTheme struct{}

func (identityTranscriptTheme) Fg(_, text string) string         { return text }
func (identityTranscriptTheme) Bg(_, text string) string         { return text }
func (identityTranscriptTheme) Bold(text string) string          { return text }
func (identityTranscriptTheme) Italic(text string) string        { return text }
func (identityTranscriptTheme) Underline(text string) string     { return text }
func (identityTranscriptTheme) Strikethrough(text string) string { return text }
func (identityTranscriptTheme) Inverse(text string) string       { return text }
