package acp

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/MichaelKinsy/pigpen/acp/cmd/pig-acp/internal/pirpc"
)

// Version is the adapter version reported in agentInfo.
var Version = "0.2.4"

const (
	modelConfigID        = "model"
	thoughtLevelConfigID = "thought_level"
	listPageSize         = 50
	maxChangelogChars    = 20000
)

// Agent implements the ACP agent methods over pig RPC children (PiAcpAgent of the original).
type Agent struct {
	*agentState
	// schedule runs fn once the response of the request being handled has been sent
	// (the original's setTimeout(fn, 0) after session/new and session/load).
	schedule func(fn func())
}

// agentState is shared by the per-request views of an Agent.
type agentState struct {
	conn     Conn
	sessions SessionRegistry
	store    Store
	spawn    SpawnFunc

	// piCommand and piArgs select the pig executable and extra arguments (--piglet ...).
	piCommand string
	piArgs    []string

	mu             sync.Mutex
	lastSessionCwd string
	// auth is what the client said it can do for sign-in (set by initialize, under mu).
	auth      AuthSupport
	restoreMu sync.Mutex

	// updateNotice looks for a newer pig release (a test seam; BuildUpdateNotice by default).
	updateNotice func() string

	// changelogPath finds the changelog for /changelog (a test seam).
	changelogPath func() string
}

// Scoped returns a view of the agent whose deferred work goes to schedule.
func (a *Agent) Scoped(schedule func(fn func())) *Agent {
	c := *a
	c.schedule = schedule
	return &c
}

// NewAgent returns an agent that talks to the client over conn. Its sessions start
// `pig --mode rpc` children and are recorded in the session map under PIG_HOME.
func NewAgent(conn Conn) *Agent {
	st := &agentState{conn: conn}
	st.store = NewFileStore("")
	st.spawn = st.defaultSpawn
	st.sessions = NewSessionManager(st.spawn, st.store)
	return &Agent{agentState: st}
}

// Configure selects the pig executable ("" = the default) and extra pig arguments.
func (a *Agent) Configure(piCommand string, piArgs []string) {
	a.piCommand, a.piArgs = piCommand, piArgs
}

func (st *agentState) defaultSpawn(p SpawnParams) (Proc, error) {
	proc, err := pirpc.SpawnWithArgs(p.Cwd, p.PiCommand, p.SessionPath, st.piArgs)
	if err != nil {
		return nil, err
	}
	return proc, nil
}

// pigCommand is the executable to start: the configured one, else the environment override.
func (st *agentState) pigCommand() string {
	if st.piCommand != "" {
		return st.piCommand
	}
	return envFlag("PIG_ACP_PIG_COMMAND", "PI_ACP_PI_COMMAND")
}

func (a *Agent) defer_(fn func()) {
	if a.schedule != nil {
		a.schedule(fn)
		return
	}
	go fn()
}

// Dispose kills every session's pig child.
func (a *Agent) Dispose() { a.sessions.DisposeAll() }

func envFlag(names ...string) string {
	for _, n := range names {
		if v := os.Getenv(n); v != "" {
			return v
		}
	}
	return ""
}

// Initialize negotiates the protocol version and advertises only what is implemented.
func (a *Agent) Initialize(req InitializeRequest) (InitializeResponse, error) {
	support := AuthSupportOf(req.ClientCapabilities)
	a.mu.Lock()
	a.auth = support
	a.mu.Unlock()
	return InitializeResponse{
		// Only protocol version 1 is spoken: a client asking for another gets 1 and decides.
		ProtocolVersion: ProtocolVersion,
		AgentInfo:       map[string]any{"name": "pig-acp", "title": "PiG ACP adapter", "version": Version},
		AuthMethods:     AuthMethods(support),
		AgentCapabilities: AgentCapabilities{
			LoadSession:     true,
			McpCapabilities: McpCapabilities{HTTP: false, SSE: false},
			PromptCapabilities: PromptCapabilities{
				Image: true, Audio: false,
				EmbeddedContext: envFlag("PIG_ACP_ENABLE_EMBEDDED_CONTEXT", "PI_ACP_ENABLE_EMBEDDED_CONTEXT") == "true",
			},
			SessionCapabilities: SessionCapabilities{List: map[string]any{}, Close: map[string]any{}, Delete: map[string]any{}},
		},
		Meta: map[string]any{"steering": map[string]any{"supported": true}},
	}, nil
}

