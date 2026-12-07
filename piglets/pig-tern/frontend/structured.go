package frontend

import (
	"fmt"
	"maps"
	"strings"

	fe "github.com/MichaelKinsy/PiG/extensions/sdk/frontend"
	"github.com/stencil-hq/tern-sdk/go/tern"
	"github.com/stencil-hq/tern-sdk/go/tern/ui"
)

// StructuredTranscript opts into PiG's additive D91 structured transcript nodes
// when requested via Options.StructuredTranscript. Sessions without it set
// return the zero value so existing flat-stream behaviour stays unchanged.
func (s *session) StructuredTranscript() fe.StructuredTranscriptOptions {
	return s.structuredTranscript
}

// toastNode maps a fe.Toast to a native TSP toast node.
func toastNode(id string, t fe.Toast) tern.WireNode {
	text := strings.TrimSpace(stripANSI(t.Text))
	if text == "" && len(t.Lines) > 0 {
		parts := make([]string, 0, len(t.Lines))
		for _, line := range t.Lines {
			if s := strings.TrimSpace(stripANSI(line)); s != "" {
				parts = append(parts, s)
			}
		}
		text = strings.Join(parts, " ")
	}
	props := map[string]any{
		"text": text,
		"role": "pig.toast",
	}
	switch t.Level {
	case fe.ToastError:
		props["tone"] = string(ui.ToneError)
	case fe.ToastWarning:
		props["tone"] = string(ui.ToneWarning)
	default:
		props["tone"] = string(ui.ToneInfo)
	}
	if src := strings.TrimSpace(t.Source); src != "" {
		props["sub"] = src
	}
	if text == "" {
		props["hidden"] = true
	}
	return tern.WireNode{ID: id, K: tern.KindToast, P: props}
}

// assistantTurnNode maps a fe.AssistantTurn to a col[pig.assistant] holding
// its ordered Thinking/Markdown parts, optional terminal error notice, and
// optional per-turn usage footer.
func (s *session) assistantTurnNode(id string, turn fe.AssistantTurn) tern.WireNode {
	children := make([]tern.WireNode, 0, len(turn.Parts)+2)
	for i, part := range turn.Parts {
		pid := part.ID
		if pid == "" {
			pid = fmt.Sprintf("%d", i)
		}
		childID := id + "." + pid
		switch {
		case part.Thinking != nil:
			children = append(children, thinkingNode(childID, *part.Thinking, s.ompRoles))
		case part.Markdown != nil:
			children = append(children, tern.WireNode{
				ID: childID,
				K:  tern.KindMd,
				P: map[string]any{
					"text":   part.Markdown.Text,
					"stream": part.Markdown.Streaming,
				},
			})
		}
	}
	if len(turn.TerminalError) > 0 {
		errText := strings.TrimSpace(stripANSI(strings.Join(turn.TerminalError, "\n")))
		if errText != "" {
			children = append(children, tern.WireNode{
				ID: id + ".error",
				K:  tern.KindToast,
				P: map[string]any{
					"role": "pig.assistant.error",
					"tone": string(ui.ToneError),
					"text": errText,
				},
			})
		}
	}
	if turn.TurnUsage != nil && !turn.Streaming {
		u := turn.TurnUsage
		total := u.Input + u.CacheWrite + u.Output
		if total > 0 || u.Cost > 0 || u.Duration > 0 {
			rec := TurnUsageRecord{
				Input:      u.Input,
				Output:     u.Output,
				CacheRead:  u.CacheRead,
				CacheWrite: u.CacheWrite,
				Cost:       u.Cost,
				ElapsedMs:  u.Duration.Milliseconds(),
			}
			text, title := ompFormatTurnUsage(rec)
			children = append(children, tern.WireNode{
				ID: id + ".usage",
				K:  tern.KindText,
				P: map[string]any{
					"role":  "pig.turn.usage",
					"title": title,
					"spans": []any{map[string]any{"t": text, "s": "muted"}},
				},
			})
		}
	}
	if s.assistantTurnFooter != nil {
		if footerNode, ok := s.assistantTurnFooter(AssistantTurnContext{
			ID:        id,
			Turn:      turn,
			Footer:    s.footer,
			HasFooter: s.hasFooter,
		}); ok && footerNode.K != "" {
			if footerNode.ID == "" {
				footerNode.ID = id + ".footer"
			}
			children = append(children, footerNode)
		}
	}
	role := "pig.assistant"
	if s.ompRoles {
		role = "omp.assistant"
	}
	props := map[string]any{"role": role}
	if len(children) == 0 {
		props["hidden"] = true
	}
	return tern.WireNode{ID: id, K: tern.KindCol, P: props, C: children}
}

