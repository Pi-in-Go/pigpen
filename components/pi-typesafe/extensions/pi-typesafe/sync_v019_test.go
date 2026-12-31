package pi_typesafe_test

import (
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	pitypesafe "github.com/MichaelKinsy/pigpen/components/pi-typesafe-api"
	pi_typesafe "github.com/MichaelKinsy/pigpen/components/pi-typesafe/extensions/pi-typesafe"
)

func rigWithEnv(t *testing.T, env map[string]string) *rig {
	t.Helper()
	return newRig(t, func(*pi_typesafe.Options) {
		for name, value := range env {
			t.Setenv(name, value)
		}
	})
}

func (r *rig) lastURL() string {
	r.mu.Lock()
	defer r.mu.Unlock()
	if len(r.urls) == 0 {
		return ""
	}
	return r.urls[len(r.urls)-1]
}

func (r *rig) lastBody() string {
	r.mu.Lock()
	defer r.mu.Unlock()
	if len(r.bodies) == 0 {
		return ""
	}
	return r.bodies[len(r.bodies)-1]
}

func (r *rig) urlsSince(n int) []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]string(nil), r.urls[n:]...)
}

func storedKeys(t *testing.T, agentDir string) []string {
	t.Helper()
	path := filepath.Join(agentDir, "pi-typesafe", "auth.json")
	data, err := os.ReadFile(path)
	if err != nil {
		return nil
	}
	var stored struct {
		Keys map[string]string `json:"keys"`
	}
	if err := json.Unmarshal(data, &stored); err != nil {
		t.Fatalf("auth.json: %v", err)
	}
	var keys []string
	for k := range stored.Keys {
		keys = append(keys, k)
	}
	return keys
}

func TestBackendRoutingFromEnvironment(t *testing.T) {
	r := rigWithEnv(t, map[string]string{"PI_TYPESAFE_BACKEND": "openrouter", "PI_TYPESAFE_ENABLED": "1", "OPENROUTER_API_KEY": "or_fake_key_0123456789abcdef"})
	r.command("status")
	line := r.lastNotice()
	if !strings.Contains(line, "OpenRouter backend: openrouter.ai") || !strings.Contains(line, `model "typesafe/jev-1.13"`) ||
		!strings.Contains(line, "key from OPENROUTER_API_KEY") || strings.Contains(line, "api.typesafe.ai and may incur charges") {
		t.Fatalf("status = %s", line)
	}
	if _, failure := r.tool(nil); failure != "" {
		t.Fatalf("tool: %q", failure)
	}
	if got := r.lastURL(); !strings.HasPrefix(got, "https://openrouter.ai/api/alpha/decisions") {
		t.Fatalf("url = %s", got)
	}
	if strings.Contains(r.lastURL(), "api.typesafe.ai") {
		t.Fatalf("url = %s", r.lastURL())
	}
}

func TestModelOverrideIsNamedInConsentStatusAndRequest(t *testing.T) {
	r := rigWithEnv(t, map[string]string{"PI_TYPESAFE_BACKEND": "openrouter", "PI_TYPESAFE_MODEL": "jev-1.14", "PI_TYPESAFE_ENABLED": "1", "OPENROUTER_API_KEY": "or_fake_key_0123456789abcdef"})
	if _, failure := r.tool(nil); failure != "" {
		t.Fatalf("tool: %q", failure)
	}
	var body struct {
		Model string `json:"model"`
	}
	_ = json.Unmarshal([]byte(r.lastBody()), &body)
	if body.Model != "typesafe/jev-1.14" {
		t.Fatalf("sent model = %q", body.Model)
	}
	before := r.confirmations
	r.command("enable")
	if r.confirmations != before+1 {
		t.Fatal("enable must confirm")
	}
	dialog := r.confirmBodies[len(r.confirmBodies)-1]
	if !strings.Contains(dialog, `as model "typesafe/jev-1.14"`) {
		t.Fatalf("consent = %s", dialog)
	}
	r.command("status")
	line := r.lastNotice()
	if strings.Count(line, "typesafe/jev-1.14") != 1 || strings.Contains(line, "  ") {
		t.Fatalf("status = %s", line)
	}
}