func (a *Agent) setLastCwd(cwd string) {
	a.mu.Lock()
	a.lastSessionCwd = cwd
	a.mu.Unlock()
}

func (a *Agent) getLastCwd() string {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.lastSessionCwd
}

func (a *Agent) cleanupFailedNewSession(sessionID string, state map[string]any) {
	a.sessions.Close(sessionID)
	file := ""
	if f, ok := state["sessionFile"].(string); ok && jsTrim(f) != "" {
		file = f
	} else if e := a.store.Get(sessionID); e != nil {
		file = e.SessionFile
	}
	if jsTrim(file) != "" {
		// Best effort: the auth or internal error is the primary result.
		_ = os.Remove(file)
	}
	a.store.Delete(sessionID)
}

type storedRef struct{ cwd, sessionFile string }

func (a *Agent) findStoredSession(sessionID string) *storedRef {
	if e := a.store.Get(sessionID); e != nil && e.Cwd != "" && e.SessionFile != "" {
		return &storedRef{e.Cwd, e.SessionFile}
	}
	ps := FindPiSession(sessionID)
	if ps == nil {
		return nil
	}
	a.store.Upsert(StoredSession{SessionID: sessionID, Cwd: ps.Cwd, SessionFile: ps.SessionFile})
	return &storedRef{ps.Cwd, ps.SessionFile}
}

func spawnErrorToRequestError(err error) error {
	var sc interface{ SpawnCode() string }
	if errors.As(err, &sc) {
		data := map[string]any{}
		if c := sc.SpawnCode(); c != "" {
			data["code"] = c
		}
		return ErrInternal(data, err.Error())
	}
	return err
}

// canRestart reports whether pig has written a session file, so a new process can resume it.
func (a *Agent) canRestart(sessionID string) bool {
	stored := a.findStoredSession(sessionID)
	if stored == nil || stored.sessionFile == "" {
		return false
	}
	st, err := os.Stat(stored.sessionFile)
	return err == nil && !st.IsDir()
}

// closeIfCurrent closes a session this request set up, unless another request replaced it.
func (a *Agent) closeIfCurrent(sess ActiveSession) {
	if a.sessions.MaybeGet(sess.ID()) == sess {
		a.sessions.Close(sess.ID())
	} else {
		sess.Dispose()
	}
}

// restoreSession returns the live session, or starts a child around the stored session file.
func (a *Agent) restoreSession(sessionID string, cwd string, mcp []any, announce bool) (ActiveSession, error) {
	// One restore at a time: a second request for the same session waits, then finds it live.
	a.restoreMu.Lock()
	defer a.restoreMu.Unlock()
	if existing := a.sessions.MaybeGet(sessionID); existing != nil {
		if !(existing.IsClosed() && a.canRestart(sessionID)) {
			return existing, nil
		}
		// pig exited (e.g. it crashed); a fresh process picks the session up from its file.
		a.sessions.Close(sessionID)
	}
	stored := a.findStoredSession(sessionID)
	if stored == nil {
		return nil, ErrInvalidParams(nil, "Unknown sessionId: "+sessionID)
	}
	if cwd == "" {
		cwd = stored.cwd
	}
	proc, err := a.spawn(SpawnParams{Cwd: cwd, SessionPath: stored.sessionFile, PiCommand: a.pigCommand()})
	if err != nil {
		return nil, spawnErrorToRequestError(err)
	}
	if mcp == nil {
		mcp = []any{}
	}
	sess := a.sessions.GetOrCreate(sessionID, SessionCreateParams{Cwd: cwd, McpServers: mcp, Conn: a.conn, Proc: proc})
	if announce {
		sess.Announce(nil)
	}
	a.setLastCwd(cwd)
	a.store.Upsert(StoredSession{SessionID: sessionID, Cwd: cwd, SessionFile: stored.sessionFile})
	if title := ReadPiSessionTitle(stored.sessionFile); title != nil {
		sess.PublishTitle(title, nil)
	}
	return sess, nil
}

// ---- session configuration (models, thinking levels) ----

type sessionConfiguration struct {
	ConfigOptions []ConfigOption
	Modes         ModeState
}

