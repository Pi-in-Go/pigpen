package acp

import (
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
)

var unsafeIDChars = regexp.MustCompile(`[^a-zA-Z0-9_-]`)

func (a *Agent) say(sessionID, text string) error {
	return a.conn.SessionUpdate(sessionID, textChunk("agent_message_chunk", text))
}

func endTurn() (PromptResponse, error) { return PromptResponse{StopReason: StopEndTurn}, nil }

// commandText strips leading whitespace before a slash command, as pig's terminal does before
// looking for a command; its RPC prompt and steer do not. Other messages keep their whitespace.
func commandText(message string) string {
	trimmed := strings.TrimLeftFunc(message, isJSSpace)
	if strings.HasPrefix(trimmed, "/") {
		return trimmed
	}
	return message
}

// Prompt runs one prompt turn, or an adapter-side slash command (compact, session, name, steering,
// follow-up, changelog, export, autocompact). Those never reach the model.
func (a *Agent) Prompt(req PromptRequest) (PromptResponse, error) {
	resp, err := a.runPrompt(req)
	if err != nil {
		return PromptResponse{}, promptErrorFor(err, a.authSupport())
	}
	return resp, nil
}

func (a *Agent) runPrompt(req PromptRequest) (PromptResponse, error) {
	sess, err := a.restoreSession(req.SessionID, "", nil, true)
	if err != nil {
		return PromptResponse{}, err
	}
	message, images := PromptToPiMessage(req.Prompt)

	if len(images) == 0 && strings.HasPrefix(strings.TrimLeftFunc(message, isJSSpace), "/") {
		trimmed := jsTrim(message)
		space := strings.Index(trimmed, " ")
		cmd, argStr := trimmed[1:], ""
		if space != -1 {
			cmd, argStr = trimmed[1:space], trimmed[space+1:]
		}
		args := ParseCommandArgs(argStr)
		if handled, resp, err := a.builtin(sess, cmd, args); handled {
			return resp, err
		}
	}

	result := <-sess.Prompt(commandText(message), images, PromptToSessionTitle(req.Prompt))
	if result.Err != nil {
		return PromptResponse{}, result.Err
	}
	reason := result.Reason
	// ACP has no "error" stop reason: a failed turn ends as end_turn unless it was cancelled.
	if reason == StopError {
		reason = StopEndTurn
		if sess.WasCancelRequested() {
			reason = StopCancelled
		}
	}
	return PromptResponse{StopReason: reason}, nil
}

// steering implements the `_session/steering` extension: inject into a running turn, or behave
// like a prompt when idle.
func (a *Agent) steering(params map[string]any) (map[string]any, error) {
	sessionID, _ := params["sessionId"].(string)
	rawPrompt, ok := params["prompt"].([]any)
	if sessionID == "" || !ok {
		return nil, ErrInvalidParams(nil, "sessionId and prompt are required")
	}
	prompt := make([]ContentBlock, 0, len(rawPrompt))
	for _, item := range rawPrompt {
		if b := asObject(item); b != nil {
			prompt = append(prompt, b)
		}
	}
	sess, err := a.restoreSession(sessionID, "", nil, true)
	if err != nil {
		return nil, err
	}
	if sess.IsRunning() {
		message, images := PromptToPiMessage(prompt)
		if err := sess.Steer(commandText(message), images); err != nil {
			return map[string]any{"outcome": "failed"}, nil
		}
		return map[string]any{"outcome": "injected"}, nil
	}
	if meta := asObject(params["_meta"]); meta != nil {
		if st := asObject(meta["steering"]); st != nil && st["idleBehavior"] == "promptRequired" {
			return map[string]any{"outcome": "promptRequired", "reason": "noRunningTurn"}, nil
		}
	}
	if sess.IsClosed() {
		return map[string]any{"outcome": "failed"}, nil
	}
	// Idle: run it as an ordinary prompt. No prompt response is owed, so errors are shown as text.
	go func() {
		if _, err := a.runPrompt(PromptRequest{SessionID: sessionID, Prompt: prompt}); err != nil {
			_ = a.conn.SessionUpdate(sessionID, textChunk("agent_message_chunk", "Error: "+ToPromptError(err).Message))
		}
	}()
	return map[string]any{"outcome": "startedNewTurn", "detached": true}, nil
}
func isJSSpace(r rune) bool { return jsTrim(string(r)) == "" }

