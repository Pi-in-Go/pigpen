package ui

import (
	"strings"
	"testing"
)

func TestRouteKeyDigitsAndNotesKey(t *testing.T) {
	opts := []WrappingSelectItem{{Kind: KindOption, Label: "A"}, {Kind: KindOption, Label: "B"}, {Kind: KindOption, Label: "C"}, {Kind: KindOther, Label: "Type something."}, {Kind: KindNext, Label: "Next"}}
	rt := func(over func(*QuestionnaireRuntime)) QuestionnaireRuntime {
		r := QuestionnaireRuntime{
			Keybindings: newTestKeybindings(),
			Questions:   []QuestionData{{Question: "Pick one", Header: "H", Options: []OptionData{{Label: "A"}, {Label: "B"}, {Label: "C"}}}},
			Items:       opts,
		}
		if over != nil {
			over(&r)
		}
		return r
	}
	st := func(over func(*QuestionnaireState)) QuestionnaireState {
		s := initialState()
		if over != nil {
			over(&s)
		}
		return s
	}

	a := RouteKey("2", st(nil), rt(nil))
	eqv(t, a.Kind, ActionConfirm)
	eqv(t, *a.Answer.Answer, "B")
	a = RouteKey("\x1b[50u", st(nil), rt(nil))
	eqv(t, a.Kind, ActionConfirm)
	eqv(t, *a.Answer.Answer, "B")
	a = RouteKey("4", st(nil), rt(nil))
	eqv(t, a.Kind, ActionNav)
	eqv(t, a.NextIndex, 3)
	a = RouteKey("2", st(func(s *QuestionnaireState) { s.InputMode = true; s.OptionIndex = 3 }), rt(nil))
	eqv(t, a.Kind, ActionIgnore)
	a = RouteKey("2", st(func(s *QuestionnaireState) { s.NotesVisible = true }), rt(nil))
	eqv(t, a.Kind, ActionNotesForward)

	mq := rt(func(r *QuestionnaireRuntime) {
		r.Questions = []QuestionData{{Question: "Pick?", Header: "H", MultiSelect: true, Options: []OptionData{{Label: "A"}, {Label: "B"}}}}
		r.Items = opts[:4]
	})
	a = RouteKey("2", st(nil), mq)
	eqv(t, a.Kind, ActionToggle)
	eqv(t, a.Index, 1)
	for _, data := range []string{"0", "9", "12"} {
		a = RouteKey(data, st(nil), rt(nil))
		eqv(t, a.Kind, ActionIgnore)
	}
	// The unnumbered Next row has no digit.
	a = RouteKey("5", st(nil), rt(nil))
	eqv(t, a.Kind, ActionIgnore)

	// Configured notes key: non-Latin single char and a modifier spec; n no longer opens notes.
	a = RouteKey("т", st(nil), rt(func(r *QuestionnaireRuntime) { r.NotesKey = "т" }))
	eqv(t, a.Kind, ActionNotesEnter)
	a = RouteKey("n", st(nil), rt(func(r *QuestionnaireRuntime) { r.NotesKey = "т" }))
	eqv(t, a.Kind, ActionIgnore)
	a = RouteKey("\x0e", st(nil), rt(func(r *QuestionnaireRuntime) { r.NotesKey = "ctrl+n" }))
	eqv(t, a.Kind, ActionNotesEnter)
	a = RouteKey("2", st(nil), rt(func(r *QuestionnaireRuntime) { r.NotesKey = "2" }))
	eqv(t, a.Kind, ActionNotesEnter)
}

func TestMultiSelectStateTogether(t *testing.T) {
	q := QuestionData{Question: "Pick colors?", Header: "Colors", MultiSelect: true, Options: []OptionData{{Label: "red"}, {Label: "blue"}}}
	ctx := ApplyContext{Questions: []QuestionData{q}, ItemsByTab: [][]WrappingSelectItem{{{Kind: KindOption, Label: "red"}, {Kind: KindOption, Label: "blue"}, {Kind: KindOther, Label: "Type something."}, {Kind: KindNext, Label: "Next"}}}}
	state := initialState()
	state.CurrentTab = 0
	state.MultiSelectChecked = map[int]bool{0: true}
	state.CustomDraftsByTab = map[int]string{0: "custom"}
	state.InputMode = true
	state.OptionIndex = 2
	r := Reduce(state, QuestionnaireAction{Kind: ActionNav, NextIndex: 3, InputValue: "custom"}, ctx)
	eqv(t, r.State.Answers[0].Kind, "multi")
	eqv(t, r.State.Answers[0].Selected, []string{"red"})
	eqv(t, *r.State.Answers[0].Answer, "custom")

	// A custom confirm on a multi-select tab becomes kind multi with the checked labels.
	state = initialState()
	state.CurrentTab = 0
	state.MultiSelectChecked = map[int]bool{1: true}
	r = Reduce(state, QuestionnaireAction{Kind: ActionConfirm, Answer: QuestionAnswer{QuestionIndex: 0, Question: q.Question, Kind: "custom", Answer: strp("typed")}}, ctx)
	eqv(t, r.State.Answers[0].Kind, "multi")
	eqv(t, r.State.Answers[0].Selected, []string{"blue"})
	eqv(t, *r.State.Answers[0].Answer, "typed")

	// Enter in the custom input row on a multi-select question carries selected labels and the buffer.
	r = Reduce(state, QuestionnaireAction{Kind: ActionMultiConfirm, Selected: []string{"blue"}, MultiAnswer: strp("typed")}, ctx)
	eqv(t, r.State.Answers[0].Kind, "multi")
	eqv(t, r.State.Answers[0].Selected, []string{"blue"})
	eqv(t, *r.State.Answers[0].Answer, "typed")
}

func TestSavedNoteDisplayAndHints(t *testing.T) {
	th := identityTheme{}
	notesByTab := map[int]string{0: "line one\nline two"}
	answers := map[int]QuestionAnswer{}
	note, ok := SelectSavedNote(notesByTab, answers, 0)
	eqv(t, ok, true)
	eqv(t, note, "line one\nline two")

	q := &QuestionData{Question: "Q?", Header: "H", Options: []OptionData{{Label: "A"}}}
	state := initialState()
	state.NotesByTab = notesByTab
	strategy := NewQuestionTabStrategy(QuestionTabStrategyConfig{
		Theme: th, Questions: []QuestionData{*q}, NotesInput: nil, CollapseKey: "off", NotesKey: "т",
	})
	mid := strategy.MidRows(&state)
	eqv(t, len(mid), 1)
	lines := mid[0].Render(100)
	eqv(t, strings.TrimSpace(lines[0]), "Note for this answer: line one …")
	eqv(t, strings.Contains(BuildHintText(q, false, &state, "off", "т"), "т to add notes"), true)
	eqv(t, strings.Contains(BuildSubmitHintText(&state, "ctrl+n"), "Ctrl+N to add a note"), true)

	submit := NewSubmitTabStrategy(SubmitTabStrategyConfig{Theme: th, Questions: []QuestionData{*q}, NotesKey: "т"})
	state.Answers = map[int]QuestionAnswer{0: {QuestionIndex: 0, Question: "Q?", Kind: "option", Answer: strp("A"), Notes: "saved"}}
	out := strings.Join(submit.BodyComponent(&state).Render(100), "\n")
	eqv(t, strings.Contains(out, "Note for this answer: saved"), true)
}