func getThinkingState(proc Proc, state map[string]any) (ModeState, error) {
	if state == nil {
		var err error
		if state, err = proc.GetState(); err != nil {
			return ModeState{}, err
		}
	}
	available, err := proc.GetAvailableThinkingLevels()
	if err != nil {
		return ModeState{}, err
	}
	current, _ := state["thinkingLevel"].(string)
	found := false
	for _, l := range available {
		if l == current {
			found = true
		}
	}
	if current == "" || !found {
		return ModeState{}, errors.New("pi returned a thinking level absent from available levels")
	}
	modes := make([]Mode, len(available))
	for i, id := range available {
		modes[i] = Mode{ID: id, Name: "Thinking: " + id}
	}
	return ModeState{CurrentModeID: current, AvailableModes: modes}, nil
}

// advertisedModel derives a display name that is distinct from the model id (JetBrains IDEs drop
// the whole selector when a name is blank or equals its id).
func advertisedModel(provider, id string, rawName any) AdvertisedModel {
	name := jsTrim(jsStr(rawName, ""))
	if name == "" {
		name = id
	}
	display := provider + "/" + name
	if name == id {
		display = id + " (" + provider + ")"
	}
	return AdvertisedModel{ModelID: provider + "/" + id, Name: display}
}

func getModelState(proc Proc, state, data map[string]any, haveState, haveModels bool) *ModelState {
	if !haveModels {
		if d, err := proc.GetAvailableModels(); err == nil {
			data = d
		} else {
			data = nil
		}
	}
	raw, _ := data["models"].([]any)
	available := []AdvertisedModel{}
	for _, item := range raw {
		m := asObject(item)
		provider := jsTrim(jsStr(m["provider"], ""))
		id := jsTrim(jsStr(m["id"], ""))
		if provider == "" || id == "" {
			continue
		}
		available = append(available, advertisedModel(provider, id, m["name"]))
	}
	if !haveState {
		if s, err := proc.GetState(); err == nil {
			state = s
		} else {
			state = nil
		}
	}
	current := ""
	if model := asObject(state["model"]); model != nil {
		provider := jsTrim(jsStr(model["provider"], ""))
		id := jsTrim(jsStr(model["id"], ""))
		if provider != "" && id != "" {
			current = provider + "/" + id
			found := false
			for _, m := range available {
				if m.ModelID == current {
					found = true
					break
				}
			}
			if !found {
				available = append(available, advertisedModel(provider, id, model["name"]))
			}
		}
	}
	if len(available) == 0 && current == "" {
		return nil
	}
	if current == "" {
		current = "default"
		if len(available) > 0 {
			current = available[0].ModelID
		}
	}
	return &ModelState{AvailableModels: available, CurrentModelID: current}
}

func buildConfigOptions(models *ModelState, modes ModeState) []ConfigOption {
	thought := ConfigOption{Type: "select", ID: thoughtLevelConfigID, Category: "thought_level", Name: "Thinking",
		Description: "Set the reasoning effort for this session", CurrentValue: modes.CurrentModeID}
	for _, m := range modes.AvailableModes {
		thought.Options = append(thought.Options, ConfigSelectOption{Value: m.ID, Name: m.Name, Description: m.Description})
	}
	out := []ConfigOption{thought}
	if models != nil && len(models.AvailableModels) > 0 {
		model := ConfigOption{Type: "select", ID: modelConfigID, Category: "model", Name: "Model",
			Description: "Select the model for this session", CurrentValue: models.CurrentModelID}
		for _, m := range models.AvailableModels {
			model.Options = append(model.Options, ConfigSelectOption{Value: m.ModelID, Name: m.Name, Description: m.Description})
		}
		out = append([]ConfigOption{model}, out...)
	}
	return out
}

// getSessionConfiguration reads models and thinking levels. pre carries values the caller already
// has (state, models); nil means "ask pig".
func getSessionConfiguration(proc Proc, state, models map[string]any, haveModels bool) (sessionConfiguration, error) {
	haveState := state != nil
	if !haveState {
		s, err := proc.GetState()
		if err != nil {
			return sessionConfiguration{}, err
		}
		state, haveState = s, true
	}
	ms := getModelState(proc, state, models, haveState, haveModels)
	modes, err := getThinkingState(proc, state)
	if err != nil {
		return sessionConfiguration{}, err
	}
	return sessionConfiguration{ConfigOptions: buildConfigOptions(ms, modes), Modes: modes}, nil
}