// formCardState tracks live user edits for an active inline fe.FormCard in
// RegionMain so Submit/Cancel actions resolve via Env.SubmitForm.
type formCardState struct {
	card   fe.FormCard
	values map[string]any
	notes  map[string]string
	custom bool
}

func newFormCardState(card fe.FormCard) *formCardState {
	st := &formCardState{
		card:   card,
		values: map[string]any{},
		notes:  map[string]string{},
	}
	for _, sec := range card.Sections {
		for _, f := range sec.Fields {
			if f.Default != nil {
				st.values[f.ID] = f.Default
			}
		}
	}
	return st
}

// formCardNode maps a fe.FormCard to a native TSP card[pig.form] with
// interactive controls whose events resolve through Env.SubmitForm.
func (s *session) formCardNode(id string, card fe.FormCard) tern.WireNode {
	if s.forms == nil {
		s.forms = map[string]*formCardState{}
	}
	st, ok := s.forms[id]
	if !ok || st.card.FormID != card.FormID {
		st = newFormCardState(card)
		s.forms[id] = st
	} else {
		st.card = card
	}

	if s.formCardRenderer != nil && s.formCardRenderer.Build != nil {
		ctx := s.formCardContextLocked(id, st)
		if custom, ok := s.formCardRenderer.Build(ctx); ok && custom.K != "" {
			st.custom = true
			if custom.ID == "" {
				custom.ID = id
			}
			return custom
		}
	}
	st.custom = false

	var children []tern.WireNode
	for si, sec := range card.Sections {
		secID := id + ".s" + fmt.Sprintf("%d", si)
		if sec.Title != "" {
			children = append(children, tern.WireNode{
				ID: secID + ".title",
				K:  tern.KindText,
				P:  map[string]any{"spans": []any{map[string]any{"t": sec.Title, "s": "strong"}}},
			})
		}
		if sec.Description != "" {
			children = append(children, tern.WireNode{
				ID: secID + ".desc",
				K:  tern.KindText,
				P:  map[string]any{"spans": []any{map[string]any{"t": sec.Description, "s": "muted"}}},
			})
		}
		for _, f := range sec.Fields {
			children = append(children, formFieldWireNode(id, f, st.values[f.ID]))
		}
	}

	submitLabel := strings.TrimSpace(card.SubmitText)
	if submitLabel == "" {
		submitLabel = "Submit"
	}
	children = append(children, tern.WireNode{
		ID: id + ".actions",
		K:  tern.KindRow,
		P:  map[string]any{"gap": "sm", "align": "center"},
		C: []tern.WireNode{
			{
				ID: id + ".cancel",
				K:  tern.KindButton,
				P: map[string]any{
					"text":    "Cancel",
					"variant": string(ui.ButtonQuiet),
					"actions": map[string]any{"click": "form.cancel"},
				},
			},
			{
				ID: id + ".submit",
				K:  tern.KindButton,
				P: map[string]any{
					"text":    submitLabel,
					"variant": string(ui.ButtonPrimary),
					"actions": map[string]any{"click": "form.submit"},
				},
			},
		},
	})

	props := map[string]any{
		"role": "pig.form",
	}
	if card.Title != "" {
		props["head"] = card.Title
	}
	return tern.WireNode{ID: id, K: tern.KindCard, P: props, C: children}
}