func (a *Agent) builtin(sess ActiveSession, cmd string, args []string) (bool, PromptResponse, error) {
	id, proc := sess.ID(), sess.Proc()
	done := func(err error) (bool, PromptResponse, error) {
		if err != nil {
			return true, PromptResponse{}, err
		}
		r, _ := endTurn()
		return true, r, nil
	}
	switch cmd {
	case "compact":
		custom := jsTrim(strings.Join(args, " "))
		res, err := proc.Compact(custom)
		if err != nil {
			return done(err)
		}
		header := "Compaction completed."
		if custom != "" {
			header += " (custom instructions applied)"
		}
		if n, ok := asNumber(res["tokensBefore"]); ok {
			header += "\nTokens before: " + jsNumber(n)
		}
		text := header
		if summary, ok := res["summary"].(string); ok && summary != "" {
			text += "\n\n" + summary
		}
		return done(a.say(id, text))

	case "session":
		stats, err := proc.GetSessionStats(0)
		if err != nil {
			return done(err)
		}
		return done(a.say(id, sessionStatsText(stats)))

	case "name":
		name := jsTrim(strings.Join(args, " "))
		if name == "" {
			return done(a.say(id, "Usage: /name <name>"))
		}
		if err := sess.SetSessionName(name); err != nil {
			msg := err.Error()
			hint := ""
			if strings.Contains(strings.ToLower(msg), "set_session_name") {
				hint = " This requires a newer pi version that supports `set_session_name` in RPC mode."
			}
			return done(a.say(id, "Failed to set session name: "+msg+hint))
		}
		return done(a.say(id, "Session name set: "+name))

	case "steering":
		return a.deliveryMode(sess, "Steering", "steering", "steeringMode", args, proc.SetSteeringMode)
	case "follow-up":
		return a.deliveryMode(sess, "Follow-up", "follow-up", "followUpMode", args, proc.SetFollowUpMode)

	case "changelog":
		return done(a.changelog(id))

	case "export":
		return done(a.export(sess))

	case "autocompact":
		mode := "toggle"
		if len(args) > 0 {
			mode = strings.ToLower(args[0])
		}
		var enabled bool
		switch mode {
		case "on", "true", "enable", "enabled":
			enabled = true
		case "off", "false", "disable", "disabled":
			enabled = false
		default:
			state, err := proc.GetState()
			if err != nil {
				return done(err)
			}
			enabled = !truthy(state["autoCompactionEnabled"])
		}
		if err := proc.SetAutoCompaction(enabled); err != nil {
			return done(err)
		}
		word := "disabled"
		if enabled {
			word = "enabled"
		}
		return done(a.say(id, "Auto-compaction "+word+"."))
	}
	return false, PromptResponse{}, nil
}

func nowISO() string { return timeNowUTC().Format("2006-01-02T15:04:05.000Z") }

func sessionStatsText(stats SessionStats) string {
	var lines []string
	if v := stats["sessionId"]; truthy(v) {
		lines = append(lines, "Session: "+jsString(v))
	}
	if v := stats["sessionFile"]; truthy(v) {
		lines = append(lines, "Session file: "+jsString(v))
	}
	if n, ok := asNumber(stats["totalMessages"]); ok {
		lines = append(lines, "Messages: "+jsNumber(n))
	}
	if n, ok := asNumber(stats["cost"]); ok {
		lines = append(lines, "Cost: "+jsNumber(n))
	}
	if t := asObject(stats["tokens"]); t != nil {
		var parts []string
		for _, p := range [][2]string{{"input", "in"}, {"output", "out"}, {"cacheRead", "cache read"}, {"cacheWrite", "cache write"}, {"total", "total"}} {
			if n, ok := asNumber(t[p[0]]); ok {
				parts = append(parts, p[1]+" "+jsNumber(n))
			}
		}
		if len(parts) > 0 {
			lines = append(lines, "Tokens: "+strings.Join(parts, ", "))
		}
	}
	if len(lines) > 0 {
		return strings.Join(lines, "\n")
	}
	return "Session stats:\n" + jsonStringify(stats)
}

