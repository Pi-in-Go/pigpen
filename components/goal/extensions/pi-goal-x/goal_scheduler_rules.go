package pi_goal_x

import (
	"strconv"
	"strings"
	"time"
)

// ported from goal-scheduler-rules.ts (v0.33-0.39): idle pacing, quiet hours and
// the small state predicates the scheduler uses.

func goalContentKey(goal *jsObject) string {
	if goal == nil {
		return ""
	}
	parts := []any{}
	for _, k := range []string{"objective", "sisyphus", "verificationContract", "taskList", "currentTaskId"} {
		if v, ok := goal.vals[k]; ok {
			parts = append(parts, v)
		} else {
			parts = append(parts, undef{})
		}
	}
	return marshalJSON(parts, "")
}

// nextIdlePacing is nextIdlePacing(previous, progressed, now): one immediate
// reasoning-only continuation, then 30s, 60s, 120s, 240s and 300s.
func nextIdlePacing(previous *jsObject, progressed bool, now int64) *jsObject {
	if progressed {
		return nil
	}
	runs := 1.0
	if previous != nil && previous.has("runs") {
		if n, ok := previous.num("runs"); ok && n >= 1 {
			runs = n + 1
		}
	}
	if runs > 6 {
		runs = 6
	}
	delay := 0.0
	if runs > 1 {
		delay = 30000 * float64(int64(1)<<uint(int(runs-2)))
		if delay > 300000 {
			delay = 300000
		}
	}
	out := newObject()
	out.set("runs", runs)
	out.set("nextAt", float64(now)+delay)
	return out
}

// quietDelayMs is quietDelay(rule, now): milliseconds until quiet hours end, 0 when not quiet.
func quietDelayMs(rule string, nowMs int64) int64 {
	if rule == "" {
		return 0
	}
	parts := strings.SplitN(rule, "-", 2)
	if len(parts) != 2 || len(parts[0]) < 5 || len(parts[1]) < 5 {
		return 0
	}
	parse := func(s string) int {
		h, _ := strconv.Atoi(s[0:2])
		m, _ := strconv.Atoi(s[3:5])
		return h*60 + m
	}
	from, to := parse(parts[0]), parse(parts[1])
	now := time.UnixMilli(nowMs).Local()
	at := now.Hour()*60 + now.Minute()
	if from == to {
		return 0
	}
	if from < to {
		if at < from || at >= to {
			return 0
		}
	} else if at < from && at >= to {
		return 0
	}
	end := time.Date(now.Year(), now.Month(), now.Day(), 0, to, 0, 0, now.Location())
	if !end.After(now) {
		end = end.AddDate(0, 0, 1)
	}
	return end.Sub(now).Milliseconds()
}

func idleDelayMs(sch *jsObject, now int64) int64 {
	if sch == nil {
		return 0
	}
	phase, _ := sch.str("phase")
	dec := sch.obj("decision")
	kind, purpose := "", ""
	if dec != nil && sch.has("decision") {
		kind, _ = dec.str("kind")
		purpose, _ = dec.str("purpose")
	}
	if phase != "ready" || kind != "ready" || purpose != "ready" {
		return 0
	}
	idle := sch.obj("idle")
	if idle == nil || !sch.has("idle") {
		return 0
	}
	nextAt, ok := idle.num("nextAt")
	if !ok {
		return 0
	}
	d := int64(nextAt) - now
	if d < 0 {
		return 0
	}
	return d
}

func isRepairReadyState(sch *jsObject) bool {
	if sch == nil {
		return false
	}
	phase, _ := sch.str("phase")
	dec := sch.obj("decision")
	if phase != "ready" || dec == nil || !sch.has("decision") {
		return false
	}
	kind, _ := dec.str("kind")
	purpose, _ := dec.str("purpose")
	return kind == "ready" && purpose == "repair"
}