func TestModelOverrideOnDefaultBackendNamesModel(t *testing.T) {
	r := rigWithEnv(t, map[string]string{"PI_TYPESAFE_MODEL": "jev-1.14", "TYPESAFE_API_KEY": "offline-test-key", "PI_TYPESAFE_ENABLED": "1"})
	if _, failure := r.tool(nil); failure != "" {
		t.Fatalf("tool: %q", failure)
	}
	if !strings.Contains(r.lastBody(), `"model":"jev-1.14"`) {
		t.Fatalf("body = %s", r.lastBody())
	}
	r.command("enable")
	if !strings.Contains(r.confirmBodies[len(r.confirmBodies)-1], `as model "jev-1.14"`) {
		t.Fatalf("consent = %s", r.confirmBodies[len(r.confirmBodies)-1])
	}
	// With both variables unset the fixed consent sentence is byte-identical to before.
	r2 := rigWithEnv(t, map[string]string{"TYPESAFE_API_KEY": "offline-test-key", "PI_TYPESAFE_ENABLED": "1"})
	r2.command("enable")
	if r2.confirmBodies[0] != pi_typesafe.Disclosure("typesafe") || r2.confirmTitles[0] != "Enable TypeSafe for this session?" {
		t.Fatalf("default consent = %q (%q)", r2.confirmBodies[0], r2.confirmTitles[0])
	}
}

func TestInvalidBackendFailsLoudlyAndDeclinesCommands(t *testing.T) {
	for _, name := range []string{"open-router", "toString", "constructor", "__proto__", "hasOwnProperty"} {
		t.Run(name, func(t *testing.T) {
			r := rigWithEnv(t, map[string]string{"PI_TYPESAFE_BACKEND": name, "PI_TYPESAFE_ENABLED": "1", "TYPESAFE_API_KEY": "offline-test-key"})
			if !r.host.tools["typesafe_evaluate"] || !r.host.cmds["typesafe"] {
				t.Fatal("the extension must still load its tool and command")
			}
			r.command("status")
			line := r.lastNotice()
			if !strings.Contains(line, "PI_TYPESAFE_BACKEND is invalid") || !strings.Contains(line, `Unknown judgment backend "`+name+`"`) || strings.Contains(line, "Model:") || strings.Contains(line, "  ") {
				t.Fatalf("status = %s", line)
			}
			if _, failure := r.tool(nil); !strings.Contains(failure, `Unknown judgment backend "`+name+`"`) {
				t.Fatalf("tool failure = %q", failure)
			}
			beforeConfirm := r.confirmations
			for _, action := range []string{"enable", "setup", "test", "playground", "login", "logout"} {
				r.command(action)
				msg := r.lastNotice()
				if !strings.Contains(msg, "PI_TYPESAFE_BACKEND") || !strings.Contains(msg, `Unknown judgment backend "`+name+`"`) {
					t.Fatalf("%s: %s", action, msg)
				}
			}
			if r.confirmations != beforeConfirm || r.network.Load() != 0 {
				t.Fatalf("invalid backend must not confirm or send: confirms=%d network=%d", r.confirmations, r.network.Load())
			}
		})
	}
}

func TestLoginLogoutActOnPerBackendStore(t *testing.T) {
	r := rigWithEnv(t, map[string]string{"PI_TYPESAFE_BACKEND": "openrouter"})
	r.customResult = "ts_live_key_0123456789abcdef"
	r.command("login typesafe")
	if r.modelList.Load() != 1 || !strings.Contains(r.lastNotice(), "TypeSafe key verified (1 model available) and saved to") {
		t.Fatalf("typesafe login: %s (models=%d)", r.lastNotice(), r.modelList.Load())
	}
	if keys := storedKeys(t, r.agentDir); len(keys) != 1 || keys[0] != "typesafe" {
		t.Fatalf("stored keys = %v", keys)
	}
	// No backend named: the session's own backend, proved with one judge request on its own host.
	r.respond = func(req *http.Request) *http.Response {
		return jsonResponse(200, map[string]any{"model": "typesafe/jev-1.13", "answers": map[string]any{"key": map[string]any{"type": "noul", "noul": 0.99}}, "usage": map[string]any{"input_tokens": 10, "output_tokens": 0}})
	}
	r.customResult = "sk-or-0123456789abcdef"
	beforeURL := len(r.urls)
	r.command("login")
	if r.network.Load() != 1 {
		t.Fatalf("network = %d", r.network.Load())
	}
	if got := r.urlsSince(beforeURL)[0]; !strings.HasPrefix(got, "https://openrouter.ai/") {
		t.Fatalf("probe url = %s", got)
	}
	if !strings.Contains(r.lastBody(), `"typesafe/jev-1.13"`) {
		t.Fatalf("probe body = %s", r.lastBody())
	}
	if !strings.Contains(r.lastNotice(), "OpenRouter key verified with one request and saved to") {
		t.Fatalf("login notice = %s", r.lastNotice())
	}
	if keys := storedKeys(t, r.agentDir); len(keys) != 2 {
		t.Fatalf("stored keys = %v", keys)
	}
	r.command("logout")
	if !strings.Contains(r.lastNotice(), "Removed the stored OpenRouter key") {
		t.Fatalf("logout notice = %s", r.lastNotice())
	}
	if keys := storedKeys(t, r.agentDir); len(keys) != 1 || keys[0] != "typesafe" {
		t.Fatalf("keys after logout = %v", keys)
	}
	// Login works again after a logout.
	r.customResult = "sk-or-fedcba9876543210"
	beforeURL = len(r.urls)
	r.command("login")
	if keys := storedKeys(t, r.agentDir); len(keys) != 2 {
		t.Fatalf("keys after re-login = %v", keys)
	}
	// The stored OpenRouter key is what status reports.
	r.command("status")
	if !strings.Contains(r.lastNotice(), "OpenRouter key: /typesafe login") {
		t.Fatalf("status = %s", r.lastNotice())
	}
}

