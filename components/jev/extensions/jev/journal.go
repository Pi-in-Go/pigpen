package jev

import (
	"encoding/json"
	"fmt"
	"math"
	"time"

	sdk "github.com/Pi-in-Go/PiG/extensions/sdk"
)

// The verdict journal: what the extension already decided, kept in the session
// so /jev last, /jev output and /jev log survive a reload, a resume or a fork.
// A record is a pi custom entry ("jev") that never enters the LLM context and
// costs no Jev request; every read is defensive because session files are
// hand-editable.
const (
	journalType = "jev"
	journalCap  = 100
	journalTail = 10
)

type journalRecord struct {
	Kind            string   `json:"kind"`
	At              int64    `json:"at"`
	Tool            string   `json:"tool"`
	Summary         string   `json:"summary,omitempty"`
	Answers         string   `json:"answers,omitempty"`
	Notice          string   `json:"notice,omitempty"`
	LeaksSecret     float64  `json:"leaksSecret,omitempty"`
	FailureClass    *string  `json:"failureClass,omitempty"`
	ClassConfidence *float64 `json:"classConfidence,omitempty"`
}

func (r journalRecord) MarshalJSON() ([]byte, error) {
	if r.Kind == "gate" {
		type gateJSON struct {
			Kind    string `json:"kind"`
			At      int64  `json:"at"`
			Tool    string `json:"tool"`
			Summary string `json:"summary"`
			Answers string `json:"answers"`
		}
		return json.Marshal(gateJSON{r.Kind, r.At, r.Tool, r.Summary, r.Answers})
	}
	type outputJSON struct {
		Kind            string   `json:"kind"`
		At              int64    `json:"at"`
		Tool            string   `json:"tool"`
		Notice          string   `json:"notice"`
		LeaksSecret     float64  `json:"leaksSecret"`
		FailureClass    *string  `json:"failureClass,omitempty"`
		ClassConfidence *float64 `json:"classConfidence,omitempty"`
	}
	return json.Marshal(outputJSON{r.Kind, r.At, r.Tool, r.Notice, r.LeaksSecret, r.FailureClass, r.ClassConfidence})
}

func gateRecord(tool string, v gateVerdict, at int64) journalRecord {
	return journalRecord{Kind: "gate", At: at, Tool: tool, Summary: v.summary(), Answers: describeAnswers(v.Resp, gateQuestions)}
}

// outputRecord renders a verdict as the journal stores it. Clean output carries
// notice "none" in memory so /jev output stays truthful, but only leak/advice
// records are written to the session.
func outputRecord(tool string, v outputVerdict, at int64) journalRecord {
	notice := "none"
	if v.Kind == "leak" || v.Kind == "advice" {
		notice = v.Kind
	}
	rec := journalRecord{Kind: "output", At: at, Tool: tool, Notice: notice, LeaksSecret: v.LeaksSecret}
	if v.FailureClass != "" {
		fc := v.FailureClass
		rec.FailureClass = &fc
	}
	if v.HasClass {
		cc := v.ClassConfidence
		rec.ClassConfidence = &cc
	}
	return rec
}

func describeRecord(rec journalRecord) string {
	if rec.Kind == "gate" {
		return fmt.Sprintf("%s - %s | %s", rec.Tool, rec.Summary, rec.Answers)
	}
	class := "none"
	if rec.FailureClass != nil && *rec.FailureClass != "" {
		class = *rec.FailureClass
	}
	conf := "n/a"
	if rec.ClassConfidence != nil {
		conf = toFixed2(*rec.ClassConfidence)
	}
	return fmt.Sprintf("%s - %s | leak %s | class %s at %s", rec.Tool, rec.Notice, toFixed2(rec.LeaksSecret), class, conf)
}

func recordClock(rec journalRecord) string {
	return time.UnixMilli(rec.At).Format("15:04:05")
}

func capped(records []journalRecord) []journalRecord {
	if len(records) > journalCap {
		return records[len(records)-journalCap:]
	}
	return records
}

func newest(records []journalRecord, kind string) *journalRecord {
	for i := len(records) - 1; i >= 0; i-- {
		if records[i].Kind == kind {
			rec := records[i]
			return &rec
		}
	}
	return nil
}

// writeRecord persists one record. Fail open: a session that cannot be written
// to must not turn a reported flag into a failed tool call.
func writeRecord(ctx sdk.Context, rec journalRecord) {
	_ = ctx.AppendEntry(journalType, rec)
}

// readJournal rebuilds the journal from the session's entries, oldest first.
func readJournal(ctx sdk.Context) []journalRecord {
	entries, err := ctx.GetEntries()
	if err != nil {
		return nil
	}
	return recordsFromEntries(entries)
}

func recordsFromEntries(entries []json.RawMessage) []journalRecord {
	var records []journalRecord
	for _, raw := range entries {
		var entry struct {
			Type       string          `json:"type"`
			CustomType string          `json:"customType"`
			Data       json.RawMessage `json:"data"`
		}
		if err := json.Unmarshal(raw, &entry); err != nil {
			continue
		}
		if entry.Type != "custom" || entry.CustomType != journalType || len(entry.Data) == 0 {
			continue
		}
		if rec := parseRecord(entry.Data); rec != nil {
			records = append(records, *rec)
		}
	}
	return capped(records)
}

// parseRecord reads one hand-editable record, or nil when it cannot be trusted.
func parseRecord(raw json.RawMessage) *journalRecord {
	var value any
	if err := json.Unmarshal(raw, &value); err != nil {
		return nil
	}
	m, ok := value.(map[string]any)
	if !ok {
		return nil
	}
	at, ok := m["at"].(float64)
	if !ok || math.IsNaN(at) || math.IsInf(at, 0) {
		return nil
	}
	tool, ok := m["tool"].(string)
	if !ok || tool == "" {
		return nil
	}
	kind, _ := m["kind"].(string)
	rec := journalRecord{Kind: kind, At: int64(at), Tool: tool}
	switch kind {
	case "gate":
		summary, ok := m["summary"].(string)
		if !ok {
			return nil
		}
		rec.Summary = summary
		if answers, ok := m["answers"].(string); ok {
			rec.Answers = answers
		}
		return &rec
	case "output":
		notice, _ := m["notice"].(string)
		if notice != "leak" && notice != "advice" {
			return nil
		}
		leaks, ok := m["leaksSecret"].(float64)
		if !ok || math.IsNaN(leaks) || math.IsInf(leaks, 0) {
			return nil
		}
		rec.Notice, rec.LeaksSecret = notice, leaks
		if fc, ok := m["failureClass"].(string); ok {
			rec.FailureClass = &fc
		}
		if cc, ok := m["classConfidence"].(float64); ok && !math.IsNaN(cc) && !math.IsInf(cc, 0) {
			rec.ClassConfidence = &cc
		}
		return &rec
	}
	return nil
}
