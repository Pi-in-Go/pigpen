package frontend

import (
	"encoding/base64"
	"slices"
	"strconv"
	"strings"

	fe "github.com/MichaelKinsy/PiG/extensions/sdk/frontend"
	"github.com/stencil-hq/tern/sdk/go/tern"
	"github.com/stencil-hq/tern/sdk/go/tern/ui"
)

// PiG asks the user through a dialog: an extension's select or confirm,
// which is also how its tools ask for permission. The dialog arrives
// as a plain Selector in the dock, like /model's, and PiG's program status
// (OSC 7501) says it is blocked on it, with the kind of question and the
// dialog's title. A selector PiG is blocked on draws as Tern's ask composer
// in the dock, where the editor was, and not as a picker sheet: Tern then
// knows the pane asks something and what, so its needs-you cards, a phone's
// Lock Screen and notifications show the question and answer it, and Carly
// and plugins hold their prompts until it is answered.
//
// Keys still reach PiG on the pty and drive the dialog; the selection comes
// back as the node's Selected. An answer given in Tern, in the pane or from
// a card, is PiG's Choose action on the selector.

// blocked is what PiG's last program status report says it waits on: the
// kind (permission, question or auth) and the dialog's title. The zero value
// is a PiG that is not blocked.
type blocked struct {
	kind, msg string
}

// The blocked kinds a selector answers. PiG also blocks on a login (auth),
// which no selector's choice answers.
const (
	askPermission = "permission"
	askQuestion   = "question"
)

// parseBlocked reads a program status report, ESC ] 7501 ;
// state=S[:app=A][:kind=K][:msg=M] ESC \ with M in base64.
func parseBlocked(report string) blocked {
	body, ok := strings.CutPrefix(report, "\x1b]7501;")
	if !ok {
		return blocked{}
	}
	body = strings.TrimSuffix(strings.TrimSuffix(body, "\x1b\\"), "\a")
	var state string
	var b blocked
	for pair := range strings.SplitSeq(body, ":") {
		switch key, value, _ := strings.Cut(pair, "="); key {
		case "state":
			state = value
		case "kind":
			b.kind = value
		case "msg":
			if msg, err := base64.StdEncoding.DecodeString(value); err == nil {
				b.msg = string(msg)
			}
		}
	}
	if state != "blocked" {
		return blocked{}
	}
	return b
}

// maxPermissionOptions is how many options a permission prompt shows as a
// row of buttons; one with more asks as a question, whose choices wrap.
const maxPermissionOptions = 4

// asks reports the kind of ask sel draws as while PiG is blocked on b, or ""
// for a picker sheet. Only a dialog is an ask: a flat list with a title,
// without search, tabs, a confirm strip or a loading state, whose title is
// the one the status names. /model opened while an extension's overlay
// blocks stays a picker.
func (b blocked) asks(sel fe.Selector) string {
	if b.kind != askPermission && b.kind != askQuestion {
		return ""
	}
	if sel.Searchable || sel.Loading || sel.Confirm != "" || len(sel.Tabs) > 0 || len(sel.Items) == 0 {
		return ""
	}
	if slices.ContainsFunc(sel.Items, func(item fe.SelectorItem) bool { return item.Depth > 0 || item.Checked }) {
		return ""
	}
	if !strings.HasPrefix(strings.TrimSpace(sel.Title), b.msg) {
		return ""
	}
	if b.kind == askPermission && len(sel.Items) > maxPermissionOptions {
		return askQuestion
	}
	return b.kind
}

// askOf is the ask a dock node draws as (blocked.asks), decided when the
// node becomes a selector and kept while it stays one: PiG reports that it
// is no longer blocked before it removes the dialog, and the dialog must not
// turn into a picker sheet for that last frame.
func (s *session) askOf(prev, next fe.Node, ask string) string {
	sel, ok := next.(fe.Selector)
	if !ok {
		return ""
	}
	if _, was := prev.(fe.Selector); was {
		return ask
	}
	return s.blocked.asks(sel)
}

// inLayer reports whether the entry draws as a sheet in the layer: a
// selector or the settings, but an ask, which stays in the dock.
func (e *entry) inLayer() bool {
	return isLayerNode(e.node) && e.ask == ""
}

// sameAsk reports whether two selectors draw the same ask. An ask is small
// and renders whole, its selection too.
func sameAsk(a, b fe.Selector) bool {
	return a.Title == b.Title && a.Description == b.Description && a.Status == b.Status &&
		a.Selected == b.Selected && slices.Equal(a.Items, b.Items)
}

