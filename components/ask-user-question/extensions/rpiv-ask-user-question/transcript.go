package ask_user_question

import (
	"regexp"
	"strings"

	"github.com/MichaelKinsy/pigpen/ask-user-question/internal/ui"
	"github.com/MichaelKinsy/pigpen/components/pitui/widthx"
	sdk "github.com/Pi-in-Go/PiG/extensions/sdk"
)

// The transcript call line and receipt. upstream: view/transcript.ts.
// Every line is clamped to the terminal width: Pi stops the whole TUI on a line wider than the
// terminal, so no receipt branch may hand it one.

const (
	transcriptIndent        = "  "
	transcriptColumnGap     = "  "
	transcriptRecommendedRe = `\s*\(Recommended\)$`
)

var recommendedSuffix = regexp.MustCompile(transcriptRecommendedRe)

func truncateTranscriptLine(line string, width int) string {
	return widthx.TruncateToWidth(line, width, "…", false)
}

// recordedQuestions is the questions as the session recorded them. A replayed session hands the
// renderers the raw recorded arguments, so a double-encoded questions array is decoded again here; a
// shape that is still not an array draws as no questions instead of throwing.
func recordedQuestions(args map[string]any) []question {
	if args == nil {
		args = map[string]any{}
	}
	prepared, err := prepareQuestionArguments(args)
	if err != nil || prepared == nil {
		return nil
	}
	raw, ok := prepared["questions"].([]any)
	if !ok {
		return nil
	}
	out := make([]question, 0, len(raw))
	for _, item := range raw {
		q := question{}
		if m, ok := item.(map[string]any); ok {
			q.Header, _ = m["header"].(string)
			q.Question, _ = m["question"].(string)
		}
		out = append(out, q)
	}
	return out
}

// renderAskCallLines is `Ask Format · Migration`: the headers name the questions.
func renderAskCallLines(args map[string]any, theme ui.Theme, width int) []string {
	var headers []string
	for _, q := range recordedQuestions(args) {
		if q.Header != "" {
			headers = append(headers, q.Header)
		}
	}
	title := theme.Fg("toolTitle", theme.Bold("Ask"))
	text := title
	if len(headers) > 0 {
		text = title + " " + theme.Fg("accent", strings.Join(headers, " · "))
	}
	return []string{truncateTranscriptLine(text, width)}
}

// renderAskResultLines is the transcript receipt: one ✓ answer line for a single question, an aligned
// header/answer table for several. A failure shows ✗ with the first line of the model-facing message; a
// declined questionnaire shows a dimmed ✗ no answer.
func renderAskResultLines(result sdk.ToolRenderResult, args map[string]any, theme ui.Theme, expanded, isError bool, width int) []string {
	details, ok := decodeResult(result.Details)
	if !ok {
		details = nil
	}
	if isError || (details != nil && details.Error != "") {
		return []string{truncateTranscriptLine(theme.Fg("error", "✗ "+firstTextLine(result)), width)}
	}
	if details == nil {
		return []string{truncateTranscriptLine(theme.Fg("success", "✓"), width)}
	}
	if details.Cancelled {
		return []string{truncateTranscriptLine(theme.Fg("dim", "✗ "+ui.T("transcript.no_answer", "no answer")), width)}
	}
	questions := recordedQuestions(args)
	var lines []string
	if len(questions) > 1 {
		lines = askTableLines(details, questions, theme, expanded, width)
	} else {
		questionText := ""
		if len(questions) > 0 {
			questionText = questions[0].Question
		}
		lines = askSingleLines(details, questionText, theme, expanded, width)
	}
	return lines
}

func askSingleLines(details *questionnaireResult, questionText string, theme ui.Theme, expanded bool, width int) []string {
	var answer *questionAnswer
	if len(details.Answers) > 0 {
		a := details.Answers[0]
		answer = &a
	}
	lines := askHanging(theme.Fg("success", "✓")+" ", askAnswerText(answer, theme), width)
	expandedText := ""
	if expanded {
		expandedText = questionText
	}
	lines = append(lines, askDetailLines(answer, expandedText, transcriptIndent, theme, width)...)
	return append(lines, askGlobalNoteLines(details, theme, width)...)
}

