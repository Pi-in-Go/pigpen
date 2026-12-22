// Package sessionmarkdownlog incrementally writes completed PiG session turns
// to an append-only Markdown file and provides /mdlog controls and on-demand
// snapshot exports.
//
// By default it is a zero-cost no-op: no session branch reads or file writes
// occur unless PIG_MD_LOG is configured or /mdlog enables logging.
package sessionmarkdownlog

import (
	"fmt"
	"os"
	"strings"
	"sync"
	"time"

	sdk "github.com/MichaelKinsy/PiG/extensions/sdk"
)

const envLogVar = "PIG_MD_LOG"

type envConfig struct {
	enabled bool
	useAuto bool
	rawPath string
}

func parseEnvConfig() envConfig {
	raw, ok := os.LookupEnv(envLogVar)
	if !ok {
		return envConfig{}
	}
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return envConfig{}
	}
	switch strings.ToLower(trimmed) {
	case "0", "false", "off":
		return envConfig{}
	case "1", "true", "on":
		return envConfig{enabled: true, useAuto: true}
	default:
		return envConfig{enabled: true, rawPath: trimmed}
	}
}

type mdLogger struct {
	mu             sync.Mutex
	enabled        bool
	userConfigured bool
	useAutoPath    bool
	rawPath        string
	resolvedPath   string

	sessionID     string
	writtenCount  int
	lastWrittenID string
	writtenIDs    map[string]struct{}
	headerWritten bool

	lastError  string
	lastWarned string
}

func newMDLogger() *mdLogger {
	cfg := parseEnvConfig()
	return &mdLogger{
		enabled:     cfg.enabled,
		useAutoPath: cfg.useAuto,
		rawPath:     cfg.rawPath,
		writtenIDs:  make(map[string]struct{}),
	}
}

// Extension returns the session-markdown-log extension.
func Extension() *sdk.Extension {
	l := newMDLogger()
	ext := sdk.New("session-markdown-log")

	ext.Command("mdlog", "Configure or export Markdown session log: /mdlog <path|on|off|status|export [path.md]>", l.handleCommand)

	ext.OnSessionStart(func(ctx sdk.Context, _ map[string]any) (any, error) {
		l.onSessionStart(ctx)
		return nil, nil
	})

	ext.OnEvent(sdk.EventTurnEnd, func(ctx sdk.Context, _ map[string]any) (any, error) {
		l.flushIncremental(ctx, false)
		return nil, nil
	})

	ext.OnEvent(sdk.EventAgentEnd, func(ctx sdk.Context, _ map[string]any) (any, error) {
		l.flushIncremental(ctx, false)
		return nil, nil
	})

	return ext
}

func (l *mdLogger) onSessionStart(ctx sdk.Context) {
	l.mu.Lock()
	defer l.mu.Unlock()

	l.sessionID = ""
	l.writtenCount = 0
	l.lastWrittenID = ""
	l.writtenIDs = make(map[string]struct{})
	l.headerWritten = false
	l.lastError = ""
	l.lastWarned = ""

	if !l.userConfigured {
		cfg := parseEnvConfig()
		l.enabled = cfg.enabled
		l.useAutoPath = cfg.useAuto
		l.rawPath = cfg.rawPath
		l.resolvedPath = ""
		if !l.enabled {
			return
		}
	} else if !l.enabled {
		return
	}

	if !l.useAutoPath && l.rawPath != "" {
		l.resolvedPath = resolveUserPath(l.rawPath, ctx.Cwd())
	} else {
		l.resolvedPath = ""
	}
}

func (l *mdLogger) isEnabled() bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.enabled
}

// ensurePathUnlocked resolves the active output path when enabled.
// It expects sessionID (if known) and cwd to be gathered outside l.mu.
func (l *mdLogger) ensurePathLocked(cwd, sessionID string) string {
	if l.resolvedPath != "" {
		return l.resolvedPath
	}
	if !l.useAutoPath && l.rawPath != "" {
		l.resolvedPath = resolveUserPath(l.rawPath, cwd)
		return l.resolvedPath
	}
	l.resolvedPath = defaultLogPath(cwd, sessionID)
	return l.resolvedPath
}