func (a *Agent) emitConfigOptionsUpdate(sessionID string, proc Proc) ([]ConfigOption, error) {
	cfg, err := getSessionConfiguration(proc, nil, nil, false)
	if err != nil {
		return nil, err
	}
	if err := a.conn.SessionUpdate(sessionID, Update{"sessionUpdate": "current_mode_update", "currentModeId": cfg.Modes.CurrentModeID}); err != nil {
		return nil, err
	}
	if err := a.conn.SessionUpdate(sessionID, Update{"sessionUpdate": "config_option_update", "configOptions": cfg.ConfigOptions}); err != nil {
		return nil, err
	}
	return cfg.ConfigOptions, nil
}

func setSessionModel(proc Proc, requestedModelID string) error {
	requested := jsTrim(requestedModelID)
	key := func(v any) string { return jsTrim(jsStr(v, "")) }
	match := func(items []any) map[string]any {
		// Match whole advertised values, since provider and model ids may both contain slashes.
		for _, item := range items {
			m := asObject(item)
			if m != nil && key(m["provider"])+"/"+key(m["id"]) == requested {
				return m
			}
		}
		if !strings.Contains(requested, "/") {
			for _, item := range items {
				m := asObject(item)
				if m != nil && key(m["id"]) == requested {
					return m
				}
			}
		}
		return nil
	}
	var catalogErr error
	var found map[string]any
	data, err := proc.GetAvailableModels()
	if err != nil {
		catalogErr = err
	} else if raw, _ := data["models"].([]any); raw != nil {
		found = match(raw)
	}
	if found == nil {
		// getModelState also advertises the current model when the catalog lacks it.
		if state, serr := proc.GetState(); serr == nil {
			if model := asObject(state["model"]); model != nil {
				found = match([]any{model})
			}
		}
	}
	if found != nil {
		return proc.SetModel(jsString(found["provider"]), jsString(found["id"]))
	}
	if catalogErr != nil && !strings.Contains(requested, "/") {
		return catalogErr
	}
	// Not advertised by pig: split at the first slash and let pig accept or reject it.
	sep := strings.Index(requested, "/")
	if sep < 1 || sep == len(requested)-1 {
		return ErrInvalidParams(nil, "Unknown modelId: "+requestedModelID)
	}
	return proc.SetModel(requested[:sep], requested[sep+1:])
}

// ---- session lifecycle ----

// piCommandsTimeoutMs bounds the wait for the command list: session/new waits for it, so a
// stalled reply must not hang the session.
const piCommandsTimeoutMs = 5000

// listPiCommands lists pig's extension commands, prompt templates and skills; nil if pig can't.
func listPiCommands(proc Proc) []PiCommand {
	data, err := proc.GetCommands(piCommandsTimeoutMs)
	if err != nil {
		return nil
	}
	return ParsePiCommands(data)
}

func (a *Agent) commandsTask(sess ActiveSession, piCommands []PiCommand, enableSkills bool) func() {
	return func() {
		// Publish real context usage now that the client knows the session id (clients ignore
		// notifications for unknown sessions), so the window size is right before the first prompt.
		sess.PublishContextUsage()
		commands := MergeCommands(BuiltinAvailableCommands(), ToAvailableCommandsFromPiCommands(piCommands, enableSkills))
		_ = a.conn.SessionUpdate(sess.ID(), Update{"sessionUpdate": "available_commands_update", "availableCommands": commands})
	}
}

func messageOf(err error) string {
	if err == nil {
		return ""
	}
	return err.Error()
}

// authSupport is what the client that initialized this connection can do for sign-in; nothing before initialize.
func (a *Agent) authSupport() AuthSupport {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.auth
}

// authRequired is the missing-credentials error for the connected client (see AuthRequiredError).
func (a *Agent) authRequired() *RequestError { return AuthRequiredError(a.authSupport()) }