// askProps mark the container as Tern's ask composer
// (docs/src/protocol/documents.md, "Composer capabilities"): a composer
// that shows a question in place of its draft. Tern never sends a prompt
// into it, holds input typed for the editor while it shows, and reads its
// text as what the chat asks.
var askProps = map[string]any{"composerPart": "composer", "ask": true}

// askActionsProps mark the row of an ask's answer actions, where Tern keeps
// the bar's model and effort chips while the question shows.
var askActionsProps = map[string]any{"composerPart": "actions"}

// Tern's needs-you cards, Lock Screen and notifications file a prompt under
// Approvals, and answer it with its buttons, only when they find omp's
// permission sheet (app/tern/src/attention.rs find_overlay_prompt): no
// composer part says "permission". These are that sheet's roles, set on a
// permission ask alone; a question needs none of them.
const (
	ompPermissionRole = "omp.overlay.permission"
	ompQuestionRole   = "omp.ask.question"
	ompActionsRole    = "omp.actions"
	ompButtonRole     = "omp.btn"
)

// askItem is the id of an ask's one question in its questionnaire.
const askItem = "answer"

// askHint says which keys answer a question, in place of the number keys
// Tern's hint names: PiG's dialog takes the keys, and none by number.
const askHint = "↑↓ to move · Enter to answer · Esc to cancel"

// askElement draws the selector PiG is blocked on as an ask composer, by
// its kind (blocked.asks).
//
// A question is Tern's questionnaire with one question, the selector's items
// as its choices and the selection as its answer, which Tern reads as it is
// (attention.rs find_questions_prompt). A click on a choice, or an answer
// from a card or a Lock Screen, changes the answer, and that chooses the
// item.
//
// A permission prompt is omp's permission sheet: the question, then a
// button for each option. Tern lists the options from the last button, so
// the buttons run in reverse and PiG's first option, where its selection
// starts, leads Tern's list. The selected option is the primary button, the
// one Enter presses. Cancel is no option of the prompt, so it has no button
// role.
func (s *session) askElement(id string, sel fe.Selector, kind string) tern.Element {
	dismiss := ui.Button{
		Common:  ui.Common{Key: "cancel", OnClick: func(*tern.Action) { s.act(id, fe.Dismiss, "", "") }},
		Text:    "Cancel",
		Keys:    []string{"esc"},
		Variant: ui.ButtonQuiet,
		Size:    ui.SizeSM,
	}
	actions := ui.Row{
		Common:   ui.Common{Key: "actions", Props: askActionsProps},
		Gap:      ui.GapSM,
		Children: []tern.Element{ui.Spacer{Common: ui.Common{Key: "fill", Grow: 1}}, dismiss},
	}
	detail := joinNonEmpty(" · ", sel.Description, sel.Status)
	composer := ui.Col{Common: ui.Common{Key: id, Props: askProps}, Gap: ui.GapSM}

	if kind == askPermission {
		composer.Role = ompPermissionRole
		actions.Role = ompActionsRole
		for i, item := range slices.Backward(sel.Items) {
			button := ui.Button{
				Common: ui.Common{Key: strconv.Itoa(i), Role: ompButtonRole, Title: item.Detail},
				Text:   item.Label,
				Size:   ui.SizeSM,
			}
			button.OnClick = func(*tern.Action) { s.act(id, fe.Choose, item.ID, "") }
			if item.ID == sel.Selected {
				button.Variant = ui.ButtonPrimary
				button.Keys = []string{"enter"}
			}
			actions.Children = append(actions.Children, button)
		}
		composer.Children = []tern.Element{
			ui.Text{Common: ui.Common{Key: "question", Role: ompQuestionRole}, Text: sel.Title},
			ui.Text{Common: ui.Common{Key: "detail", Tone: ui.ToneMuted, Hidden: detail == ""}, Text: detail},
			actions,
		}
		return composer
	}

	question := ui.Question{ID: askItem, Prompt: sel.Title, Description: detail, Choices: make([]ui.Choice, len(sel.Items))}
	for i, item := range sel.Items {
		question.Choices[i] = ui.Choice{Value: item.ID, Label: item.Label, Detail: item.Detail}
	}
	questions := ui.Questions{
		Common:  ui.Common{Key: "questions"},
		Items:   []ui.Question{question},
		Variant: ui.QuestionsInline,
		Hint:    new(askHint),
	}
	if sel.Selected != "" {
		questions.Answers = map[string]any{askItem: sel.Selected}
	}
	node := questions.Node()
	node.OnChange = func(ev *tern.Change) {
		// Tern follows an answer from a card with the questionnaire's
		// submit; the change already chose, and closed the dialog.
		if item, ok := ev.Value.(string); ok && ev.Item == askItem {
			s.act(id, fe.Choose, item, "")
		}
	}
	composer.Children = []tern.Element{node, actions}
	return composer
}
