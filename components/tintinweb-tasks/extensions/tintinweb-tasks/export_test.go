package tintinweb_tasks

import (
	"time"

	sdk "github.com/Pi-in-Go/PiG/extensions/sdk"
)

// SetRPCTimeouts shortens the spawn and stop RPC timeouts (30 s and 10 s in the original) for a test and
// returns the function that restores them. The original's tests advance fake timers instead.
func SetRPCTimeouts(spawn, stop time.Duration) func() {
	ps, pt := spawnTimeout, stopTimeout
	spawnTimeout, stopTimeout = spawn, stop
	return func() { spawnTimeout, stopTimeout = ps, pt }
}

// SetLateReplyWindow shortens the window a timed-out spawn keeps listening for a late reply (5 min in the
// original) for a test and returns the function that restores it.
func SetLateReplyWindow(d time.Duration) func() {
	prev := lateReplyWindow
	lateReplyWindow = d
	return func() { lateReplyWindow = prev }
}

// SetTicker replaces the widget's repeating spinner timer for a test and returns the function that restores the
// real timer. The returned stop function may be called more than once.
func SetTicker(f func(d time.Duration, fn func()) (stop func())) func() { return setTicker(f) }

// NewSettingsPanel builds the /tasks → Settings component over a config, as /tasks does when Settings is picked
// (project overrides are saved under cwd, global defaults read from agentDir).
func NewSettingsPanel(cfg map[string]any, cwd, agentDir string) interface {
	sdk.ViewComponent
	sdk.ViewEventHandler
} {
	a := &app{cfg: tasksConfig(cfg)}
	return a.newSettingsPanel(cwd, agentDir, sdk.UITheme{})
}