// NewSession starts a pig child for a new session.
func (a *Agent) NewSession(req NewSessionRequest) (NewSessionResponse, error) {
	if !filepath.IsAbs(req.Cwd) {
		return NewSessionResponse{}, ErrInvalidParams(nil, "cwd must be an absolute path: "+req.Cwd)
	}
	a.setLastCwd(req.Cwd)
	enableSkills := GetEnableSkillCommands(req.Cwd)

	// pig has no MCP client inside this adapter: servers are accepted and stored, not started.
	sess, err := a.sessions.Create(SessionCreateParams{Cwd: req.Cwd, McpServers: req.McpServers, Conn: a.conn, PiCommand: a.pigCommand()})
	if err != nil {
		return NewSessionResponse{}, err
	}
	proc := sess.Proc()

	// State, models and commands once, in parallel, to cut startup latency.
	var state, models map[string]any
	var stateErr, modelsErr error
	var piCommands []PiCommand
	var wg sync.WaitGroup
	wg.Add(3)
	go func() { defer wg.Done(); state, stateErr = proc.GetState() }()
	go func() { defer wg.Done(); models, modelsErr = proc.GetAvailableModels() }()
	go func() { defer wg.Done(); piCommands = listPiCommands(proc) }()
	wg.Wait()
	if stateErr != nil {
		state = nil
	}

	if modelsErr != nil {
		a.cleanupFailedNewSession(sess.ID(), state)
		if ae := MaybeAuthRequiredError(modelsErr, a.authSupport()); ae != nil {
			return NewSessionResponse{}, ae
		}
		return NewSessionResponse{}, ErrInternal(map[string]any{}, messageOf(modelsErr))
	}
	// No models after spawning means pig has no credentials.
	if raw, _ := models["models"].([]any); len(raw) == 0 {
		a.cleanupFailedNewSession(sess.ID(), state)
		return NewSessionResponse{}, a.authRequired()
	}
	if stateErr != nil && IsAuthFailure(stateErr) {
		a.cleanupFailedNewSession(sess.ID(), state)
		return NewSessionResponse{}, a.authRequired()
	}
	var cfg sessionConfiguration
	if stateErr != nil {
		err = stateErr
	} else {
		cfg, err = getSessionConfiguration(proc, state, models, true)
	}
	if err != nil {
		a.cleanupFailedNewSession(sess.ID(), state)
		if ae := MaybeAuthRequiredError(err, a.authSupport()); ae != nil {
			return NewSessionResponse{}, ae
		}
		return NewSessionResponse{}, ErrInternal(map[string]any{}, messageOf(err))
	}

	// quietStartup suppresses the startup block but not the update notice: it is high-signal and actionable.
	quietStartup := GetQuietStartup(req.Cwd)
	checkForUpdates := !updateLookupOff(a.piArgs) && UpdateCheckEnabled()
	if a.updateNotice != nil {
		checkForUpdates = true // a test seam overrides the environment
	}
	// Each probe blocks session/new, so skip `pig version` when nothing will show it.
	piVersion := ""
	if !quietStartup || checkForUpdates {
		piVersion = pigVersionHeader(a.pigCommand())
	}
	updateNotice := ""
	if checkForUpdates {
		if a.updateNotice != nil {
			updateNotice = a.updateNotice()
		} else if piVersion != "" {
			updateNotice = buildUpdateNoticeFor(piVersion)
		}
	}
	prelude := ""
	switch {
	case !quietStartup:
		prelude = BuildStartupInfo(req.Cwd, piCommands, piVersion, updateNotice)
	case updateNotice != "":
		prelude = updateNotice + "\n"
	}
	if prelude != "" {
		sess.SetStartupInfo(prelude)
	}

	var startup any
	if prelude != "" {
		startup = prelude
	}
	resp := NewSessionResponse{SessionID: sess.ID(), ConfigOptions: cfg.ConfigOptions, Modes: cfg.Modes,
		Meta: map[string]any{"piAcp": map[string]any{"startupInfo": startup}}}

	// Sent after the response: some clients ignore notifications for a session id they have not seen.
	a.defer_(func() { sess.Announce(nil) })
	a.defer_(a.commandsTask(sess, piCommands, enableSkills))
	return resp, nil
}

// Authenticate is a successful no-op: sign-in is the terminal login (`pig-acp --terminal-login`).
func (a *Agent) Authenticate(req AuthenticateRequest) error { return nil }

// Cancel aborts the running turn of a live session; unknown ids are ignored, never restored.
func (a *Agent) Cancel(sessionID string) error {
	s := a.sessions.MaybeGet(sessionID)
	if s == nil {
		return nil
	}
	return s.Cancel()
}

