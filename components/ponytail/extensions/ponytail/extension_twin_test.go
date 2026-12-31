package ponytail

import (
	"encoding/json"
	"regexp"
	"sort"
	"strings"
	"sync"
	"testing"

	sdk "github.com/Pi-in-Go/PiG/extensions/sdk"
)

// rig is a fake host for the extension: it answers the session reads and idle checks, and keeps the calls.
type rig struct {
	*Host
	mu      sync.Mutex
	entries []obj
	idle    bool
}

func startRig(t *testing.T, entries ...obj) *rig {
	t.Helper()
	r := &rig{entries: entries, idle: true}
	r.Host = StartHost(t, Extension(), HostOptions{OnCallValue: r.answer})
	return r
}

func (r *rig) answer(method string, args map[string]any) (any, string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	switch method {
	case "sessionRead":
		if args["method"] == "getBranch" || args["method"] == "getEntries" {
			if r.entries == nil {
				return []obj{}, ""
			}
			return r.entries, ""
		}
	case "isIdle":
		return obj{"idle": r.idle}, ""
	}
	return obj{}, ""
}

func (r *rig) setEntries(entries ...obj) {
	r.mu.Lock()
	r.entries = entries
	r.mu.Unlock()
}

func (r *rig) start(reason string) { r.Host.Fire("session_start", obj{"reason": reason}) }
func (r *rig) command(n, a string) { r.Host.Command(n, a) }
func (r *rig) input(text string)   { r.Host.Fire("input", obj{"text": text, "source": "interactive"}) }
func (r *rig) agentStart()         { r.Host.Fire("agent_start", obj{}) }

// promptReply runs before_agent_start with a base system prompt and returns the prompt the handler effectively adds
// (the structured section combined with base, or a systemPrompt replacement), whether it added one, and the sections
// the host received.
func (r *rig) promptReply(base any) (string, bool, map[string]any) {
	data := obj{"prompt": "hello", "systemPromptOptions": obj{}}
	if base != nil {
		data["systemPrompt"] = base
	}
	raw := r.Host.Fire("before_agent_start", data)
	var res struct {
		Sections map[string]any `json:"_pigPromptSections"`
		Result   *struct {
			SystemPrompt any `json:"systemPrompt"`
		} `json:"_pigPromptResult"`
	}
	json.Unmarshal(raw, &res)
	if res.Result != nil {
		switch v := res.Result.SystemPrompt.(type) {
		case string:
			return v, true, res.Sections
		case []any:
			var parts []string
			for _, p := range v {
				s, _ := p.(string)
				parts = append(parts, s)
			}
			return strings.Join(parts, "\n"), true, res.Sections
		}
	}
	if sec, ok := res.Sections["ponytail"].(string); ok {
		prefix := ""
		if b, isStr := base.(string); isStr && b != "" {
			prefix = b + "\n\n"
		}
		return prefix + sec, true, res.Sections
	}
	return "", false, res.Sections
}

// prompt runs before_agent_start with a base system prompt and returns the prompt the handler adds ("" when none).
func (r *rig) prompt(base any) (string, bool) {
	p, ok, _ := r.promptReply(base)
	return p, ok
}

// promptSections returns the structured "ponytail" section from one before_agent_start emission.
func (r *rig) promptSections() (string, bool) {
	_, _, sections := r.promptReply(nil)
	sec, ok := sections["ponytail"].(string)
	return sec, ok
}

func (r *rig) statuses() []string {
	var out []string
	for _, c := range r.CallsTo("ui.setStatus") {
		if c.Args["key"] == "ponytail" {
			if text, ok := c.Args["text"].(string); ok {
				out = append(out, text)
			} else {
				out = append(out, "")
			}
		}
	}
	return out
}

func (r *rig) completions(t *testing.T, prefix string) []obj {
	t.Helper()
	argv, _ := json.Marshal(prefix)
	raw, failure := r.Host.roundTrip(map[string]any{"method": "command_argument_completions", "tool": "ponytail", "args": json.RawMessage(argv)})
	if failure != "" {
		t.Fatalf("completion failed: %s", failure)
	}
	if len(raw) == 0 || string(raw) == "null" {
		return nil
	}
	var items []obj
	if err := json.Unmarshal(raw, &items); err != nil {
		t.Fatalf("bad completion answer %s: %v", raw, err)
	}
	return items
}