func formFieldWireNode(cardID string, f fe.FormField, cur any) tern.WireNode {
	fieldID := cardID + ".f." + f.ID
	ctrlID := fieldID + ".ctrl"
	var ctrl tern.WireNode
	switch f.Kind {
	case "radio":
		opts := make([]tern.WireNode, 0, len(f.Options))
		curStr, _ := cur.(string)
		for oi, opt := range f.Options {
			label := opt.Label
			if label == "" {
				label = opt.Value
			}
			opts = append(opts, tern.WireNode{
				ID: fmt.Sprintf("%s.o.%d", ctrlID, oi),
				K:  tern.KindEl,
				P: map[string]any{
					"tag":     "input",
					"type":    "radio",
					"name":    f.ID,
					"value":   opt.Value,
					"checked": curStr == opt.Value,
					"aria":    label,
				},
			})
		}
		ctrl = tern.WireNode{ID: ctrlID, K: tern.KindCol, P: map[string]any{"gap": "xs"}, C: opts}
	case "checkbox":
		if len(f.Options) == 0 {
			checked, _ := cur.(bool)
			ctrl = tern.WireNode{
				ID: ctrlID,
				K:  tern.KindSwitch,
				P: map[string]any{
					"on":    checked,
					"label": f.Label,
				},
			}
		} else {
			selected := map[string]bool{}
			switch v := cur.(type) {
			case []string:
				for _, s := range v {
					selected[s] = true
				}
			case []any:
				for _, item := range v {
					if s, ok := item.(string); ok {
						selected[s] = true
					}
				}
			}
			opts := make([]tern.WireNode, 0, len(f.Options))
			for oi, opt := range f.Options {
				label := opt.Label
				if label == "" {
					label = opt.Value
				}
				opts = append(opts, tern.WireNode{
					ID: fmt.Sprintf("%s.o.%d", ctrlID, oi),
					K:  tern.KindEl,
					P: map[string]any{
						"tag":     "input",
						"type":    "checkbox",
						"name":    f.ID,
						"value":   opt.Value,
						"checked": selected[opt.Value],
						"aria":    label,
					},
				})
			}
			ctrl = tern.WireNode{ID: ctrlID, K: tern.KindCol, P: map[string]any{"gap": "xs"}, C: opts}
		}
	case "select":
		opts := make([]any, 0, len(f.Options))
		for _, opt := range f.Options {
			m := map[string]any{"value": opt.Value}
			if opt.Label != "" {
				m["label"] = opt.Label
			}
			if opt.Description != "" {
				m["detail"] = opt.Description
			}
			opts = append(opts, m)
		}
		p := map[string]any{"options": opts}
		if s, ok := cur.(string); ok && s != "" {
			p["value"] = s
		}
		if f.Placeholder != "" {
			p["placeholder"] = f.Placeholder
		}
		ctrl = tern.WireNode{ID: ctrlID, K: tern.KindSelect, P: p}
	case "url":
		label := f.Label
		if label == "" {
			label = f.URL
		}
		p := map[string]any{"text": label}
		if f.URL != "" {
			p["href"] = f.URL
			p["actions"] = map[string]any{"click": "open"}
		}
		ctrl = tern.WireNode{ID: ctrlID, K: tern.KindText, P: p}
	case "textarea":
		p := map[string]any{}
		if s, ok := cur.(string); ok && s != "" {
			p["text"] = s
		}
		if f.Placeholder != "" {
			p["placeholder"] = f.Placeholder
		}
		ctrl = tern.WireNode{ID: ctrlID, K: tern.KindEditor, P: p}
	default: // "text", "number", etc.
		p := map[string]any{}
		if cur != nil {
			p["text"] = fmt.Sprint(cur)
		}
		if f.Placeholder != "" {
			p["placeholder"] = f.Placeholder
		}
		ctrl = tern.WireNode{ID: ctrlID, K: tern.KindInput, P: p}
	}

	fieldProps := map[string]any{"label": f.Label}
	if f.Description != "" {
		fieldProps["hint"] = f.Description
	}
	if f.Required {
		fieldProps["required"] = true
	}
	return tern.WireNode{ID: fieldID, K: tern.KindField, P: fieldProps, C: []tern.WireNode{ctrl}}
}