func TestEnvironmentKeyWinsOverStoredKey(t *testing.T) {
	r := rigWithEnv(t, map[string]string{"PI_TYPESAFE_BACKEND": "openrouter"})
	if _, err := pitypesafe.StoreAPIKey("sk-or-0123456789abcdef", "openrouter"); err != nil {
		t.Fatal(err)
	}
	t.Setenv("OPENROUTER_API_KEY", "or_fake_key_0123456789abcdef")
	r.command("login openrouter")
	if !strings.Contains(r.lastNotice(), "OPENROUTER_API_KEY is set in the environment and takes precedence") {
		t.Fatalf("login = %s", r.lastNotice())
	}
	r.command("status")
	if !strings.Contains(r.lastNotice(), "key from OPENROUTER_API_KEY") {
		t.Fatalf("status = %s", r.lastNotice())
	}
	r.command("logout")
	if !strings.Contains(r.lastNotice(), "OPENROUTER_API_KEY is still set in the environment") {
		t.Fatalf("logout = %s", r.lastNotice())
	}
	if fileExists(filepath.Join(r.agentDir, "pi-typesafe", "auth.json")) {
		t.Fatal("logout removes the stored key the variable shadows")
	}
}

func TestModelStatusAndHelp(t *testing.T) {
	r := newRig(t)
	t.Setenv("PI_WARDEN_CACHE_DIR", t.TempDir())
	r.command("help")
	help := r.lastNotice()
	if !strings.HasPrefix(help, "Usage: /typesafe login | logout | setup | status | enable | disable | test | playground | model [status | download] | help.") ||
		!strings.Contains(help, "warden-s1") || !strings.Contains(help, pitypesafe.WardenS1Credit) || r.lastLevel() != "info" {
		t.Fatalf("help = %s (%s)", help, r.lastLevel())
	}
	r.command("model status")
	status := r.lastNotice()
	if !strings.Contains(status, "Warden-S1 local model: runtime") || !strings.Contains(status, "Cache:") ||
		!strings.Contains(status, "not downloaded") || !strings.Contains(status, "not active") ||
		!strings.Contains(status, "Daemon: not running.") || !strings.Contains(status, pitypesafe.WardenS1Credit) {
		t.Fatalf("model status = %s", status)
	}
	t.Setenv(pitypesafe.MockWeightsEnv, "1")
	r.command("model")
	if !strings.Contains(r.lastNotice(), "PI_WARDEN_S1_MOCK_WEIGHTS=1 runs synthetic weights") {
		t.Fatalf("mock model status = %s", r.lastNotice())
	}
	r.command("model download")
	if r.lastLevel() != "warning" || !strings.Contains(r.lastNotice(), "not available") {
		t.Fatalf("download = %s (%s)", r.lastNotice(), r.lastLevel())
	}
	r.command("model bogus")
	if r.lastLevel() != "warning" || !strings.Contains(r.lastNotice(), "Usage: /typesafe model status | download.") {
		t.Fatalf("model bogus = %s (%s)", r.lastNotice(), r.lastLevel())
	}
}