func (r *rig) notices() []string {
	var out []string
	for _, c := range r.CallsTo("ui.notify") {
		out = append(out, c.Args["message"].(string))
	}
	return out
}

func completionValues(items []sdk.AutocompleteItem) []string {
	var out []string
	for _, item := range items {
		out = append(out, item.Value)
	}
	return out
}

func TestExtension(t *testing.T) {
	const f = "extension"
	tw(t, f, "extension registers Ponytail commands", func(t *testing.T) {
		configHome(t)
		r := startRig(t)
		var names []string
		for n := range r.cmds {
			names = append(names, n)
		}
		sort.Strings(names)
		eq(t, names, []string{"ponytail", "ponytail-audit", "ponytail-debt", "ponytail-gain", "ponytail-help", "ponytail-review", "ponytail-task-to-pr"})
	})
	tw(t, f, "/ponytail updates session mode and injects instructions", func(t *testing.T) {
		configHome(t)
		r := startRig(t)
		r.start("startup")
		r.command("ponytail", "ultra")
		appended := r.CallsTo("appendEntry")
		eq(t, appended[len(appended)-1].Args, obj{"customType": "ponytail-mode", "data": obj{"mode": "ultra"}})
		p, ok := r.prompt("BASE")
		eq(t, ok, true)
		eq(t, strings.Contains(p, "PONYTAIL MODE ACTIVE"), true)
		eq(t, strings.Contains(p, "ultra"), true)
	})
	tw(t, f, "before_agent_start guards missing event and missing systemPrompt (#439, #440)", func(t *testing.T) {
		configHome(t)
		r := startRig(t)
		r.start("startup")
		// A null event cannot reach a Go handler (the host always sends an object); the missing and empty prompts can.
		for _, base := range []any{nil, ""} {
			p, ok := r.prompt(base)
			eq(t, ok, true)
			eq(t, strings.Contains(p, "PONYTAIL MODE ACTIVE"), true)
			eq(t, strings.Contains(p, "undefined"), false)
			eq(t, strings.HasPrefix(p, "undefined"), false)
		}
		// The fallback replacement path, for a host that sends no sections.
		for _, data := range []map[string]any{nil, {}, {"systemPrompt": ""}} {
			out, _ := injectInstructions(data, "full").(map[string]any)
			s, _ := out["systemPrompt"].(string)
			eq(t, strings.Contains(s, "PONYTAIL MODE ACTIVE"), true)
			eq(t, strings.Contains(s, "undefined"), false)
			eq(t, strings.HasPrefix(s, "undefined"), false)
		}
		p, _ := r.prompt("BASE")
		eq(t, strings.HasPrefix(p, "BASE\n\n"), true)
		eq(t, strings.Contains(p, "PONYTAIL MODE ACTIVE"), true)
		out, _ := injectInstructions(obj{"systemPrompt": "BASE"}, "full").(map[string]any)
		eq(t, strings.HasPrefix(out["systemPrompt"].(string), "BASE\n\n"), true)
	})
	tw(t, f, "before_agent_start keeps OMP prompt parts and uses Pi sections (#776, #953)", func(t *testing.T) {
		configHome(t)
		// OMP: systemPrompt is an array of parts; they must stay separate, not comma-joined.
		out, _ := injectInstructions(obj{"systemPrompt": []any{"A", "B"}}, "full").(map[string]any)
		parts, _ := out["systemPrompt"].([]any)
		eq(t, len(parts), 3)
		eq(t, parts[0], "A")
		eq(t, parts[1], "B")
		eq(t, regexp.MustCompile(`PONYTAIL MODE ACTIVE`).MatchString(parts[2].(string)), true)

		// Pi >= 0.86: write a section and leave the prompt alone; off removes it again.
		r := startRig(t)
		r.start("startup")
		sec, ok := r.promptSections()
		eq(t, ok, true)
		eq(t, regexp.MustCompile(`PONYTAIL MODE ACTIVE`).MatchString(sec), true)
		r.command("ponytail", "off")
		_, ok = r.promptSections()
		eq(t, ok, false)
	})
	tw(t, f, "session_start restores latest persisted mode", func(t *testing.T) {
		configHome(t)
		r := startRig(t, customEntry("lite"))
		r.start("resume")
		p, _ := r.prompt("BASE")
		eq(t, strings.Contains(p, "level: lite"), true)
	})
	tw(t, f, "session_tree restores the selected branch's mode without persisting it", func(t *testing.T) {
		configHome(t)
		lite := customEntry("lite")
		off := customEntry("off")
		r := startRig(t, lite, off)
		r.start("resume")
		r.command("ponytail", "default ultra")
		_, ok := r.prompt("BASE")
		eq(t, ok, false)
		nNotifications := len(r.notices())

		for _, tc := range []struct {
			entries []obj
			mode    string
		}{{[]obj{lite}, "lite"}, {[]obj{lite, off}, "off"}, {nil, "ultra"}} {
			r.setEntries(tc.entries...)
			r.Host.Fire("session_tree", obj{"type": "session_tree"})
			p, ok := r.prompt("BASE")
			if tc.mode == "off" {
				eq(t, ok, false)
				calls := r.CallsTo("ui.setStatus")
				eq(t, calls[len(calls)-1].Args, obj{"key": "ponytail"})
			} else {
				eq(t, ok, true)
				eq(t, strings.HasPrefix(p, "BASE\n\nPONYTAIL MODE ACTIVE — level: "+tc.mode+"\n"), true)
				eq(t, strings.Contains(r.statuses()[len(r.statuses())-1], strings.ToUpper(tc.mode)), true)
			}
		}
		eq(t, len(r.CallsTo("appendEntry")), 0)
		eq(t, len(r.notices()), nNotifications)
	})
	tw(t, f, "OMP session_switch and session_branch restore the target session's mode", func(t *testing.T) {
		configHome(t)
		lite := customEntry("lite")
		off := customEntry("off")
		r := startRig(t, off)
		r.start("startup")
		for _, tc := range []struct {
			event   string
			entries []obj
			mode    string
		}{
			{"session_switch", []obj{lite}, "lite"},
			{"session_branch", []obj{off}, "off"},
			{"session_switch", nil, "full"},
		} {
			r.setEntries(tc.entries...)
			r.Host.Fire(tc.event, obj{"type": tc.event})
			p, ok := r.prompt("BASE")
			if tc.mode == "off" {
				eq(t, ok, false)
			} else {
				eq(t, ok, true)
				eq(t, strings.HasPrefix(p, "BASE\n\nPONYTAIL MODE ACTIVE — level: "+tc.mode+"\n"), true)
			}
		}
		eq(t, len(r.CallsTo("appendEntry")), 0)
	})
	tw(t, f, "skill alias commands delegate to Pi skill commands", func(t *testing.T) {
		configHome(t)
		r := startRig(t)
		for _, n := range []string{"review", "audit", "debt", "gain", "help"} {
			r.command("ponytail-"+n, "")
		}
		var got []string
		for _, c := range r.CallsTo("sendUserMessage") {
			got = append(got, c.Args["content"].(string))
		}
		// The Skills of this Package are named pigpen-ponytail-*, so the aliases name them.
		eq(t, got, []string{"/skill:pigpen-ponytail-review", "/skill:pigpen-ponytail-audit", "/skill:pigpen-ponytail-debt", "/skill:pigpen-ponytail-gain", "/skill:pigpen-ponytail-help"})
	})
	tw(t, f, "skill alias commands expand the skill and forward their arguments", func(t *testing.T) {
		configHome(t)
		r := startRig(t)
		r.command("ponytail-review", "staged")
		r.mu.Lock()
		r.idle = false
		r.mu.Unlock()
		r.command("ponytail-audit", "src/api")
		calls := r.CallsTo("sendUserMessage")
		eq(t, len(calls), 2)
		eq(t, calls[0].Args, obj{"content": "/skill:pigpen-ponytail-review staged", "options": obj{"expandPromptTemplates": true}})
		eq(t, calls[1].Args, obj{"content": "/skill:pigpen-ponytail-audit src/api", "options": obj{"deliverAs": "followUp", "expandPromptTemplates": true}})
	})
	tw(t, f, "normal mode disables persistent instructions", func(t *testing.T) {
		configHome(t)
		r := startRig(t)
		r.start("startup")
		r.command("ponytail", "ultra")
		r.input("normal mode")
		_, ok := r.prompt("BASE")
		eq(t, ok, false)
	})
	tw(t, f, "a request mentioning normal mode stays active", func(t *testing.T) {
		configHome(t)
		r := startRig(t)
		r.start("startup")
		r.command("ponytail", "ultra")
		r.input("add a normal mode toggle next to dark mode")
		p, _ := r.prompt("BASE")
		eq(t, regexp.MustCompile(`PONYTAIL MODE ACTIVE`).MatchString(p), true)
	})
	tw(t, f, "status bar renders the mode and flips active on agent_start", func(t *testing.T) {
		configHome(t)
		r := startRig(t, customEntry("ultra"))
		r.start("resume")
		r.agentStart()
		s := r.statuses()
		if len(s) < 2 {
			t.Fatalf("want two status writes, got %q", s)
		}
		eq(t, regexp.MustCompile(`○.*ULTRA`).MatchString(s[len(s)-2]), true)
		eq(t, regexp.MustCompile(`●.*ULTRA`).MatchString(s[len(s)-1]), true)
	})
	tw(t, f, "off mode clears the status bar entry", func(t *testing.T) {
		configHome(t)
		r := startRig(t, customEntry("off"))
		r.start("resume")
		calls := r.CallsTo("ui.setStatus")
		eq(t, len(calls) > 0, true)
		eq(t, calls[len(calls)-1].Args, obj{"key": "ponytail"})
	})
	tskip(t, f, "status bar stays silent when ui lacks a theme", "the Go SDK has no theme object: the status text is plain, so there is no theme whose absence could silence it (a host without UI ignores the status call)")
	tw(t, f, "PONYTAIL_HIDE_STATUS hides the indicator but keeps ponytail active (#324)", func(t *testing.T) {
		configHome(t)
		setEnv(t, "PONYTAIL_HIDE_STATUS", "1")
		r := startRig(t, customEntry("ultra"))
		r.start("resume")
		r.agentStart()
		p, _ := r.prompt("BASE")
		eq(t, len(r.statuses()), 0)
		eq(t, regexp.MustCompile(`PONYTAIL MODE ACTIVE`).MatchString(p), true)
	})
	tw(t, f, "config.hideStatus hides the indicator but keeps ponytail active (#324)", func(t *testing.T) {
		dir := configHome(t)
		writeConfig(t, dir, `{"hideStatus":true}`)
		r := startRig(t)
		r.start("startup")
		r.agentStart()
		p, _ := r.prompt("BASE")
		eq(t, len(r.statuses()), 0)
		eq(t, regexp.MustCompile(`PONYTAIL MODE ACTIVE`).MatchString(p), true)
	})
	tw(t, f, "PONYTAIL_HIDE_STATUS=0 does not hide the indicator", func(t *testing.T) {
		configHome(t)
		setEnv(t, "PONYTAIL_HIDE_STATUS", "0")
		r := startRig(t, customEntry("ultra"))
		r.start("resume")
		r.agentStart()
		eq(t, len(r.statuses()) > 0, true)
	})
	tw(t, f, "/ponytail autocompletes modes, commands and default <mode>", func(t *testing.T) {
		configHome(t)
		r := startRig(t)
		values := func(prefix string) []string {
			var out []string
			for _, item := range r.completions(t, prefix) {
				out = append(out, item["value"].(string))
			}
			return out
		}
		// The pure function is the upstream helper; the wire request checks it is registered on the command.
		eq(t, completionValues(completePonytailArgs("")), []string{"off", "lite", "full", "ultra", "status", "default off", "default lite", "default full", "default ultra"})
		eq(t, completionValues(completePonytailArgs("fu")), []string{"full"})
		eq(t, completionValues(completePonytailArgs("default ")), []string{"default off", "default lite", "default full", "default ultra"})
		eq(t, completionValues(completePonytailArgs("default l")), []string{"default lite"})
		eq(t, completionValues(completePonytailArgs("default")), []string{"default off", "default lite", "default full", "default ultra"})
		eq(t, completePonytailArgs("status x") == nil, true)
		eq(t, completePonytailArgs("lite x") == nil, true)
		eq(t, completePonytailArgs("bogus") == nil, true)
		for _, value := range completionValues(completePonytailArgs("")) {
			eq(t, parsePonytailCommand(value, "full", "").Type != "invalid", true)
		}
		eq(t, values(""), completionValues(completePonytailArgs("")))
		eq(t, values("default l"), []string{"default lite"})
		eq(t, values("bogus") == nil, true)
	})
}
