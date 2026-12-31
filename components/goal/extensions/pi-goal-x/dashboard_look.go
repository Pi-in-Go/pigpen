package pi_goal_x

import (
	"fmt"
	"strconv"
	"strings"
)

// ported from widgets/dashboard-look.ts (0.39): dashboard look settings are
// display only; nothing here reaches the prompt or the tools.

type dashboardLook struct {
	style   string // box (default here), panel, plain
	pill    string // filled, text, brackets
	bar     string // blocks (default here), slim, ascii
	times   bool
	spacing bool
	markers map[string]string
	edge    bool
	// layout controls that are read by the renderers directly.
	mode         string // ""/full or line
	maxTaskRows  *float64
	hideCompleted bool
	hasLook      bool
}

var defaultDashboardLook = dashboardLook{
	style: "box", pill: "filled", bar: "blocks", times: true, spacing: true,
	markers: map[string]string{"current": "▸", "done": "✓", "skipped": "~", "pending": "·"},
}

func (d goalDashboardSettings) look() dashboardLook {
	l := defaultDashboardLook
	l.markers = make(map[string]string, len(defaultDashboardLook.markers)+len(d.markers))
	for k, v := range defaultDashboardLook.markers {
		l.markers[k] = v
	}
	has := false
	if d.style != "" {
		l.style, has = d.style, true
	}
	if d.borders != nil {
		has = true
		if !*d.borders {
			l.style = "plain"
		} else if d.style == "" {
			l.style = "box"
		}
	}
	if d.pill != "" {
		l.pill, has = d.pill, true
	}
	if d.bar != "" {
		l.bar, has = d.bar, true
	}
	if d.times != nil {
		l.times, has = *d.times, true
	}
	if d.spacing != nil {
		l.spacing, has = *d.spacing, true
	}
	if d.maxTaskRows != nil {
		v := *d.maxTaskRows
		l.maxTaskRows, has = &v, true
	}
	if d.hideCompleted != nil {
		l.hideCompleted, has = *d.hideCompleted, true
	}
	if d.mode != "" {
		l.mode, has = d.mode, true
	}
	if len(d.markers) > 0 {
		has = true
		for k, v := range d.markers {
			l.markers[k] = v
		}
	}
	if len(d.colors) > 0 {
		has = true
		l.edge = d.colors["edge"] != ""
	}
	l.hasLook = has
	return l
}

type lookTheme struct {
	base  goalTheme
	look  dashboardLook
	colors map[string]string
}

func (t lookTheme) fg(color, text string) string {
	if choice := t.colors[color]; choice != "" {
		if len(choice) == 7 && choice[0] == '#' {
			if n, err := strconv.ParseUint(choice[1:], 16, 32); err == nil {
				r, g, b := (n>>16)&255, (n>>8)&255, n&255
				return fmt.Sprintf("\x1b[38;2;%d;%d;%dm%s\x1b[39m", r, g, b, text)
			}
		} else if choice != "none" {
			return t.base.fg(choice, text)
		}
	}
	return t.base.fg(color, text)
}
func (t lookTheme) bold(text string) string { return t.base.bold(text) }
func (t lookTheme) lookOf() dashboardLook  { return t.look }
func (t lookTheme) colorsOf() map[string]string { return t.colors }

// lookThemeFor wraps the base theme when the dashboard settings ask for a look.
func lookThemeFor(base goalTheme, dash goalDashboardSettings) goalTheme {
	look := dash.look()
	if !look.hasLook {
		return base
	}
	return lookTheme{base: base, look: look, colors: dash.colors}
}

func dashboardLookOf(theme goalTheme) dashboardLook {
	if t, ok := theme.(lookTheme); ok {
		return t.look
	}
	return defaultDashboardLook
}

func dashboardMarkers(theme goalTheme) map[string]string { return dashboardLookOf(theme).markers }

func markerSym(theme goalTheme, kind, fallback string) string {
	if m := dashboardMarkers(theme)[kind]; m != "" {
		return m
	}
	return fallback
}

func formatTaskTime(seconds float64) string {
	total := int64(seconds)
	if total < 0 || !finiteNumber(seconds) {
		total = 0
	}
	if total < 60 {
		return strconv.FormatInt(total, 10) + "s"
	}
	if total < 3600 {
		return strconv.FormatInt(total/60, 10) + "m" + pad2(total%60) + "s"
	}
	if total < 86400 {
		return strconv.FormatInt(total/3600, 10) + "h" + pad2((total%3600)/60) + "m"
	}
	days := total / 86400
	if days > 99 {
		return "99d+"
	}
	return strconv.FormatInt(days, 10) + "d" + pad2((total%86400)/3600) + "h"
}

func pad2(n int64) string {
	if n < 10 {
		return "0" + strconv.FormatInt(n, 10)
	}
	return strconv.FormatInt(n, 10)
}

var _ = strings.TrimSpace
