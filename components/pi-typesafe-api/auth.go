package pitypesafe

import (
	"encoding/json"
	"os"
	"path/filepath"
	"time"
)

const authVersion = 1

// AuthRejectionTTL is how long a stored 401 vetoes the key. The next request proves the key again once the
// window passes, so one refusal cannot disable judgments for good.
const AuthRejectionTTL = 15 * time.Minute

// AuthStatus is the explicit auth breaker state for one backend.
type AuthStatus string

// The auth breaker states.
const (
	AuthMissing          AuthStatus = "missing"
	AuthUnusable         AuthStatus = "unusable"
	AuthRejected         AuthStatus = "rejected"
	AuthRejectionExpired AuthStatus = "rejection_expired"
	AuthUnverified       AuthStatus = "unverified"
	AuthVerified         AuthStatus = "verified"
)

// IsKeyRejection reports whether an HTTP status refuses the key itself. Only HTTP 401 does; a 403 refuses
// one request (insufficient permissions, a guardrail block, a moderation flag, or a provider cap).
func IsKeyRejection(status int) bool { return status == 401 }

// AuthFailure is the last request that degraded TypeSafe, with no upstream body, header, key, or submitted state.
type AuthFailure struct {
	Code    ErrorCode `json:"code"`
	Status  int       `json:"status,omitempty"`
	Message string    `json:"message"`
	At      string    `json:"at"`
}

// AuthRecord is the persisted per-backend auth record.
type AuthRecord struct {
	VerifiedAt  string       `json:"verifiedAt,omitempty"`
	LastFailure *AuthFailure `json:"lastFailure,omitempty"`
}

// AuthEvent is an input to TransitionAuthRecord.
type AuthEvent struct {
	// Type is "verified", "failed", or "cleared".
	Type    string
	At      string
	Failure *AuthFailure
}

// TransitionAuthRecord is the single-writer pure transition reducer for one backend's persisted auth record.
func TransitionAuthRecord(record AuthRecord, event AuthEvent) AuthRecord {
	switch event.Type {
	case "verified":
		return AuthRecord{VerifiedAt: event.At}
	case "failed":
		return AuthRecord{VerifiedAt: record.VerifiedAt, LastFailure: event.Failure}
	case "cleared":
		return AuthRecord{}
	}
	return record
}

// AuthState is the whole answer to "is Jev actually available right now": which key is in effect, whether it
// has been accepted, and the last failure that degraded it. Consumers must consult it instead of treating their
// own consent flag as proof that judgments will happen.
type AuthState struct {
	// Backend is the value the caller passed (nil means the default).
	Backend any
	// Status is the explicit auth breaker state derived from key presence, persisted record, and the rejection window.
	Status AuthStatus
	Kind   KeyKind
	Source KeySource
	// Path is where the key would be read from.
	Path string
	// Reason says why a stored key cannot be used.
	Reason string
	// KeyName is a short label for the key source: TYPESAFE_API_KEY, OPENROUTER_API_KEY, /typesafe login, no key, unusable key.
	KeyName string
	// Verified is true when the key in effect was accepted by the backend.
	Verified   bool
	VerifiedAt string
	// LastFailure is cleared by the next successful request.
	LastFailure *AuthFailure
	// Usable means a key is present and no fresh 401 rejection stands against it. False means judgments will fail.
	Usable bool
}

// AuthOptions selects the state file and backend.
type AuthOptions struct {
	Path    string
	Backend any
}

// AuthWriteOptions target one backend's record and optionally another state file.
type AuthWriteOptions struct {
	Backend any
	Path    string
}

// AuthStatePath is the auth-state file: one small, owner-only record that outlives the process that wrote it.
func AuthStatePath() string { return filepath.Join(TypeSafeDir(), "auth-state.json") }

type authFile struct {
	Version  int                   `json:"version"`
	Backends map[string]AuthRecord `json:"backends"`
}

var errorCodes = map[ErrorCode]bool{CodeConfiguration: true, CodeValidation: true, CodeBudget: true, CodeAborted: true, CodeTimeout: true, CodeHTTP: true, CodeConnection: true, CodeResponse: true}

