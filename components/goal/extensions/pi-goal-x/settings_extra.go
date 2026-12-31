package pi_goal_x

import (
	"math"
	"regexp"
	"strconv"
	"strings"
)

// Extended settings (pi-goal-x 0.37-0.39): dashboard look, texts, instructions,
// module, hooks, verify, profiles, schedule and sinks. Parsing mirrors
// settings/extras.ts and the schema parser; diagnostics never throw.

var (
	ledgerEventTypes = []string{
		"goal_created", "goal_focused", "goal_unfocused", "goal_paused", "goal_resumed", "goal_tweaked",
		"auditor_toggled", "completion_requested", "audit_started", "audit_result", "audit_skipped",
		"goal_completed", "goal_archived", "goal_archive_failed", "goal_aborted", "task_list_set",
		"task_complete", "task_skipped", "task_reopened", "task_started", "goal_budget_changed",
		"goal_budget_limited", "goal_budget_warning", "goal_cache_warning", "goal_stalled", "goal_blocked",
		"oracle_started", "oracle_result", "oracle_failed", "oracle_followup_attempted",
	}
	ledgerEventTypeSet = func() map[string]bool {
		m := make(map[string]bool, len(ledgerEventTypes))
		for _, t := range ledgerEventTypes {
			m[t] = true
		}
		return m
	}()

	profileKeys = map[string]bool{
		"provider": true, "model": true, "thinkingLevel": true, "disabled": true,
		"auditorTimeoutMinutes": true, "auditorMaxToolCalls": true, "auditorProjectResources": true,
		"oracle": true, "maxIdleTurns": true, "maxGoalMinutes": true, "maxAutonomousRuns": true,
		"stallTimeoutMinutes": true, "schedule": true, "instructions": true, "verify": true,
		"dashboard": true, "draftStyle": true, "idleContinuationBackoff": true,
		"strictExecutionContract": true, "objectiveMaxChars": true,
	}

	dashboardRowKeys = []string{"status", "budget", "scheduling", "tasks", "current", "verify", "stop", "file", "footer"}
	dashboardRowSet  = stringSet(dashboardRowKeys)

	lookEnums = map[string][]string{
		"style": {"panel", "box", "plain"},
		"pill":  {"filled", "text", "brackets"},
		"bar":   {"slim", "blocks", "ascii"},
	}
	lookColors  = []string{"accent", "success", "error", "warning", "dim", "muted", "text", "mdHeading", "panel", "band", "edge"}
	lookMarkers = []string{"current", "done", "skipped", "pending"}

	lookColorRE  = regexp.MustCompile(`^(#[0-9a-fA-F]{6}|none|[A-Za-z][A-Za-z0-9]{0,23})$`)
	profileNameRE = regexp.MustCompile(`^[a-z0-9-]{1,32}$`)
	quietHoursRE  = regexp.MustCompile(`^([01][0-9]|2[0-3]):[0-5][0-9]-([01][0-9]|2[0-3]):[0-5][0-9]$`)
	webhookURLRE  = regexp.MustCompile(`^https?://\S+$`)
)

func stringSet(items []string) map[string]bool {
	m := make(map[string]bool, len(items))
	for _, s := range items {
		m[s] = true
	}
	return m
}

func jsUnicodeLen(s string) int {
	n := 0
	for _, r := range s {
		if r > 0xffff {
			n += 2
		} else {
			n++
		}
	}
	return n
}

func extraText(v any, max int) (string, bool) {
	s, ok := v.(string)
	if !ok || jsTrim(s) == "" || jsUnicodeLen(s) > max {
		return "", false
	}
	return jsTrim(s), true
}

type settingsFail func(code, message, path string)

