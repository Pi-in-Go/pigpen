package pi_goal_x

import (
	"bytes"
	"context"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

// ported from goal-outbound.ts and the listener half of goal-events.ts
// (0.37-0.39): goal events go onto the bus as pi-goal:event:v1 and to the
// configured hooks and sinks. Nothing here ever holds up a goal; problems are
// recorded for /goal-status.

const (
	hookLimit       = 4
	hookTimeoutMs   = 30_000
	webhookTimeout  = 5 * time.Second
	outboundWaitMax = 5 * time.Second
)

// ledgerListener is one registered listener with a live flag; the service tells every listener about each recorded batch.
type ledgerListener struct {
	fn    func([]*jsObject)
	alive bool
}

var (
	ledgerListenerMu sync.Mutex
	ledgerListenerSet = []*ledgerListener{}
)

func addGoalLedgerListener(fn func([]*jsObject)) func() {
	l := &ledgerListener{fn: fn, alive: true}
	ledgerListenerMu.Lock()
	ledgerListenerSet = append(ledgerListenerSet, l)
	ledgerListenerMu.Unlock()
	return func() {
		ledgerListenerMu.Lock()
		l.alive = false
		ledgerListenerMu.Unlock()
	}
}

func notifyGoalLedgerEvents(events []*jsObject) {
	if len(events) == 0 {
		return
	}
	ledgerListenerMu.Lock()
	listeners := make([]*ledgerListener, len(ledgerListenerSet))
	copy(listeners, ledgerListenerSet)
	ledgerListenerMu.Unlock()
	for _, l := range listeners {
		if !l.alive {
			continue
		}
		func() {
			defer func() { _ = recover() }()
			l.fn(events)
		}()
	}
}

func cloneEvents(events []*jsObject) []*jsObject {
	out := make([]*jsObject, 0, len(events))
	for _, e := range events {
		if c, ok := settingsDeepClone(e).(*jsObject); ok {
			out = append(out, c)
		}
	}
	return out
}

// userModuleFile resolves ~/x and paths relative to the agent folder.
func userModuleFile(setting string) string {
	home := homeDir()
	if strings.HasPrefix(setting, "~/") {
		setting = filepath.Join(home, setting[2:])
	}
	base := resolveAgentDir(nil, home)
	if filepath.IsAbs(setting) {
		return filepath.Clean(setting)
	}
	return filepath.Join(base, setting)
}

type goalOutbound struct {
	c        *core
	cwd      string
	mu       sync.Mutex
	pending  int
	done     chan struct{}
	running  int
	dropped  int
	problems map[string]string
}

func newGoalOutbound(c *core, cwd string) *goalOutbound {
	return &goalOutbound{c: c, cwd: cwd, done: make(chan struct{}), problems: map[string]string{}}
}

func (o *goalOutbound) problem(where string, err error) {
	o.mu.Lock()
	o.problems[where] = err.Error()
	o.mu.Unlock()
}

func (o *goalOutbound) track(fn func()) {
	o.mu.Lock()
	o.pending++
	o.mu.Unlock()
	go func() {
		defer func() {
			o.mu.Lock()
			o.pending--
			if o.pending == 0 {
				close(o.done)
				o.done = make(chan struct{})
			}
			o.mu.Unlock()
		}()
		func() {
			defer func() { _ = recover() }()
			fn()
		}()
	}()
}

func (o *goalOutbound) status() (dropped int, problems map[string]string) {
	o.mu.Lock()
	defer o.mu.Unlock()
	cp := make(map[string]string, len(o.problems))
	for k, v := range o.problems {
		cp[k] = v
	}
	return o.dropped, cp
}

// waitOutbound gives deliveries still in flight up to five seconds.
func (o *goalOutbound) waitOutbound(limit time.Duration) {
	if o == nil {
		return
	}
	deadline := time.NewTimer(limit)
	defer deadline.Stop()
	for {
		o.mu.Lock()
		pending := o.pending
		done := o.done
		o.mu.Unlock()
		if pending == 0 {
			return
		}
		select {
		case <-done:
		case <-deadline.C:
			return
		}
	}
}

// emitBus emits one goal event on Pi's event bus as pi-goal:event:v1.
func (o *goalOutbound) emitBus(event *jsObject) {
	if o == nil || o.c == nil || o.c.pi == nil || o.c.pi.e == nil {
		return
	}
	cloned := cloneEvents([]*jsObject{event})
	if len(cloned) == 0 {
		return
	}
	payload := newObject()
	payload.set("v", 1.0)
	payload.set("event", cloned[0])
	o.track(func() {
		_ = o.c.pi.e.Events().Emit("pi-goal:event:v1", payload)
	})
}

// send delivers events in the background: bus emission happens in the listener.
func (o *goalOutbound) send(events []*jsObject, fresh bool) {
	if o == nil || len(events) == 0 {
		return
	}
	cloned := cloneEvents(events)
	settings := loadGoalSettings(o.cwd)
	o.track(func() { o.deliver(cloned, fresh, settings) })
}

func (o *goalOutbound) deliver(events []*jsObject, fresh bool, settings goalSettings) {
	if fresh {
		o.mu.Lock()
		o.dropped = 0
		o.problems = map[string]string{}
		o.mu.Unlock()
	}
	for _, event := range events {
		command := settings.hooks[evStr(event, "type")]
		if command == "" {
			continue
		}
		o.mu.Lock()
		if o.running >= hookLimit {
			o.dropped++
			o.mu.Unlock()
			continue
		}
		o.running++
		o.mu.Unlock()
		go o.runHook(command, event)
	}
	jsonl, webhook, markdown := settings.sinks.jsonl, settings.sinks.webhook, settings.sinks.markdown
	if jsonl != "" && len(events) > 0 {
		func() {
			file := userModuleFile(jsonl)
			if err := os.MkdirAll(filepath.Dir(file), 0o777); err != nil {
				o.problem("sinks.jsonl", err)
				return
			}
			f, err := os.OpenFile(file, os.O_WRONLY|os.O_CREATE|os.O_APPEND, 0o666)
			if err != nil {
				o.problem("sinks.jsonl", err)
				return
			}
			defer f.Close()
			var sb strings.Builder
			for _, event := range events {
				row := newObject()
				row.set("v", 1.0)
				row.set("project", o.cwd)
				row.set("event", event)
				sb.WriteString(marshalJSON(row, ""))
				sb.WriteString("\n")
			}
			if _, err := f.WriteString(sb.String()); err != nil {
				o.problem("sinks.jsonl", err)
			}
		}()
	}
	if webhook != "" && len(events) > 0 {
		o.track(func() { o.postWebhook(webhook, events) })
	}
	if markdown != "" {
		for _, event := range events {
			func() {
				defer func() {
					if r := recover(); r != nil {
						o.problem("sinks.markdown", &recoverError{r})
					}
				}()
				o.writeNote(markdown, event)
			}()
		}
	}
}

type recoverError struct{ value any }

func (e *recoverError) Error() string {
	if err, ok := e.value.(error); ok {
		return err.Error()
	}
	return "markdown sink failed"
}

func (o *goalOutbound) postWebhook(url string, events []*jsObject) {
	body := newObject()
	body.set("v", 1.0)
	body.set("project", o.cwd)
	evs := make([]any, len(events))
	for i, e := range events {
		evs[i] = e
	}
	body.set("events", evs)
	payload := []byte(marshalJSON(body, ""))
	ctx, cancel := context.WithTimeout(context.Background(), webhookTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, url, bytes.NewReader(payload))
	if err != nil {
		o.problem("sinks.webhook", err)
		return
	}
	req.Header.Set("content-type", "application/json")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		o.problem("sinks.webhook", err)
		return
	}
	defer resp.Body.Close()
	_, _ = io.Copy(io.Discard, resp.Body)
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		o.problem("sinks.webhook", &httpStatusError{resp.StatusCode})
	}
}