func parseAuthRecord(raw any) AuthRecord {
	obj, ok := raw.(map[string]any)
	if !ok {
		return AuthRecord{}
	}
	var out AuthRecord
	if v, ok := obj["verifiedAt"].(string); ok && utf16Len(v) <= 40 {
		out.VerifiedAt = v
	}
	if failure, ok := obj["lastFailure"].(map[string]any); ok {
		code, _ := failure["code"].(string)
		message, messageOK := failure["message"].(string)
		at, _ := failure["at"].(string)
		if errorCodes[ErrorCode(code)] && messageOK && at != "" && utf16Len(at) <= 40 {
			f := &AuthFailure{Code: ErrorCode(code), Message: truncateUTF16(message, 300), At: at}
			if s, ok := failure["status"].(float64); ok && s == float64(int64(s)) && s >= -(1<<53) && s <= 1<<53-1 {
				f.Status = int(s)
			}
			out.LastFailure = f
		}
	}
	return out
}

func isNonEmptyRecord(r AuthRecord) bool { return r.VerifiedAt != "" || r.LastFailure != nil }

func readStateMap(path string) map[string]AuthRecord {
	out := map[string]AuthRecord{}
	data, err := os.ReadFile(path)
	if err != nil {
		return out
	}
	var parsed any
	if json.Unmarshal(data, &parsed) != nil {
		return out
	}
	obj, ok := parsed.(map[string]any)
	if !ok {
		return out
	}
	if backends, ok := obj["backends"].(map[string]any); ok {
		for id, entry := range backends {
			record := parseAuthRecord(entry)
			if isNonEmptyRecord(record) {
				out[id] = record
			}
		}
	}
	// Pre-per-backend files hold top-level verifiedAt/lastFailure; heal them into DEFAULT_BACKEND on read.
	if _, present := out[DefaultBackend]; !present {
		legacy := parseAuthRecord(obj)
		if isNonEmptyRecord(legacy) {
			out[DefaultBackend] = legacy
		}
	}
	return out
}

// writeStateMap is owner-only, atomic, and best-effort: an unwritable auth record never changes how a request behaves.
func writeStateMap(path string, backends map[string]AuthRecord) {
	body, err := json.MarshalIndent(authFile{Version: authVersion, Backends: backends}, "", "  ")
	if err != nil {
		return
	}
	_ = writeOwnerOnly(path, append(body, '\n'))
}

func truncateUTF16(s string, n int) string {
	if utf16Len(s) <= n {
		return s
	}
	count := 0
	for i, r := range s {
		w := 1
		if r >= 0x10000 {
			w = 2
		}
		if count+w > n {
			return s[:i]
		}
		count += w
	}
	return s
}

type rejectionState int

const (
	rejectionNone rejectionState = iota
	rejectionFresh
	rejectionExpired
)

func rejectionOf(failure *AuthFailure, now time.Time) rejectionState {
	if failure == nil || failure.Code != CodeHTTP || !IsKeyRejection(failure.Status) {
		return rejectionNone
	}
	at, err := time.Parse(time.RFC3339Nano, failure.At)
	if err != nil {
		// A timestamp this code cannot read cannot prove the rejection is current, so it counts as spent.
		return rejectionExpired
	}
	if now.Sub(at) < AuthRejectionTTL {
		return rejectionFresh
	}
	return rejectionExpired
}

func evaluateAuth(situation KeySituation, record AuthRecord, now time.Time) (AuthStatus, bool, bool) {
	rejection := rejectionOf(record.LastFailure, now)
	var status AuthStatus
	switch {
	case situation.Kind == KeyMissing || situation.Kind == KeyNotRequired:
		status = AuthMissing
	case situation.Kind == KeyUnusable:
		status = AuthUnusable
	case rejection == rejectionFresh:
		status = AuthRejected
	case rejection == rejectionExpired:
		status = AuthRejectionExpired
	case record.VerifiedAt == "":
		status = AuthUnverified
	default:
		status = AuthVerified
	}
	usable := status != AuthMissing && status != AuthUnusable && status != AuthRejected
	verified := record.VerifiedAt != "" && rejection != rejectionFresh
	return status, usable, verified
}