// parseExtraSettings handles module, hooks, verify, profiles, profile, schedule and sinks.
func parseExtraSettings(layer *jsObject, key string, value any, scope settingsScope, fail settingsFail, file string) {
	bad := func(message string, path ...string) {
		p := key
		if len(path) > 0 {
			p = path[0]
		}
		fail("invalid_value", message, p)
	}
	if scope != settingsScopeGlobal && (key == "module" || key == "hooks" || key == "sinks") {
		bad(key+" runs code or sends data, so it is only read from the global settings file")
		return
	}
	switch key {
	case "module":
		var list []any
		if arr, ok := value.([]any); ok {
			list = arr
		} else {
			list = []any{value}
		}
		if len(list) < 1 || len(list) > 8 {
			bad("module must be a file path or a list of up to 8")
			return
		}
		paths := make([]any, 0, len(list))
		for _, item := range list {
			t, ok := extraText(item, 1000)
			if !ok {
				bad("module must be a file path or a list of up to 8")
				return
			}
			paths = append(paths, t)
		}
		if _, isArr := value.([]any); isArr {
			layer.set("module", paths)
		} else {
			layer.set("module", paths[0])
		}
	case "verify":
		arr, ok := value.([]any)
		if !ok || len(arr) < 1 || len(arr) > 10 {
			bad("verify must be 1 to 10 commands, each on one line")
			return
		}
		cmds := make([]any, 0, len(arr))
		for _, item := range arr {
			t, ok := extraText(item, 500)
			if !ok || strings.ContainsAny(t, "\r\n") {
				bad("verify must be 1 to 10 commands, each on one line")
				return
			}
			cmds = append(cmds, t)
		}
		layer.set("verify", cmds)
	case "profile":
		name, ok := extraText(value, 32)
		if !ok {
			bad("profile must be a profile name")
			return
		}
		layer.set("profile", name)
	default:
		rec, ok := plainObject(value)
		if !ok {
			bad(key + " must be an object")
			return
		}
		entries := rec.order()
		if key == "profiles" && len(entries) > 20 {
			bad("at most 20 profiles")
			return
		}
		out := newObject()
		for _, name := range entries {
			v := rec.vals[name]
			path := key + "." + name
			switch key {
			case "hooks":
				if !ledgerEventTypeSet[name] {
					fail("unknown_key", "unknown hooks key: "+name, path)
					continue
				}
				if _, ok := extraText(v, 1000); !ok {
					bad(path+" must be a command", path)
					continue
				}
				out.set(name, jsTrim(mustString(v)))
			case "sinks":
				if name != "jsonl" && name != "webhook" && name != "markdown" {
					fail("unknown_key", "unknown sinks key: "+name, path)
					continue
				}
				t, ok := extraText(v, 1000)
				if !ok || (name == "webhook" && !webhookURLRE.MatchString(t)) {
					bad(path+" must be a path (an http or https URL for webhook)", path)
					continue
				}
				out.set(name, t)
			case "schedule":
				switch name {
				case "quietHours":
					t, ok := extraText(v, 1000)
					if !ok || !quietHoursRE.MatchString(t) || t[:5] == t[6:] {
						bad(path+` must look like "22:00-07:00"`, path)
						continue
					}
					out.set(name, t)
				case "pauseAtBudgetPercent":
					n, ok := asNonNegativeInt(v)
					if !ok || settingsIsInteger(n) == false || n < 1 || n > 99 {
						bad(path+" must be a whole number from 1 to 99", path)
						continue
					}
					out.set(name, n)
				default:
					fail("unknown_key", "unknown schedule key: "+name, path)
				}
			case "profiles":
				if !profileNameRE.MatchString(name) {
					bad(path+" needs a name of a-z, 0-9 and - (up to 32)", path)
					continue
				}
				sub, diags := parseSettingsLayer(v, scope, file)
				for _, d := range diags {
					p := path
					if d.settingPath != "" {
						p = path + "." + d.settingPath
					}
					fail(d.code, d.message, p)
				}
				for _, k := range sub.order() {
					if !profileKeys[k] {
						bad(k+" cannot be set in a profile", path+"."+k)
						settingsDelete(sub, k)
					}
				}
				out.set(name, sub)
			}
		}
		layer.set(key, out)
	}
}

func mustString(v any) string {
	s, _ := v.(string)
	return s
}