// flushIncremental appends any newly completed entries on the active branch.
// When createIfEmpty is true (explicit /mdlog on or /mdlog <path>), an empty
// log file with header is still created immediately.
func (l *mdLogger) flushIncremental(ctx sdk.Context, createIfEmpty bool) (path string, entriesWritten int, warnMsg string) {
	if !l.isEnabled() {
		return "", 0, ""
	}

	// Host/session reads happen outside l.mu.
	branch, err := ctx.GetBranch()
	if err != nil {
		warn := l.recordError(fmt.Sprintf("read session branch: %v", err))
		if warn != "" {
			ctx.Notify("session-markdown-log: "+warn, "warning")
		}
		return "", 0, warn
	}
	cwd := ctx.Cwd()
	model := ctx.Model()
	sessionID := l.cachedOrFetchSessionID(ctx)

	l.mu.Lock()
	if !l.enabled {
		l.mu.Unlock()
		return "", 0, ""
	}

	target := l.ensurePathLocked(cwd, sessionID)
	delta, needSeparator := l.nextDeltaLocked(branch)

	if len(delta) == 0 && (!createIfEmpty || l.headerWritten) {
		l.mu.Unlock()
		return target, 0, ""
	}

	body := renderEntries(delta)
	if len(delta) > 0 && body == "" && (!createIfEmpty || l.headerWritten) {
		// Entries had nothing renderable (e.g. metadata only); still advance cursor.
		l.advanceCursorLocked(branch, delta)
		l.mu.Unlock()
		return target, 0, ""
	}
	if needSeparator && l.headerWritten && body != "" {
		body = "---\n\n" + body
	}

	header := ""
	if !l.headerWritten {
		header = renderHeader(headerMeta{
			SessionID: sessionID,
			Model:     model,
			StartedAt: time.Now().UTC(),
		})
	}

	wroteHeader, writeErr := appendLog(target, header, body)
	if writeErr != nil {
		msg := writeErr.Error()
		l.lastError = msg
		if msg != l.lastWarned {
			l.lastWarned = msg
			warnMsg = msg
		}
		l.mu.Unlock()
		if warnMsg != "" {
			ctx.Notify("session-markdown-log: "+warnMsg, "warning")
		}
		return target, 0, warnMsg
	}

	if wroteHeader || header != "" {
		l.headerWritten = true
	}
	l.lastError = ""
	l.lastWarned = ""
	l.advanceCursorLocked(branch, delta)
	entriesWritten = len(delta)
	l.mu.Unlock()

	return target, entriesWritten, ""
}

func (l *mdLogger) cachedOrFetchSessionID(ctx sdk.Context) string {
	l.mu.Lock()
	cached := l.sessionID
	l.mu.Unlock()
	if cached != "" {
		return cached
	}
	id, err := ctx.GetSessionID()
	if err != nil || id == "" {
		return ""
	}
	l.mu.Lock()
	if l.sessionID == "" {
		l.sessionID = id
	}
	l.mu.Unlock()
	return id
}

func (l *mdLogger) recordError(msg string) string {
	l.mu.Lock()
	l.lastError = msg
	var warn string
	if msg != l.lastWarned {
		l.lastWarned = msg
		warn = msg
	}
	l.mu.Unlock()
	return warn
}

// nextDeltaLocked returns the slice of branch entries not yet logged.
// On the common append-only path this is O(1) slice indexing.
func (l *mdLogger) nextDeltaLocked(branch []sdk.BranchEntry) (delta []sdk.BranchEntry, branched bool) {
	n := len(branch)
	if n == 0 {
		return nil, false
	}

	// Fast path: branch is a strict extension of what we already wrote.
	if n >= l.writtenCount {
		if l.writtenCount == 0 {
			return branch, false
		}
		if l.lastWrittenID == "" && branch[l.writtenCount-1].ID == "" {
			return branch[l.writtenCount:], false
		}
		if l.lastWrittenID != "" && branch[l.writtenCount-1].ID == l.lastWrittenID {
			return branch[l.writtenCount:], false
		}
	}

	// Fallback (compaction, /tree navigation, or branch rewind):
	// find the latest entry whose ID we already wrote so earlier turns are not duplicated.
	if len(l.writtenIDs) > 0 {
		for i := n - 1; i >= 0; i-- {
			if branch[i].ID == "" {
				continue
			}
			if _, seen := l.writtenIDs[branch[i].ID]; seen {
				return branch[i+1:], false
			}
		}
	}

	// Completely disjoint branch (e.g. switched branch before any shared entry).
	return branch, l.headerWritten
}

func (l *mdLogger) advanceCursorLocked(branch, delta []sdk.BranchEntry) {
	l.writtenCount = len(branch)
	if len(branch) > 0 {
		l.lastWrittenID = branch[len(branch)-1].ID
	} else {
		l.lastWrittenID = ""
	}
	if l.writtenIDs == nil {
		l.writtenIDs = make(map[string]struct{})
	}
	for _, e := range delta {
		if e.ID != "" {
			l.writtenIDs[e.ID] = struct{}{}
		}
	}
}