// formCardContextLocked builds a FormCardContext for cardID while s.mu is held.
func (s *session) formCardContextLocked(cardID string, st *formCardState) FormCardContext {
	formID := st.card.FormID
	return FormCardContext{
		ID:     cardID,
		Card:   st.card,
		Values: maps.Clone(st.values),
		Notes:  maps.Clone(st.notes),
		Submit: func(submitted bool, values map[string]any, notes map[string]string) {
			s.submitFormCard(cardID, formID, submitted, values, notes)
		},
		Refresh: func() {
			s.refreshFormCard(cardID)
		},
	}
}

// submitFormCard forwards a form resolution through Env.SubmitForm if the
// session is still active. Safe to call from any goroutine.
func (s *session) submitFormCard(cardID, formID string, submitted bool, values map[string]any, notes map[string]string) {
	s.mu.Lock()
	closed := s.closed || s.fellBack
	submitFn := s.env.SubmitForm
	if formID == "" {
		if st := s.forms[cardID]; st != nil {
			formID = st.card.FormID
		}
	}
	s.mu.Unlock()
	if closed || submitFn == nil || formID == "" {
		return
	}
	submitFn(fe.FormSubmit{
		FormID:    formID,
		Submitted: submitted,
		Values:    maps.Clone(values),
		Notes:     maps.Clone(notes),
	})
}

// refreshFormCard re-renders an active inline FormCard in place in RegionMain.
// Safe to call from any goroutine.
func (s *session) refreshFormCard(cardID string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed || s.fellBack {
		return
	}
	pigID, ok := strings.CutPrefix(cardID, "n.")
	if !ok {
		return
	}
	e := s.sent[pigID]
	if e == nil || e.gone {
		return
	}
	card, ok := e.node.(fe.FormCard)
	if !ok {
		return
	}
	idx := -1
	for i, oid := range s.order {
		if oid == e.id {
			idx = i
			break
		}
	}
	before := ""
	if idx >= 0 {
		before = s.liveFrom(idx + 1)
	}
	s.queue(tern.OpDel(e.id), tern.OpAdd("main", before, s.formCardNode(e.id, card)))
	_ = s.flushLocked()
}

// findFormCardLocked returns the active form card whose TSP ID equals nodeID
// or is a dot-delimited prefix of nodeID.
func (s *session) findFormCardLocked(nodeID string) (string, *formCardState) {
	for cid, st := range s.forms {
		if nodeID == cid || strings.HasPrefix(nodeID, cid+".") {
			return cid, st
		}
	}
	return "", nil
}