// parseDashboardSettings parses the dashboard object (mode, look keys, rows).
func parseDashboardSettings(value any, fail settingsFail) (*jsObject, bool) {
	rec, ok := plainObject(value)
	if !ok {
		fail("invalid_nested_key", "dashboard must be an object", "dashboard")
		return nil, false
	}
	out := newObject()
	for _, key := range rec.order() {
		v := rec.vals[key]
		path := "dashboard." + key
		bad := func(msg string) { fail("invalid_value", path+" "+msg, path) }
		if !stringSet([]string{"mode", "borders", "maxTaskRows", "hideCompleted", "rows", "style", "pill", "bar", "times", "spacing", "colors", "markers"})[key] {
			fail("unknown_key", "unknown dashboard key: "+key, path)
			continue
		}
		switch key {
		case "mode":
			s, _ := v.(string)
			if s == "full" || s == "line" {
				out.set(key, s)
			} else {
				bad(`must be "full" or "line"`)
			}
		case "maxTaskRows":
			n, ok := asNonNegativeInt(v)
			if !ok || n > 100 {
				bad("must be an integer from 0 to 100")
			} else {
				out.set(key, n)
			}
		case "rows":
			rowsRec, ok := plainObject(v)
			if !ok {
				bad("must be an object")
				continue
			}
			rows := newObject()
			for _, name := range rowsRec.order() {
				flag := rowsRec.vals[name]
				if !dashboardRowSet[name] {
					fail("unknown_key", "unknown dashboard row: "+name, path+"."+name)
				} else if b, ok := asBool(flag); !ok {
					fail("invalid_value", path+"."+name+" must be true or false", path+"."+name)
				} else {
					rows.set(name, b)
				}
			}
			out.set(key, rows)
		case "style", "pill", "bar":
			s, _ := v.(string)
			if inList(s, lookEnums[key]...) {
				out.set(key, s)
			} else {
				bad("must be one of: " + strings.Join(lookEnums[key], ", "))
			}
		case "colors", "markers":
			mapRec, ok := plainObject(v)
			if !ok {
				bad("must be an object")
				continue
			}
			names := lookColors
			if key == "markers" {
				names = lookMarkers
			}
			m := newObject()
			for _, name := range mapRec.order() {
				val := mapRec.vals[name]
				ok := false
				if s, isStr := val.(string); isStr {
					if key == "colors" {
						ok = lookColorRE.MatchString(s)
					} else {
						n := jsUnicodeLen(s)
						ok = n >= 1 && n <= 2 && !hasControlOrSpace(s)
					}
				}
				if !stringSet(names)[name] {
					bad(name + " is not one of: " + strings.Join(names, ", "))
				} else if !ok {
					if key == "colors" {
						bad(name + " must be a theme colour name or #rrggbb")
					} else {
						bad(name + " must be one or two characters")
					}
				} else {
					m.set(name, val)
				}
			}
			out.set(key, m)
		default:
			if b, ok := asBool(v); ok {
				out.set(key, b)
			} else {
				bad("must be true or false")
			}
		}
	}
	return out, true
}

func hasControlOrSpace(s string) bool {
	for _, r := range s {
		if r <= 0x20 || r == 0x7f || strings.ContainsRune("\u00a0\u2000\u2001\u2002\u2003\u2004\u2005\u2006\u2007\u2008\u2009\u200a\u2028\u2029\u202f\u205f\u3000\ufeff", r) {
			return true
		}
	}
	return false
}

func parseTextsAndInstructions(key string, value any, fail settingsFail) (*jsObject, bool) {
	rec, ok := plainObject(value)
	if !ok {
		fail("invalid_nested_key", key+" must be an object", key)
		return nil, false
	}
	out := newObject()
	isTexts := key == "texts"
	if isTexts && len(rec.order()) > 500 {
		fail("invalid_value", "texts may have at most 500 entries", key)
		return nil, false
	}
	for _, name := range rec.order() {
		v := rec.vals[name]
		path := key + "." + name
		bad := func(msg string) { fail("invalid_value", path+" "+msg, path) }
		if !isTexts && name != "goal" && name != "auditor" && name != "draft" {
			fail("unknown_key", "unknown instructions key: "+name, path)
			continue
		}
		text, ok := v.(string)
		if !ok {
			bad("must be text")
			continue
		}
		n := jsUnicodeLen(text)
		switch {
		case isTexts && (n > 500 || jsUnicodeLen(name) > 500):
			bad("must be at most 500 characters")
		case isTexts && hasControlChars(text):
			bad("must not contain line breaks or control characters")
		case !isTexts && n > 4000:
			bad("must be at most 4000 characters")
		case !isTexts && reservedInstructionRE.MatchString(text):
			bad("must not contain [PI GOAL markers or approval tags")
		case jsTrim(text) != "":
			if isTexts {
				out.set(name, text)
			} else {
				out.set(name, jsTrim(text))
			}
		}
	}
	return out, len(out.order()) > 0
}

var reservedInstructionRE = regexp.MustCompile(`(?i)\[PI GOAL|</?(?:dis)?approved/?>`)

func hasControlChars(s string) bool {
	for _, r := range s {
		if r < 32 || r == 127 {
			return true
		}
	}
	return false
}

func intFromFloat(f float64) int { return int(math.Trunc(f)) }

func parseNonNegIntValue(v any) (float64, bool) {
	if n, ok := asNonNegativeInt(v); ok {
		return n, true
	}
	if s, ok := v.(string); ok {
		if n, err := strconv.Atoi(strings.TrimSpace(s)); err == nil && n >= 0 {
			return float64(n), true
		}
	}
	return 0, false
}