// GetAuthState adds the key situation, the last outcome, and the clock up for a valid backend. An invalid
// backend returns the same configuration error as ResolveBackend, so validate a user-supplied endpoint with
// ResolveBackend first.
func GetAuthState(opts AuthOptions) (AuthState, error) {
	path := opts.Path
	if path == "" {
		path = AuthStatePath()
	}
	backend := opts.Backend
	if backend == nil {
		backend = DefaultBackend
	}
	config, err := ResolveBackend(backend)
	if err != nil {
		return AuthState{}, err
	}
	id, err := CredentialID(backend)
	if err != nil {
		return AuthState{}, err
	}
	if config.Local {
		stored := readStateMap(path)[id]
		if config.Name == BackendOwnModel {
			return AuthState{
				Backend:     backend,
				Status:      AuthVerified,
				Kind:        KeyNotRequired,
				Path:        CredentialsPath(),
				KeyName:     "no key needed",
				Verified:    true,
				VerifiedAt:  stored.VerifiedAt,
				LastFailure: stored.LastFailure,
				Usable:      true,
			}, nil
		}
		ready, modelDir, diagnostic := WardenS1Ready()
		status := AuthMissing
		kind := KeyMissing
		keyName := "no local model"
		if ready {
			status = AuthVerified
			kind = KeyLocal
			if os.Getenv(MockWeightsEnv) == "1" {
				keyName = "local daemon (mock weights)"
			} else {
				keyName = "local daemon (no key)"
			}
		}
		state := AuthState{
			Backend:     backend,
			Status:      status,
			Kind:        kind,
			Path:        modelDir,
			KeyName:     keyName,
			Verified:    ready,
			VerifiedAt:  stored.VerifiedAt,
			LastFailure: stored.LastFailure,
			Usable:      ready,
		}
		if !ready {
			state.Reason = diagnostic
		}
		return state, nil
	}
	situation, err := KeySituationFor(backend)
	if err != nil {
		return AuthState{}, err
	}
	stored := readStateMap(path)[id]
	status, usable, verified := evaluateAuth(situation, stored, time.Now())
	var source KeySource
	switch situation.Kind {
	case KeyEnvironment:
		source = SourceEnvironment
	case KeyStored:
		source = SourceStored
	}
	state := AuthState{
		Backend:     backend,
		Status:      status,
		Kind:        situation.Kind,
		Source:      source,
		Path:        CredentialsPath(),
		KeyName:     KeySourceLabel(situation),
		Verified:    verified,
		VerifiedAt:  stored.VerifiedAt,
		LastFailure: stored.LastFailure,
		Usable:      usable,
	}
	if situation.Kind == KeyUnusable {
		state.Path = situation.Path
		state.Reason = situation.Reason
	}
	return state, nil
}

func authTarget(options []AuthWriteOptions) (any, string) {
	if len(options) == 0 {
		return nil, ""
	}
	return options[0].Backend, options[0].Path
}

// RecordAuthVerified records that the key was accepted: login verification, or any successful request. It clears the last failure.
func RecordAuthVerified(at time.Time, options ...AuthWriteOptions) {
	backend, path := authTarget(options)
	if path == "" {
		path = AuthStatePath()
	}
	id, err := CredentialID(backend)
	if err != nil {
		return
	}
	state := readStateMap(path)
	state[id] = TransitionAuthRecord(state[id], AuthEvent{Type: "verified", At: isoTime(at)})
	writeStateMap(path, state)
}

// RecordAuthFailure records the failure that degraded a backend. The verification timestamp is kept so a recovered key stays known.
func RecordAuthFailure(err *IntegrationError, at time.Time, options ...AuthWriteOptions) {
	backend, path := authTarget(options)
	if path == "" {
		path = AuthStatePath()
	}
	id, errCred := CredentialID(backend)
	if errCred != nil {
		return
	}
	state := readStateMap(path)
	failure := &AuthFailure{Code: err.Code, Status: err.Status, Message: err.Message, At: isoTime(at)}
	state[id] = TransitionAuthRecord(state[id], AuthEvent{Type: "failed", Failure: failure})
	writeStateMap(path, state)
}