// handleFormEvent handles Action, Change, and Edit events targeting an active
// inline FormCard in main, forwarding submit/cancel to Env.SubmitForm and
// routing custom-rendered card events to FormCardRenderer handlers.
func (s *session) handleFormEvent(in tern.Input) bool {
	switch ev := in.(type) {
	case *tern.Action:
		if ev.SF != surfaceID {
			return false
		}
		if ev.Act == "form.submit" || ev.Act == "form.cancel" {
			cardID := strings.TrimSuffix(ev.ID, ".submit")
			cardID = strings.TrimSuffix(cardID, ".cancel")
			s.mu.Lock()
			st := s.forms[cardID]
			if st == nil {
				cardID, st = s.findFormCardLocked(ev.ID)
			}
			submitFn := s.env.SubmitForm
			var formID string
			var vals map[string]any
			var notes map[string]string
			if st != nil {
				formID = st.card.FormID
				vals = maps.Clone(st.values)
				if len(ev.Values) > 0 {
					if vals == nil {
						vals = map[string]any{}
					}
					maps.Copy(vals, ev.Values)
				}
				notes = maps.Clone(st.notes)
			}
			closed := s.closed || s.fellBack
			s.mu.Unlock()
			if st == nil || closed || submitFn == nil {
				return st != nil
			}
			submitFn(fe.FormSubmit{
				FormID:    formID,
				Submitted: ev.Act == "form.submit",
				Values:    vals,
				Notes:     notes,
			})
			return true
		}
		s.mu.Lock()
		var onAction func(FormCardContext, *tern.Action)
		var ctx FormCardContext
		if s.formCardRenderer != nil && s.formCardRenderer.OnAction != nil {
			if cardID, st := s.findFormCardLocked(ev.ID); st != nil && st.custom {
				onAction = s.formCardRenderer.OnAction
				ctx = s.formCardContextLocked(cardID, st)
			}
		}
		closed := s.closed || s.fellBack
		s.mu.Unlock()
		if onAction == nil || closed {
			return false
		}
		onAction(ctx, ev)
		return true

	case *tern.Change:
		if ev.SF != surfaceID {
			return false
		}
		if cardID, fieldID, ok := parseFormFieldID(ev.ID); ok {
			s.mu.Lock()
			st := s.forms[cardID]
			if st != nil {
				if len(ev.Values) > 0 {
					maps.Copy(st.values, ev.Values)
				} else if ev.Name != "" {
					st.values[ev.Name] = ev.Value
				} else if ev.Value != nil {
					st.values[fieldID] = ev.Value
				}
			}
			s.mu.Unlock()
			if st != nil {
				return true
			}
		}
		s.mu.Lock()
		var onChange func(FormCardContext, *tern.Change)
		var ctx FormCardContext
		if s.formCardRenderer != nil && s.formCardRenderer.OnChange != nil {
			if cardID, st := s.findFormCardLocked(ev.ID); st != nil && st.custom {
				onChange = s.formCardRenderer.OnChange
				ctx = s.formCardContextLocked(cardID, st)
			}
		}
		closed := s.closed || s.fellBack
		s.mu.Unlock()
		if onChange == nil || closed {
			return false
		}
		onChange(ctx, ev)
		return true

	case *tern.Edit:
		if ev.SF != surfaceID {
			return false
		}
		if cardID, fieldID, ok := parseFormFieldID(ev.ID); ok {
			s.mu.Lock()
			st := s.forms[cardID]
			if st != nil {
				cur, _ := st.values[fieldID].(string)
				next := applyUTF16Edit(cur, ev.From, ev.To, ev.Text)
				st.values[fieldID] = next
				s.queue(tern.OpText(ev.ID, "replace", next))
				_ = s.flushLocked()
				s.mu.Unlock()
				return true
			}
			s.mu.Unlock()
		}
		s.mu.Lock()
		var onEdit func(FormCardContext, *tern.Edit)
		var ctx FormCardContext
		if s.formCardRenderer != nil && s.formCardRenderer.OnEdit != nil {
			if cardID, st := s.findFormCardLocked(ev.ID); st != nil && st.custom {
				onEdit = s.formCardRenderer.OnEdit
				ctx = s.formCardContextLocked(cardID, st)
			}
		}
		closed := s.closed || s.fellBack
		s.mu.Unlock()
		if onEdit == nil || closed {
			return false
		}
		onEdit(ctx, ev)
		return true
	}
	return false
}

// parseFormFieldID splits "<cardID>.f.<fieldID>.ctrl..." into (cardID, fieldID).
func parseFormFieldID(id string) (cardID, fieldID string, ok bool) {
	before, after, found := strings.Cut(id, ".f.")
	if !found {
		return "", "", false
	}
	field, _, found := strings.Cut(after, ".ctrl")
	if !found || field == "" {
		return "", "", false
	}
	return before, field, true
}