func TestWardenS1BackendStatusConsentAndLocalRequest(t *testing.T) {
	r := rigWithEnv(t, map[string]string{"PI_TYPESAFE_BACKEND": "warden-s1", "PI_WARDEN_S1_MOCK_WEIGHTS": "1", "PI_TYPESAFE_ENABLED": "1"})
	r.command("status")
	line := r.lastNotice()
	if !strings.Contains(line, "Warden-S1 backend: 127.0.0.1 (local daemon, no API key, $0).") ||
		!strings.Contains(line, `model "warden-s1-752m"`) ||
		!strings.Contains(line, "no external data transmission") ||
		!strings.Contains(line, "local daemon (mock weights)") {
		t.Fatalf("status = %s", line)
	}
	r.command("enable")
	dialog := r.confirmBodies[len(r.confirmBodies)-1]
	if !strings.Contains(dialog, `stay on 127.0.0.1 (Warden-S1 local daemon) as model "warden-s1-752m"`) {
		t.Fatalf("consent = %s", dialog)
	}
	if _, failure := r.tool(nil); failure != "" {
		t.Fatalf("tool: %q", failure)
	}
	if got := r.lastURL(); got != "http://127.0.0.1/v1/systemone" {
		t.Fatalf("url = %s", got)
	}
	if !strings.Contains(r.lastBody(), `"model":"warden-s1-752m"`) {
		t.Fatalf("body = %s", r.lastBody())
	}
	r.command("login")
	if !strings.Contains(r.lastNotice(), "runs locally on 127.0.0.1 and does not use an API key") {
		t.Fatalf("login = %s", r.lastNotice())
	}
	r.command("model status")
	if !strings.Contains(r.lastNotice(), "active (PI_TYPESAFE_BACKEND=warden-s1; 127.0.0.1 loopback, no API key, $0).") {
		t.Fatalf("model status = %s", r.lastNotice())
	}
}

func TestLoggingOutNonActiveBackendLeavesActiveSessionAlone(t *testing.T) {
	r := rigWithEnv(t, map[string]string{"PI_TYPESAFE_ENABLED": "1", "TYPESAFE_API_KEY": "offline-test-key"})
	if _, err := pitypesafe.StoreAPIKey("sk-or-0123456789abcdef", "openrouter"); err != nil {
		t.Fatal(err)
	}
	if _, failure := r.tool(nil); failure != "" {
		t.Fatal(failure)
	}
	if s := mustAuthState(t, "typesafe"); !s.Verified {
		t.Fatalf("active backend = %+v", s)
	}
	r.command("logout openrouter")
	authStateFile := filepath.Join(r.agentDir, "pi-typesafe", "auth-state.json")
	if !fileExists(authStateFile) {
		t.Fatal("logging out openrouter must not delete the active TypeSafe auth record")
	}
	if s := mustAuthState(t, "typesafe"); !s.Verified {
		t.Fatalf("active backend after logout = %+v", s)
	}
	r.command("status")
	if !strings.Contains(r.lastNotice(), "TypeSafe: enabled.") || !strings.Contains(r.lastNotice(), "1/20 attempts") {
		t.Fatalf("status = %s", r.lastNotice())
	}
	for _, key := range storedKeys(t, r.agentDir) {
		if key == "openrouter" {
			t.Fatalf("the openrouter key must be removed: %v", storedKeys(t, r.agentDir))
		}
	}
}

func mustAuthState(t *testing.T, backend string) pitypesafe.AuthState {
	t.Helper()
	state, err := pitypesafe.GetAuthState(pitypesafe.AuthOptions{Backend: backend})
	if err != nil {
		t.Fatal(err)
	}
	return state
}

func TestStatusAndSetupSurfaceExhaustedSessionCap(t *testing.T) {
	r := rigWithEnv(t, map[string]string{"PI_TYPESAFE_ENABLED": "1", "TYPESAFE_API_KEY": "offline-test-key"})
	for range pitypesafe.DefaultMaxRequests {
		if _, failure := r.tool(nil); failure != "" {
			t.Fatal(failure)
		}
	}
	r.command("status")
	if !strings.Contains(r.lastNotice(), "20/20 attempts") || !strings.Contains(r.lastNotice(), "Session cap reached: 20/20") {
		t.Fatalf("status = %s", r.lastNotice())
	}
	r.command("setup")
	if !strings.Contains(r.lastNotice(), "Key configured via TYPESAFE_API_KEY.") || !strings.Contains(r.lastNotice(), "Session cap reached: 20/20") {
		t.Fatalf("setup = %s", r.lastNotice())
	}
}

func TestUnreportedTokenCountsAndBoxFormatting(t *testing.T) {
	// The renderer names an unreported token count instead of printing null.
	details := map[string]any{
		"model": "jev-test", "elapsedMs": 3.0,
		"usage":   map[string]any{"input_tokens": nil, "output_tokens": nil},
		"answers": map[string]any{"yes": map[string]any{"type": "noul", "noul": 0.9}},
	}
	r := newRig(t)
	raw, failure := r.host.roundTrip(map[string]any{"method": "render_tool", "tool": "typesafe_evaluate", "args": mustJSON(map[string]any{
		"card": "c1", "phase": "result", "width": 120, "options": map[string]any{"expanded": true, "isPartial": false},
		"result": map[string]any{"content": []any{}, "details": details},
	})})
	if failure != "" {
		t.Fatal(failure)
	}
	if !strings.Contains(string(raw), "not reported input / not reported output tokens") || strings.Contains(string(raw), "null") {
		t.Fatalf("render = %s", raw)
	}
}