func (l *mdLogger) handleCommand(ctx sdk.Context, args string) error {
	trimmed := strings.TrimSpace(args)
	if trimmed == "" || strings.EqualFold(trimmed, "status") {
		l.notifyStatus(ctx)
		return nil
	}

	lower := strings.ToLower(trimmed)
	switch {
	case lower == "off":
		l.mu.Lock()
		l.enabled = false
		l.userConfigured = true
		l.mu.Unlock()
		ctx.Notify("session-markdown-log: off", "info")
		return nil

	case lower == "on":
		l.mu.Lock()
		l.enabled = true
		l.userConfigured = true
		if l.resolvedPath == "" && l.rawPath == "" {
			l.useAutoPath = true
		}
		l.lastWarned = ""
		l.mu.Unlock()

		target, _, warnMsg := l.flushIncremental(ctx, true)
		if warnMsg == "" {
			ctx.Notify(fmt.Sprintf("session-markdown-log: on (%s)", target), "info")
		}
		return nil

	case lower == "export" || strings.HasPrefix(lower, "export ") || strings.HasPrefix(lower, "export\t"):
		exportArg := strings.TrimSpace(trimmed[len("export"):])
		l.handleExport(ctx, exportArg)
		return nil

	default:
		// Treat argument as output file path.
		cwd := ctx.Cwd()
		resolved := resolveUserPath(trimmed, cwd)
		l.mu.Lock()
		changed := resolved != l.resolvedPath
		l.enabled = true
		l.userConfigured = true
		l.useAutoPath = false
		l.rawPath = trimmed
		l.resolvedPath = resolved
		if changed {
			l.writtenCount = 0
			l.lastWrittenID = ""
			l.writtenIDs = make(map[string]struct{})
			l.headerWritten = false
		}
		l.lastError = ""
		l.lastWarned = ""
		l.mu.Unlock()

		target, _, warnMsg := l.flushIncremental(ctx, true)
		if warnMsg == "" {
			ctx.Notify(fmt.Sprintf("session-markdown-log: logging to %s", target), "info")
		}
		return nil
	}
}

func (l *mdLogger) handleExport(ctx sdk.Context, pathArg string) {
	branch, err := ctx.GetBranch()
	if err != nil {
		ctx.Notify(fmt.Sprintf("session-markdown-log: export failed: %v", err), "warning")
		return
	}

	cwd := ctx.Cwd()
	model := ctx.Model()
	sessionID := l.cachedOrFetchSessionID(ctx)

	var target string
	if pathArg != "" {
		target = resolveUserPath(pathArg, cwd)
	} else {
		l.mu.Lock()
		if l.resolvedPath != "" {
			target = l.resolvedPath
		} else if !l.useAutoPath && l.rawPath != "" {
			target = resolveUserPath(l.rawPath, cwd)
		} else {
			target = defaultLogPath(cwd, sessionID)
		}
		l.mu.Unlock()
	}

	var doc strings.Builder
	doc.WriteString(renderHeader(headerMeta{
		SessionID: sessionID,
		Model:     model,
		StartedAt: time.Now().UTC(),
	}))
	rendered := renderEntries(branch)
	if rendered == "" {
		doc.WriteString("*No session messages yet.*\n")
	} else {
		doc.WriteString(rendered)
	}

	if err := writeAtomicSnapshot(target, doc.String()); err != nil {
		ctx.Notify(fmt.Sprintf("session-markdown-log: export failed: %v", err), "warning")
		return
	}
	ctx.Notify(fmt.Sprintf("session-markdown-log: exported %d entries to %s", len(branch), target), "info")
}

func (l *mdLogger) notifyStatus(ctx sdk.Context) {
	cwd := ctx.Cwd()
	l.mu.Lock()
	enabled := l.enabled
	path := l.resolvedPath
	if path == "" && !l.useAutoPath && l.rawPath != "" {
		path = resolveUserPath(l.rawPath, cwd)
	}
	if path == "" && l.useAutoPath {
		path = "(auto: " + defaultLogPath(cwd, l.sessionID) + ")"
	}
	if path == "" {
		path = "(none)"
	}
	written := l.writtenCount
	lastErr := l.lastError
	l.mu.Unlock()

	state := "off"
	if enabled {
		state = "on"
	}
	var lines []string
	lines = append(lines, fmt.Sprintf("session-markdown-log: %s", state))
	lines = append(lines, fmt.Sprintf("Path: %s", path))
	lines = append(lines, fmt.Sprintf("Entries written: %d", written))
	if lastErr != "" {
		lines = append(lines, fmt.Sprintf("Last error: %s", lastErr))
	}
	lines = append(lines, "Usage: /mdlog <path|on|off|status|export [path.md]>")
	ctx.Notify(strings.Join(lines, "\n"), "info")
}