type httpStatusError struct{ code int }

func (e *httpStatusError) Error() string { return "HTTP " + jsNumber(float64(e.code)) }

func (o *goalOutbound) runHook(command string, event *jsObject) {
	defer func() {
		o.mu.Lock()
		o.running--
		o.mu.Unlock()
	}()
	shell, args := verifyShell(command)
	cmd := exec.Command(shell, args...)
	cmd.Dir = o.cwd
	configureAuditChild(cmd)
	env := os.Environ()
	goalID := ""
	if hasGoalId(event) {
		goalID = evStr(event, "goalId")
	}
	env = append(env, "PI_GOAL_EVENT="+evStr(event, "type"), "PI_GOAL_ID="+goalID, "PI_GOAL_PROJECT="+o.cwd)
	cmd.Env = env
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	cmd.Stdin = strings.NewReader(marshalJSON(event, ""))
	if err := cmd.Start(); err != nil {
		o.problem("hooks."+evStr(event, "type"), err)
		return
	}
	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()
	timer := time.NewTimer(time.Duration(hookTimeoutMs) * time.Millisecond)
	defer timer.Stop()
	select {
	case err := <-done:
		if err != nil {
			msg := err.Error()
			if s := jsTrim(stderr.String()); s != "" {
				msg += ": " + tailString(s, 300)
			}
			o.problem("hooks."+evStr(event, "type"), &stringError{msg})
		}
	case <-timer.C:
		killVerifyChild(cmd)
		<-done
		o.problem("hooks."+evStr(event, "type"), &stringError{command + " took longer than 30s"})
	}
}