// sameAutocomplete reports whether two fe.Autocomplete popups are equal.
func sameAutocomplete(a, b *fe.Autocomplete) bool {
	if a == nil || b == nil {
		return a == b
	}
	if a.Selected != b.Selected || a.Total != b.Total || a.FirstVisible != b.FirstVisible ||
		a.MaxVisible != b.MaxVisible || a.Prefix != b.Prefix || a.Kind != b.Kind ||
		len(a.Items) != len(b.Items) {
		return false
	}
	for i := range a.Items {
		if a.Items[i] != b.Items[i] {
			return false
		}
	}
	return true
}

// nativeAutocompleteOverlay renders PiG's structured Editor.Autocomplete as a
// caret-anchored overlay list in Tern's layer region (non-omp mode).
func (s *session) nativeAutocompleteOverlay(ac *fe.Autocomplete) tern.Node {
	const listID = "layer.complete.list"
	seen := make(map[string]int, len(ac.Items))
	keys := make([]string, len(ac.Items))
	for i, it := range ac.Items {
		base := it.Value
		if base == "" {
			base = it.Label
		}
		if base == "" {
			base = fmt.Sprintf("i%d", i)
		}
		if n := seen[base]; n > 0 {
			keys[i] = fmt.Sprintf("%s#%d", base, n)
		} else {
			keys[i] = base
		}
		seen[base]++
	}
	items := make([]tern.Element, 0, len(ac.Items))
	itemByID := make(map[string]fe.AutocompleteItem, len(ac.Items))
	selectedID := ""
	for i, it := range ac.Items {
		key := keys[i]
		fullID := listID + "." + key
		itemByID[fullID] = it
		if i == ac.Selected {
			selectedID = fullID
		}
		label := it.Label
		if label == "" {
			label = it.Value
		}
		el := ui.Item{
			Common: ui.Common{Key: key},
			Label:  ui.T(label),
		}
		if it.Description != "" {
			el.Detail = ui.Spans(ui.Span{T: it.Description, S: "muted"})
		}
		items = append(items, el)
	}
	maxLines := ac.MaxVisible
	if maxLines <= 0 {
		maxLines = max(len(ac.Items), 10)
	}
	listNode := ui.List{
		CommonWithoutMax: ui.CommonWithoutMax{Key: "list"},
		Selected:         selectedID,
		Empty:            ui.T("No items"),
		Max:              ui.MaxLines(maxLines),
		Children:         items,
	}.Node()
	prefix := ac.Prefix
	listNode.Handlers = tern.Handlers{
		OnSelect: func(ev *tern.Select) {
			if it, ok := itemByID[ev.Item]; ok {
				s.acceptNativeAutocomplete(prefix, it)
			}
		},
		OnActivate: func(ev *tern.Activate) {
			if it, ok := itemByID[ev.Item]; ok {
				s.acceptNativeAutocomplete(prefix, it)
			}
		},
	}
	return buildNode(ui.Overlay{
		Common: ui.Common{
			Key:  "complete",
			Role: "pig.autocomplete",
		},
		Anchor:   ui.AtCaret("dock.editor"),
		Children: []tern.Element{listNode},
	})
}

func (s *session) acceptNativeAutocomplete(prefix string, item fe.AutocompleteItem) {
	if item.Value == "" {
		return
	}
	s.mu.Lock()
	ok := s.hasEditor && !s.closed && !s.fellBack
	text := s.editor.Text
	cursor := s.editor.Cursor
	s.mu.Unlock()
	if !ok || s.env.Edit == nil {
		return
	}
	curLen := utf16Len(text)
	if cursor < 0 || cursor > curLen {
		cursor = curLen
	}
	from := cursor - utf16Len(prefix)
	if from < 0 {
		from = 0
	}
	s.env.Edit(fe.Edit{
		From:   from,
		To:     cursor,
		Text:   item.Value,
		Cursor: from + utf16Len(item.Value),
		Len:    curLen,
	})
}