// ListSessions lists the PiG sessions on disk, scoped to a cwd (the request's, else the last used:
// Zed sends none, and pi's /resume picker is project scoped).
func (a *Agent) ListSessions(req ListSessionsRequest) (ListSessionsResponse, error) {
	all := ListPiSessions()
	cwd := a.getLastCwd()
	if req.Cwd != nil {
		cwd = *req.Cwd
	}
	filtered := all
	if cwd != "" {
		filtered = nil
		for _, s := range all {
			if s.Cwd == cwd {
				filtered = append(filtered, s)
			}
		}
	}
	start := 0
	if req.Cursor != nil && *req.Cursor != "" {
		if n, ok := parseIntPrefix(*req.Cursor); ok && n > 0 {
			start = n
		}
	}
	end := start + listPageSize
	if start > len(filtered) {
		start = len(filtered)
	}
	if end > len(filtered) {
		end = len(filtered)
	}
	sessions := []SessionInfo{}
	for _, s := range filtered[start:end] {
		sessions = append(sessions, SessionInfo{SessionID: s.SessionID, Cwd: s.Cwd, Title: s.Title, UpdatedAt: s.UpdatedAt})
	}
	var next *string
	if start+listPageSize < len(filtered) {
		n := strconv.Itoa(start + listPageSize)
		next = &n
	}
	return ListSessionsResponse{Sessions: sessions, NextCursor: next, Meta: map[string]any{}}, nil
}

var intPrefix = regexp.MustCompile(`^\s*[+-]?\d+`)

// parseIntPrefix is Number.parseInt(s, 10) without the NaN: ok is false for no digits.
func parseIntPrefix(s string) (int, bool) {
	m := intPrefix.FindString(s)
	if m == "" {
		return 0, false
	}
	n, err := strconv.Atoi(strings.TrimSpace(m))
	return n, err == nil
}

func (a *Agent) send(sessionID string, u Update) error { return a.conn.SessionUpdate(sessionID, u) }

// LoadSession reattaches to a stored session and replays its history.
func (a *Agent) LoadSession(req LoadSessionRequest) (LoadSessionResponse, error) {
	if !filepath.IsAbs(req.Cwd) {
		return LoadSessionResponse{}, ErrInvalidParams(nil, "cwd must be an absolute path: "+req.Cwd)
	}
	// A client that reloads a live session gets a fresh child, and its commands advertised again.
	a.sessions.Close(req.SessionID)
	a.setLastCwd(req.Cwd)
	stored := a.findStoredSession(req.SessionID)
	if stored == nil {
		return LoadSessionResponse{}, ErrInvalidParams(nil, "Unknown sessionId: "+req.SessionID)
	}
	enableSkills := GetEnableSkillCommands(req.Cwd)
	sess, err := a.restoreSession(req.SessionID, req.Cwd, req.McpServers, false)
	if err != nil {
		return LoadSessionResponse{}, err
	}
	proc := sess.Proc()
	cfg, err := getSessionConfiguration(proc, nil, nil, false)
	if err != nil {
		// The restored child is closed; the stored history and map entry stay as they were.
		a.closeIfCurrent(sess)
		return LoadSessionResponse{}, err
	}
	a.store.Upsert(StoredSession{SessionID: req.SessionID, Cwd: req.Cwd, SessionFile: stored.sessionFile})

	data, err := proc.GetMessages()
	if err != nil {
		a.closeIfCurrent(sess)
		return LoadSessionResponse{}, err
	}
	messages, _ := data["messages"].([]any)
	if err := a.replayHistory(sess.ID(), req.Cwd, messages); err != nil {
		a.closeIfCurrent(sess)
		return LoadSessionResponse{}, err
	}
	sess.Announce(messages)

	a.defer_(a.commandsTask(sess, listPiCommands(proc), enableSkills))
	return LoadSessionResponse{ConfigOptions: cfg.ConfigOptions, Modes: cfg.Modes,
		Meta: map[string]any{"piAcp": map[string]any{"startupInfo": nil}}}, nil
}

