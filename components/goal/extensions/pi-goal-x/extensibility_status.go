package pi_goal_x

import (
	"sort"
	"strings"
)

// ported from goal-extensibility-status.ts: the /goal-status lines for profiles, hooks, verify, schedule and sinks.
func (c *core) extensibilityStatusLines() []string {
	cwd := c.h.Cwd()
	snapshot := loadSettingsSnapshot(cwd)
	lines := []string{}
	names := make([]string, 0, len(snapshot.value.profiles))
	for name := range snapshot.value.profiles {
		names = append(names, name)
	}
	sort.Strings(names)
	if snapshot.value.profile != "" || len(names) > 0 {
		source := "default"
		if r := snapshot.provenance["profile"]; r != nil {
			source = r.source
		}
		profile := snapshot.value.profile
		if profile == "" {
			profile = "(none)"
		}
		list := "no profiles"
		if len(names) > 0 {
			list = strings.Join(names, ", ")
		}
		lines = append(lines, "  profile: "+profile+" ("+source+"); "+list)
	}
	if commands, from, trusted, ok := settingsVerify(cwd); ok {
		state := "not trusted: confirm a goal or use /goal-settings"
		if trusted {
			state = "trusted"
		}
		lines = append(lines, "  verify: "+strings.Join(commands, ", ")+" ("+from+" settings, "+state+")")
	}
	var schedule []string
	if snapshot.value.schedule.hasQuietHours {
		source := "default"
		if r := snapshot.provenance["schedule.quietHours"]; r != nil {
			source = r.source
		}
		schedule = append(schedule, "quietHours "+snapshot.value.schedule.quietHours+" ("+source+")")
	}
	if snapshot.value.schedule.hasPauseAtBudget {
		source := "default"
		if r := snapshot.provenance["schedule.pauseAtBudgetPercent"]; r != nil {
			source = r.source
		}
		schedule = append(schedule, "pauseAtBudgetPercent "+jsNumber(snapshot.value.schedule.pauseAtBudgetPercent)+" ("+source+")")
	}
	if len(schedule) > 0 {
		lines = append(lines, "  schedule: "+strings.Join(schedule, ", "))
	}
	if c.outbound != nil && (len(snapshot.value.hooks) > 0 || snapshot.value.sinks.jsonl != "" || snapshot.value.sinks.webhook != "" || snapshot.value.sinks.markdown != "") {
		dropped, problems := c.outbound.status()
		if len(snapshot.value.hooks) > 0 {
			keys := make([]string, 0, len(snapshot.value.hooks))
			for k := range snapshot.value.hooks {
				keys = append(keys, k)
			}
			sort.Strings(keys)
			line := "  hooks: " + strings.Join(keys, ", ")
			if dropped > 0 {
				line += "; " + jsNumber(float64(dropped)) + " dropped while four were running"
			}
			lines = append(lines, line)
		}
		if snapshot.value.sinks.jsonl != "" || snapshot.value.sinks.webhook != "" || snapshot.value.sinks.markdown != "" {
			var keys []string
			if snapshot.value.sinks.jsonl != "" {
				keys = append(keys, "jsonl")
			}
			if snapshot.value.sinks.webhook != "" {
				keys = append(keys, "webhook")
			}
			if snapshot.value.sinks.markdown != "" {
				keys = append(keys, "markdown")
			}
			lines = append(lines, "  sinks: "+strings.Join(keys, ", "))
		}
		for _, where := range sortedKeys(problems) {
			lines = append(lines, "  problem "+where+": "+problems[where])
		}
	}
	return lines
}

func sortedKeys(m map[string]string) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}