func askTableLines(details *questionnaireResult, questions []question, theme ui.Theme, expanded bool, width int) []string {
	headerWidth := 0
	for _, q := range questions {
		headerWidth = max(headerWidth, widthx.VisibleWidth(q.Header))
	}
	answerIndent := strings.Repeat(" ", len(transcriptIndent)+headerWidth+len(transcriptColumnGap))
	var lines []string
	for i, q := range questions {
		var answer *questionAnswer
		for j := range details.Answers {
			if details.Answers[j].QuestionIndex == i {
				answer = &details.Answers[j]
				break
			}
		}
		header := q.Header + strings.Repeat(" ", headerWidth-widthx.VisibleWidth(q.Header))
		lines = append(lines, askHanging(transcriptIndent+theme.Fg("muted", header)+transcriptColumnGap, askAnswerText(answer, theme), width)...)
		questionText := ""
		if expanded {
			questionText = q.Question
		}
		lines = append(lines, askDetailLines(answer, questionText, answerIndent, theme, width)...)
	}
	return append(lines, askGlobalNoteLines(details, theme, width)...)
}

func askDetailLines(answer *questionAnswer, questionText, indent string, theme ui.Theme, width int) []string {
	var lines []string
	if questionText != "" {
		lines = append(lines, askHanging(indent, theme.Fg("dim", questionText), width)...)
	}
	if questionText != "" && answer != nil && answer.Preview != "" {
		for _, line := range ui.StripFenceMarkers(strings.Split(answer.Preview, "\n")) {
			lines = append(lines, truncateTranscriptLine(indent+theme.Fg("dim", "│ "+line), width))
		}
	}
	if answer != nil && answer.Notes != "" {
		lines = append(lines, askHanging(indent, theme.Fg("dim", "✎ "+answer.Notes), width)...)
	}
	return lines
}

func askGlobalNoteLines(details *questionnaireResult, theme ui.Theme, width int) []string {
	if details.GlobalNote == "" {
		return nil
	}
	return askHanging(transcriptIndent, theme.Fg("dim", "✎ "+details.GlobalNote), width)
}

func askLabel(text string) string {
	return recommendedSuffix.ReplaceAllString(text, "")
}

func askAnswerText(answer *questionAnswer, theme ui.Theme) string {
	if answer == nil {
		return theme.Fg("dim", ui.T("transcript.not_answered", "not answered"))
	}
	typed := ""
	if answer.Answer != nil && *answer.Answer != "" {
		typed = `"` + *answer.Answer + `"`
	}
	var picks []string
	switch answer.Kind {
	case "option":
		raw := ""
		if answer.Answer != nil {
			raw = *answer.Answer
		}
		picks = []string{askLabel(raw)}
	case "custom":
		if typed != "" {
			picks = []string{typed}
		}
	default: // multi
		for _, label := range answer.Selected {
			picks = append(picks, askLabel(label))
		}
		if typed != "" {
			picks = append(picks, typed)
		}
	}
	var nonEmpty []string
	for _, p := range picks {
		if p != "" {
			nonEmpty = append(nonEmpty, p)
		}
	}
	text := strings.Join(nonEmpty, ", ")
	if text == "" {
		text = noInput
	}
	return theme.Fg("toolOutput", text)
}

// askHanging puts prefix before text wrapped to the width left after it; continuation lines align under text.
func askHanging(prefix, text string, width int) []string {
	indent := widthx.VisibleWidth(prefix)
	wrapped := widthx.WrapTextWithAnsi(text, max(1, width-indent))
	out := make([]string, len(wrapped))
	for i, line := range wrapped {
		if i == 0 {
			out[i] = prefix + line
		} else {
			out[i] = strings.Repeat(" ", indent) + line
		}
	}
	return out
}

func firstTextLine(result sdk.ToolRenderResult) string {
	for _, block := range result.Content {
		if t, _ := block["type"].(string); t == "text" {
			text, _ := block["text"].(string)
			if i := strings.IndexByte(text, '\n'); i >= 0 {
				return text[:i]
			}
			return text
		}
	}
	return ""
}