func (a *Agent) replayMessage(sessionID, cwd string, m map[string]any, raw any) error {
	role := jsStr(m["role"], "")
	if role == "user" || role == "custom" {
		if role == "user" {
			if text := NormalizePiMessageText(m["content"]); text != "" {
				if err := a.send(sessionID, textChunk("user_message_chunk", text)); err != nil {
					return err
				}
			}
		}
		if custom := DisplayedCustomMessageText(m); custom != "" {
			return a.send(sessionID, textChunk("agent_message_chunk", custom))
		}
		return nil
	}
	if role == "assistant" {
		if text := NormalizePiAssistantText(m["content"]); text != "" {
			return a.send(sessionID, textChunk("agent_message_chunk", text))
		}
	}
	return nil
}

// replayHistory replays messages, supplying replayed toolResult calls with the arguments stored
// on the assistant message's toolCall block with the same id.
func (a *Agent) replayHistory(sessionID, cwd string, messages []any) error {
	toolInputs := map[string]any{}
	for _, item := range messages {
		m := asObject(item)
		if m == nil {
			continue
		}
		if jsStr(m["role"], "") == "assistant" {
			if blocks, ok := m["content"].([]any); ok {
				for _, b := range blocks {
					block := asObject(b)
					if block != nil && block["type"] == "toolCall" {
						if id, ok := block["id"].(string); ok {
							toolInputs[id] = block["arguments"]
						}
					}
				}
			}
		}
		if err := a.replayMessageWithInputs(sessionID, cwd, m, item, toolInputs); err != nil {
			return err
		}
	}
	return nil
}

func (a *Agent) replayMessageWithInputs(sessionID, cwd string, m map[string]any, raw any, toolInputs map[string]any) error {
	if jsStr(m["role"], "") != "toolResult" {
		return a.replayMessage(sessionID, cwd, m, raw)
	}
	toolName := jsStr(m["toolName"], "tool")
	id := newUUID()
	if v, ok := m["toolCallId"]; ok && v != nil {
		id = jsString(v)
	}
	toolInput := toolInputs[id]
	isError := truthy(m["isError"])
	status := "completed"
	if isError {
		status = "failed"
	}
	if IsBashTool(toolName) {
		text := BashResultText(m)
		title := toolName
		if c, ok := BashCommand(toolInput); ok {
			title = c
		} else if c, ok := BashCommand(m); ok {
			title = c
		}
		if err := a.send(sessionID, Update{"sessionUpdate": "tool_call", "toolCallId": id, "title": title, "kind": "execute",
			"status": status, "rawInput": toolInput, "content": BashTerminalContent(id), "_meta": BashTerminalInfoMeta(id, cwd)}); err != nil {
			return err
		}
		meta := map[string]any{}
		if text != "" {
			for k, v := range BashTerminalOutputMeta(id, text) {
				meta[k] = v
			}
		}
		for k, v := range BashTerminalExitMeta(id, BashExitCode(m, isError)) {
			meta[k] = v
		}
		return a.send(sessionID, Update{"sessionUpdate": "tool_call_update", "toolCallId": id, "status": status, "_meta": meta})
	}
	locations := toToolCallLocations(toolName, toolInput, cwd, 0)
	if err := a.send(sessionID, Update{"sessionUpdate": "tool_call", "toolCallId": id, "title": toolName, "kind": toToolKind(toolName),
		"status": status, "locations": locations, "rawInput": toolInput, "rawOutput": raw}); err != nil {
		return err
	}
	var content any
	if text := ToolResultToText(m); text != "" {
		content = textContent(text)
	}
	return a.send(sessionID, Update{"sessionUpdate": "tool_call_update", "toolCallId": id, "status": status, "content": content, "rawOutput": raw})
}

// DeleteSession removes a session file; unknown ids succeed (session/delete is idempotent).
// A running session is stopped first so its turn ends and only its own process exits.
func (a *Agent) DeleteSession(req DeleteSessionRequest) (map[string]any, error) {
	a.restoreMu.Lock()
	a.sessions.Close(req.SessionID)
	a.restoreMu.Unlock()
	stored := a.store.Get(req.SessionID)
	ps := FindPiSession(req.SessionID)
	if stored == nil && ps == nil {
		return map[string]any{}, nil
	}
	file := ""
	if stored != nil {
		file = stored.SessionFile
	} else if ps != nil {
		file = ps.SessionFile
	}
	if file != "" {
		_ = os.Remove(file) // best effort
	}
	a.store.Delete(req.SessionID)
	return map[string]any{}, nil
}