type stringError struct{ msg string }

func (e *stringError) Error() string { return e.msg }

func outboundTaskLines(tasks []any, depth int) []string {
	lines := []string{}
	indent := strings.Repeat("  ", depth)
	for _, raw := range tasks {
		t, _ := raw.(*jsObject)
		if t == nil {
			continue
		}
		mark := " "
		switch gstr(t, "status") {
		case "complete":
			mark = "x"
		case "skipped":
			mark = "-"
		}
		line := indent + "- [" + mark + "] " + gstr(t, "title")
		if ev := gstr(t, "evidence"); ev != "" {
			line += ": " + ev
		} else if sr := gstr(t, "skipReason"); sr != "" {
			line += " (skipped: " + sr + ")"
		}
		lines = append(lines, line)
		if subs, ok := t.vals["subtasks"].([]any); ok {
			lines = append(lines, outboundTaskLines(subs, depth+1)...)
		}
	}
	return lines
}

// writeNote writes a markdown note for a finished goal to <folder>/<date>-<goal id>.md.
func (o *goalOutbound) writeNote(folder string, event *jsObject) {
	typ := evStr(event, "type")
	if typ != "goal_completed" && typ != "goal_aborted" {
		return
	}
	archivePath := evStr(event, "archivePath")
	if archivePath == "" {
		return
	}
	path := archivePath
	if !filepath.IsAbs(path) {
		path = filepath.Join(o.cwd, archivePath)
	}
	goal := parseGoalFile(path)
	if goal == nil {
		return
	}
	lines := []string{"# " + strings.SplitN(gstr(goal, "objective"), "\n", 2)[0], ""}
	statusText := "completed"
	if typ == "goal_aborted" {
		reason := evStr(event, "reason")
		if reason == "" {
			reason = "no reason"
		}
		statusText = "aborted (" + reason + ")"
	}
	lines = append(lines, "Goal "+gstr(goal, "id")+", "+statusText+" "+evStr(event, "at")+".")
	tokens := 0.0
	seconds := 0.0
	if u := goal.obj("usage"); u != nil {
		tokens, seconds = gnum(u, "tokensUsed"), gnum(u, "activeSeconds")
	}
	lines = append(lines, "Used "+jsNumber(tokens)+" tokens in "+jsNumber(jsRound(seconds/60))+" minutes.", "", "## Objective", "", gstr(goal, "objective"))
	if tl := goal.obj("taskList"); tl != nil {
		if tasks, ok := tl.vals["tasks"].([]any); ok && len(tasks) > 0 {
			lines = append(lines, "", "## Tasks", "")
			lines = append(lines, outboundTaskLines(tasks, 0)...)
		}
	}
	if audit := latestAuditorResultForGoal(goalRuntimeEvents(storage{cwd: o.cwd}, gstr(goal, "id")), gstr(goal, "id")); audit != nil {
		lines = append(lines, "", "## Audit ("+gstr(audit, "verdict")+")", "", gstr(audit, "report"))
	}
	file := filepath.Join(userModuleFile(folder), evStr(event, "at")[:min(10, len(evStr(event, "at"))) ]+"-"+gstr(goal, "id")+".md")
	if err := os.MkdirAll(filepath.Dir(file), 0o777); err != nil {
		o.problem("sinks.markdown", err)
		return
	}
	tmp := file + ".tmp"
	if err := os.WriteFile(tmp, []byte(strings.Join(lines, "\n")+"\n"), 0o666); err != nil {
		o.problem("sinks.markdown", err)
		return
	}
	if err := os.Rename(tmp, file); err != nil {
		o.problem("sinks.markdown", err)
	}
}