func (a *Agent) deliveryMode(sess ActiveSession, label, cmd, stateKey string, args []string, set func(string) error) (bool, PromptResponse, error) {
	id, proc := sess.ID(), sess.Proc()
	fail := func(err error) (bool, PromptResponse, error) { return true, PromptResponse{}, err }
	ok := func(err error) (bool, PromptResponse, error) {
		if err != nil {
			return fail(err)
		}
		r, _ := endTurn()
		return true, r, nil
	}
	mode := ""
	if len(args) > 0 {
		mode = strings.ToLower(args[0])
	}
	state, err := proc.GetState()
	if err != nil {
		return fail(err)
	}
	current := ""
	if v, has := state[stateKey]; has && v != nil {
		current = jsString(v)
	}
	if mode == "" {
		if current == "" {
			current = "unknown"
		}
		return ok(a.say(id, label+" mode: "+current))
	}
	if mode != "all" && mode != "one-at-a-time" {
		return ok(a.say(id, "Usage: /"+cmd+" all | /"+cmd+" one-at-a-time"))
	}
	if err := set(mode); err != nil {
		return fail(err)
	}
	return ok(a.say(id, label+" mode set to: "+mode))
}

// changelogRefusal is what /changelog says when no CHANGELOG.md sits beside the pig binary (PiG
// binaries embed theirs and expose no accessor: PORT.md F3).
const changelogRefusal = "@pi-in-go/pigpen-acp (Go port) does not support /changelog without a CHANGELOG.md beside the pig binary yet. " +
	"Install the original extension, git:github.com/svkozak/pi-acp@0f7cafcf761949d6b9a5d2d8e9a4d90a279066f1, which runs unchanged in PiG."

func (a *Agent) changelog(id string) error {
	var path string
	if a.changelogPath != nil {
		path = a.changelogPath()
	} else {
		path = FindChangelog(a.pigCommand())
	}
	if path == "" {
		return a.say(id, changelogRefusal)
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		return a.say(id, "Failed to read changelog: "+err.Error())
	}
	text := string(raw)
	// Keep it a reasonable size in chat.
	if r := []rune(text); len(r) > maxChangelogChars {
		text = string(r[:maxChangelogChars]) + "\n\n...(truncated)..."
	}
	return a.say(id, text)
}

func (a *Agent) export(sess ActiveSession) error {
	id, proc := sess.ID(), sess.Proc()
	// Always exported into the session cwd; no user-provided path. pig's export_html reads the session
	// file, and fails on a missing or empty one, so that is guarded here.
	state, err := proc.GetState()
	if err != nil {
		return err
	}
	file, _ := state["sessionFile"].(string)
	count := 0.0
	if n, ok := asNumber(state["messageCount"]); ok {
		count = n
	}
	exists := false
	if file != "" {
		_, serr := os.Stat(file)
		exists = serr == nil
	}
	if file == "" || count == 0 || !exists {
		return a.say(id, "Nothing to export yet (no session messages). Send a prompt first.")
	}
	raw, err := os.ReadFile(file)
	if err != nil {
		return a.say(id, "Couldn't read session file for export. Try sending a prompt first.")
	}
	if jsTrim(string(raw)) == "" {
		return a.say(id, "Nothing to export yet (empty session file). Send a prompt first.")
	}
	safe := unsafeIDChars.ReplaceAllString(id, "_")
	out := filepath.Join(sess.Cwd(), "pi-session-"+safe+".html")
	path, err := proc.ExportHTML(out)
	if err != nil {
		return a.say(id, "Export failed: "+err.Error())
	}
	if path == "" {
		return a.say(id, "Export failed: no output path returned by pi.")
	}
	uri := "file://" + path
	// A short prefix plus a resource link: many clients concatenate chunks into one message.
	if err := a.say(id, "Session exported: "); err != nil {
		return err
	}
	return a.conn.SessionUpdate(id, Update{"sessionUpdate": "agent_message_chunk", "content": map[string]any{
		"type": "resource_link", "name": fmt.Sprintf("pi-session-%s.html", safe), "uri": uri, "mimeType": "text/html", "title": "Session exported"}})
}
