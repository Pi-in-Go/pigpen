package ui

import (
	"strings"

	tui "github.com/MichaelKinsy/pigpen/components/pitui"
)

// Affordance templates shown below the bordered preview when focused on a preview-bearing option.
// upstream: preview-block-renderer.ts NOTES_AFFORDANCE_TEMPLATE / NOTES_EDIT_AFFORDANCE_TEMPLATE.
const (
	NotesAffordanceTemplate     = "Notes: press {key} to add notes"
	NotesEditAffordanceTemplate = "Note saved: press {key} to edit"
	KeyPlaceholderForPreview    = "{key}"

	NotesAffordanceAdd  = "add"
	NotesAffordanceEdit = "edit"
	NotesAffordanceNone = "none"
)

var (
	NotesAffordanceText     = strings.Replace(NotesAffordanceTemplate, KeyPlaceholderForPreview, DefaultNotesKey, 1)
	NotesEditAffordanceText = strings.Replace(NotesEditAffordanceTemplate, KeyPlaceholderForPreview, DefaultNotesKey, 1)
)

func affordanceText(affordance, notesKey string) string {
	text := T("preview.notes_affordance", NotesAffordanceTemplate)
	if affordance == NotesAffordanceEdit {
		text = T("preview.notes_edit_affordance", NotesEditAffordanceTemplate)
	}
	return strings.Replace(text, KeyPlaceholderForPreview, FormatNotesKeyForDisplay(notesKey), 1)
}

func contentBudgetFor(mode PreviewLayoutMode) int {
	cap := MaxPreviewHeightStacked
	if mode == LayoutSideBySide {
		cap = MaxPreviewHeightSideBySide
	}
	return max(1, cap-BorderVerticalOverhead-NotesAffordanceOverhead)
}

func innerWidthFor(width int) int {
	return max(1, width-BorderHorizontalOverhead-2*BorderInnerPaddingHorizontal)
}

// PreviewBlockRendererConfig configures NewPreviewBlockRenderer.
type PreviewBlockRendererConfig struct {
	Question      QuestionData
	Theme         Theme
	MarkdownTheme *tui.MarkdownTheme
	// NotesKey is the resolved notes key named by the affordance.
	NotesKey string
}

// PreviewBlockRenderer renders the bordered markdown preview block for one question. Not a Component: a pure
// render-and-measure helper consumed by PreviewPane. upstream: PreviewBlockRenderer.
type PreviewBlockRenderer struct {
	theme    Theme
	notesKey string
	cache    *MarkdownContentCache
}

func NewPreviewBlockRenderer(config PreviewBlockRendererConfig) *PreviewBlockRenderer {
	notesKey := config.NotesKey
	if notesKey == "" {
		notesKey = DefaultNotesKey
	}
	return &PreviewBlockRenderer{theme: config.Theme, notesKey: notesKey, cache: NewMarkdownContentCache(config.Question, config.Theme, config.MarkdownTheme)}
}

func (r *PreviewBlockRenderer) HasAnyPreview() bool      { return r.cache.HasAnyPreview() }
func (r *PreviewBlockRenderer) Has(optionIndex int) bool { return r.cache.Has(optionIndex) }
func (r *PreviewBlockRenderer) Invalidate()              { r.cache.Invalidate() }

// BlockHeight is BorderVerticalOverhead + contentRows + NotesAffordanceOverhead; always equals len(RenderBlock).
func (r *PreviewBlockRenderer) BlockHeight(width, optionIndex int, mode PreviewLayoutMode) int {
	contentBudget := contentBudgetFor(mode)
	rawRows := len(r.cache.BodyFor(optionIndex, innerWidthFor(width)))
	return BorderVerticalOverhead + min(rawRows, contentBudget) + NotesAffordanceOverhead
}

// RenderBlock renders bordered box + blank separator + affordance row (always emitted, empty when gated).
// affordance is NotesAffordanceAdd, NotesAffordanceEdit or NotesAffordanceNone.
// upstream: preview-block-renderer.ts renderBlock.
func (r *PreviewBlockRenderer) RenderBlock(width, optionIndex int, mode PreviewLayoutMode, affordance string) []string {
	contentBudget := contentBudgetFor(mode)
	maxInnerWidth := innerWidthFor(width)

	raw := r.cache.BodyFor(optionIndex, maxInnerWidth)
	truncated := len(raw) > contentBudget
	hidden := 0
	contentLines := raw
	if truncated {
		hidden = len(raw) - contentBudget
		contentLines = raw[:contentBudget]
	}

	_, boxWidth := ComputeBoxDimensions(contentLines, maxInnerWidth)
	colorFn := func(s string) string { return r.theme.Fg("accent", s) }
	boxedLines := RenderBorderedBox(contentLines, boxWidth, colorFn, hidden)

	text := ""
	if affordance != NotesAffordanceNone && r.cache.Has(optionIndex) {
		text = r.theme.Fg("muted", affordanceText(affordance, r.notesKey))
	}
	out := make([]string, 0, len(boxedLines)+2)
	out = append(out, boxedLines...)
	return append(out, "", text)
}