// ClearAuthState forgets verification and degradation: it removes the whole file with no argument, or clears
// only the named backend's entry (a BackendSpec or an AuthWriteOptions).
func ClearAuthState(options ...any) {
	path := AuthStatePath()
	var backend any
	hasBackend := false
	for _, option := range options {
		switch v := option.(type) {
		case nil:
		case string:
			backend, hasBackend = v, true
		case AuthWriteOptions:
			if v.Path != "" {
				path = v.Path
			}
			if v.Backend != nil {
				backend, hasBackend = v.Backend, true
			}
		case *AuthWriteOptions:
			if v != nil {
				if v.Path != "" {
					path = v.Path
				}
				if v.Backend != nil {
					backend, hasBackend = v.Backend, true
				}
			}
		default:
			if _, ok := endpointFields(option); ok {
				backend, hasBackend = option, true
			}
		}
	}
	if !hasBackend {
		_ = os.Remove(path)
		return
	}
	id, err := CredentialID(backend)
	if err != nil {
		return
	}
	state := readStateMap(path)
	if _, present := state[id]; !present {
		return
	}
	next := TransitionAuthRecord(state[id], AuthEvent{Type: "cleared"})
	if !isNonEmptyRecord(next) {
		delete(state, id)
	} else {
		state[id] = next
	}
	if len(state) == 0 {
		_ = os.Remove(path)
	} else {
		writeStateMap(path, state)
	}
}

func isoTime(t time.Time) string { return t.UTC().Format("2006-01-02T15:04:05.000Z") }

// AuthLevel is the severity of an AuthReport.
type AuthLevel string

// The levels: error when judgments will fail or the key was rejected, warning when the key is unverified or its
// rejection has expired, else ok.
const (
	LevelOK      AuthLevel = "ok"
	LevelWarning AuthLevel = "warning"
	LevelError   AuthLevel = "error"
)

// AuthReport is one line plus a level, so a status command, a headless log, or a consumer's own status line
// can call out a degraded state instead of reporting "enabled".
type AuthReport struct {
	Level AuthLevel
	Text  string
}

// DescribeAuth turns a state into a level and one safe line.
func DescribeAuth(state AuthState) (AuthReport, error) {
	config, err := ResolveBackend(state.Backend)
	if err != nil {
		return AuthReport{}, err
	}
	since := ""
	if f := state.LastFailure; f != nil {
		since = " Last failure: " + f.Message
		if f.At != "" {
			since += " (" + f.At + ")"
		}
	}
	if config.Local {
		if config.Name == BackendOwnModel || config.Host == "" {
			return AuthReport{LevelOK, config.Label + ": no key needed; judgments use the model PiG is configured with." + since}, nil
		}
		if state.Status == AuthMissing || (state.Status == "" && !state.Usable) {
			detail := ""
			if state.Reason != "" {
				detail = " (" + state.Reason + ")"
			}
			return AuthReport{LevelError, config.Label + ": not ready" + detail + " — run /typesafe model download to install local weights." + since}, nil
		}
		return AuthReport{LevelOK, config.Label + ": " + state.KeyName + " (ready)." + since}, nil
	}
	label := config.Label + " key"
	status := state.Status
	if status == "" {
		switch {
		case state.Kind == KeyMissing:
			status = AuthMissing
		case state.Kind == KeyUnusable:
			status = AuthUnusable
		case !state.Usable:
			status = AuthRejected
		case !state.Verified:
			status = AuthUnverified
		default:
			status = AuthVerified
		}
	}
	switch status {
	case AuthMissing:
		login := "/typesafe login"
		if config.Name != "" && config.Name != DefaultBackend {
			login += " " + config.Name
		}
		how := "a key is configured (" + login + " or " + config.KeyEnv + ")"
		return AuthReport{LevelError, label + ": missing — every Jev judgment will fail until " + how + "." + since}, nil
	case AuthUnusable:
		reason := state.Reason
		if reason == "" {
			reason = "unknown reason"
		}
		return AuthReport{LevelError, label + ": unusable (" + reason + ") — judgments will fail until the key is fixed." + since}, nil
	case AuthRejected:
		return AuthReport{LevelError, label + ": " + state.KeyName + " was rejected." + since}, nil
	case AuthRejectionExpired:
		at := ""
		if state.LastFailure != nil {
			at = " at " + state.LastFailure.At
		}
		return AuthReport{LevelWarning, label + ": " + state.KeyName + " was rejected" + at + "; that rejection expired, so the next request proves the key."}, nil
	case AuthUnverified:
		return AuthReport{LevelWarning, label + ": " + state.KeyName + " (not verified yet — the first request proves it)." + since}, nil
	case AuthVerified:
		verified := "verified"
		if state.VerifiedAt != "" {
			verified += " " + state.VerifiedAt
		}
		return AuthReport{LevelOK, label + ": " + state.KeyName + " (" + verified + ")." + since}, nil
	}
	return AuthReport{LevelOK, label + ": " + state.KeyName + "." + since}, nil
}