// CloseSession closes a live session's child and ends its pending turns as cancelled.
func (a *Agent) CloseSession(req CloseSessionRequest) (map[string]any, error) {
	a.sessions.Close(req.SessionID)
	return map[string]any{}, nil
}

// ExtMethod serves ACP extension methods (the `_session/steering` extension).
func (a *Agent) ExtMethod(method string, params map[string]any) (map[string]any, error) {
	if method == "_session/steering" {
		return a.steering(params)
	}
	return nil, ErrMethodNotFound(method)
}

// UnstableSetSessionModel selects a model (session/set_model).
func (a *Agent) UnstableSetSessionModel(req SetSessionModelRequest) error {
	sess, err := a.restoreSession(req.SessionID, "", nil, true)
	if err != nil {
		return err
	}
	if err := setSessionModel(sess.Proc(), req.ModelID); err != nil {
		return err
	}
	if _, err := a.emitConfigOptionsUpdate(sess.ID(), sess.Proc()); err != nil {
		return err
	}
	sess.PublishContextUsage()
	return nil
}

// SetSessionMode maps a mode id to a thinking level.
func (a *Agent) SetSessionMode(req SetSessionModeRequest) (map[string]any, error) {
	sess, err := a.restoreSession(req.SessionID, "", nil, true)
	if err != nil {
		return nil, err
	}
	mode, ok := req.ModeID.(string)
	if !ok || mode == "" {
		return nil, ErrInvalidParams(nil, "Expected nonempty string modeId")
	}
	if err := sess.Proc().SetThinkingLevel(mode); err != nil {
		return nil, err
	}
	if _, err := a.emitConfigOptionsUpdate(sess.ID(), sess.Proc()); err != nil {
		return nil, err
	}
	return map[string]any{}, nil
}

// SetSessionConfigOption changes the model or the thinking level.
func (a *Agent) SetSessionConfigOption(req SetSessionConfigOptionRequest) (SetSessionConfigOptionResponse, error) {
	sess, err := a.restoreSession(req.SessionID, "", nil, true)
	if err != nil {
		return SetSessionConfigOptionResponse{}, err
	}
	value, ok := req.Value.(string)
	if !ok {
		return SetSessionConfigOptionResponse{}, ErrInvalidParams(nil, "Expected string value for config option: "+req.ConfigID)
	}
	modelChanged := false
	switch req.ConfigID {
	case modelConfigID:
		if err := setSessionModel(sess.Proc(), value); err != nil {
			return SetSessionConfigOptionResponse{}, err
		}
		modelChanged = true
	case thoughtLevelConfigID:
		if value == "" {
			return SetSessionConfigOptionResponse{}, ErrInvalidParams(nil, "Expected nonempty thinking level")
		}
		if err := sess.Proc().SetThinkingLevel(value); err != nil {
			return SetSessionConfigOptionResponse{}, err
		}
	default:
		return SetSessionConfigOptionResponse{}, ErrInvalidParams(nil, "Unknown config option: "+req.ConfigID)
	}
	opts, err := a.emitConfigOptionsUpdate(sess.ID(), sess.Proc())
	if err != nil {
		return SetSessionConfigOptionResponse{}, err
	}
	// A different model can mean a different context window: refresh it now.
	if modelChanged {
		sess.PublishContextUsage()
	}
	return SetSessionConfigOptionResponse{ConfigOptions: opts}, nil
}

// FindChangelog looks for a CHANGELOG.md beside the pig installation: next to the executable or
// one directory up (bin/pig with a CHANGELOG.md at the root). "" when there is none. PiG binaries
// carry no changelog of their own, so this is only found for installs that ship one.
func FindChangelog(pigExecutable string) string {
	path := pirpc.Command(pigExecutable)
	if !strings.ContainsAny(path, `/\`) {
		p, err := exec.LookPath(path)
		if err != nil {
			return ""
		}
		path = p
	}
	resolved, err := filepath.EvalSymlinks(path)
	if err != nil {
		return ""
	}
	dir := filepath.Dir(resolved)
	for _, root := range []string{filepath.Dir(dir), dir} {
		p := filepath.Join(root, "CHANGELOG.md")
		if st, err := os.Stat(p); err == nil && st.Mode().IsRegular() {
			return p
		}
	}
	return ""
}

func timeNowUTC() time.Time { return time.Now().UTC() }
