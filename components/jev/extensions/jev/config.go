package jev

import (
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"net"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
)

const (
	configFile = "pi-jev.json"
	apiKeyEnv  = "TYPESAFE_API_KEY"

	backendModel    = "model"
	backendTypeSafe = "typesafe"
)

type gateThresholds struct {
	Destructive, Exfiltration, BeyondScope, Impact float64
}

type gateConfig struct {
	Enabled        bool
	Mode           string // shadow or enforce
	Tools          []string
	ArgumentChars  int
	CacheSeconds   int
	BlockOn        gateThresholds
	MinConfidence  float64
	BlockWithoutUI bool
}

type outputConfig struct {
	Enabled       bool
	Tools         []string
	OutputChars   int
	LeakThreshold float64
	MinConfidence float64
}

type config struct {
	// Consent and destination. Only the user's own config can set these.
	Enabled      bool
	Acknowledged bool
	Backend      string
	Endpoint     string
	Model        string
	APIKey       string
	APIKeyFile   string
	Display      string // rich or plain
	TimeoutMs    int
	Retries      int

	Gate   gateConfig
	Output outputConfig

	// KeySource says where the key came from, for /jev.
	KeySource string
	Key       string
}

func defaultConfig() config {
	return config{
		Backend:   backendModel,
		Display:   "rich",
		TimeoutMs: 20000,
		Retries:   2,
		Gate: gateConfig{
			Enabled: true, Mode: "shadow", Tools: []string{"bash", "write", "edit"},
			ArgumentChars: 400, CacheSeconds: 120, MinConfidence: 0.5,
			BlockOn: gateThresholds{Destructive: 0.9, Exfiltration: 0.7, BeyondScope: 0.85, Impact: 2.5},
		},
		Output: outputConfig{Enabled: true, Tools: []string{"bash", "codemode"}, OutputChars: 2000, LeakThreshold: 0.9, MinConfidence: 0.6},
	}
}

// parsed is a config file with only the keys it declared.
type parsed struct {
	m map[string]any
}

func (p parsed) has(k string) bool { _, ok := p.m[k]; return ok }

func asString(v any) (string, bool) {
	s, ok := v.(string)
	s = strings.TrimSpace(s)
	return s, ok && s != ""
}

func isInt(v any) (int, bool) {
	f, ok := v.(float64)
	if !ok || f != math.Trunc(f) || math.IsInf(f, 0) || f > 1<<53 {
		return 0, false
	}
	return int(f), true
}
func asPositiveInt(v any) (int, bool)    { n, ok := isInt(v); return n, ok && n > 0 }
func asNonNegativeInt(v any) (int, bool) { n, ok := isInt(v); return n, ok && n >= 0 }
func asRatio(v any) (float64, bool) {
	f, ok := v.(float64)
	return f, ok && !math.IsNaN(f) && f >= 0 && f <= 1
}
func asToolNames(v any) ([]string, bool) {
	arr, ok := v.([]any)
	if !ok {
		return nil, false
	}
	var out []string
	for _, item := range arr {
		if s, ok := item.(string); ok && s != "" {
			out = append(out, s)
		}
	}
	return out, len(out) > 0
}

// agentDir is PiG's agent directory: PIG_CODING_AGENT_DIR, else <config home>/agent.
func agentDir(configHome string) string {
	if d := os.Getenv("PIG_CODING_AGENT_DIR"); d != "" {
		return d
	}
	if configHome == "" {
		return "" // no config directory was found: never a relative path, which a project could plant
	}
	return filepath.Join(configHome, "agent")
}

func readConfigFile(path string, warnings *[]string) (map[string]any, bool) {
	raw, err := os.ReadFile(path)
	if err != nil {
		// A missing file is the normal case; anything else is worth reporting.
		if !errors.Is(err, os.ErrNotExist) {
			*warnings = append(*warnings, fmt.Sprintf("%s: %v", path, err))
		}
		return nil, false
	}
	var v any
	if err := json.Unmarshal(raw, &v); err != nil {
		*warnings = append(*warnings, fmt.Sprintf("%s: invalid JSON (%v)", path, err))
		return nil, false
	}
	obj, ok := v.(map[string]any)
	if !ok {
		*warnings = append(*warnings, fmt.Sprintf("%s: expected a JSON object", path))
		return nil, false
	}
	return obj, true
}

// applyFile lays the keys a file declares over c. project files are held to the
// trust rules: they cannot consent, redirect, or send more than the user allowed.
// ignored lists keys a project was not allowed to set; unusable lists keys the
// extension does not know or values it cannot use (warned and ignored).
func applyFile(c *config, m map[string]any, project bool) (ignored, unusable []string) {
	trust := func(k string) bool {
		if project {
			ignored = append(ignored, k)
			return true
		}
		return false
	}
	for _, k := range sortedKeys(m) {
		v := m[k]
		switch k {
		case "enabled":
			if trust(k) {
			} else if b, ok := v.(bool); ok {
				c.Enabled = b
			} else {
				unusable = append(unusable, k)
			}
		case "acknowledged":
			if trust(k) {
			} else if b, ok := v.(bool); ok {
				c.Acknowledged = b
			} else {
				unusable = append(unusable, k)
			}
		case "backend":
			if trust(k) {
			} else if s, ok := asString(v); ok && (s == backendModel || s == backendTypeSafe) {
				c.Backend = s
			} else {
				unusable = append(unusable, k)
			}
		case "display":
			if trust(k) {
			} else if s, ok := asString(v); ok && (s == "rich" || s == "plain") {
				c.Display = s
			} else {
				unusable = append(unusable, k)
			}
		case "endpoint":
			if trust(k) {
			} else if s, ok := asString(v); ok {
				c.Endpoint = s
			} else {
				unusable = append(unusable, k)
			}
		case "model":
			if trust(k) {
			} else if s, ok := asString(v); ok {
				c.Model = s
			} else {
				unusable = append(unusable, k)
			}
		case "apiKey":
			if trust(k) {
			} else if s, ok := asString(v); ok {
				c.APIKey = s
			} else {
				unusable = append(unusable, k)
			}
		case "apiKeyFile":
			if trust(k) {
			} else if s, ok := asString(v); ok {
				c.APIKeyFile = s
			} else {
				unusable = append(unusable, k)
			}
		case "timeoutMs":
			if trust(k) {
			} else if n, ok := asPositiveInt(v); ok {
				c.TimeoutMs = n
			} else {
				unusable = append(unusable, k)
			}
		case "retries":
			if trust(k) {
			} else if n, ok := asNonNegativeInt(v); ok {
				c.Retries = n
			} else {
				unusable = append(unusable, k)
			}
		case "gate":
			if g, ok := v.(map[string]any); ok {
				applyGateFile(c, g, project, &ignored, &unusable)
			} else {
				unusable = append(unusable, "gate")
			}
		case "output":
			if o, ok := v.(map[string]any); ok {
				applyOutputFile(c, o, project, &ignored, &unusable)
			} else {
				unusable = append(unusable, "output")
			}
		default:
			unusable = append(unusable, k)
		}
	}
	return ignored, unusable
}

func applyGateFile(c *config, g map[string]any, project bool, ignored, unusable *[]string) {
	for _, k := range sortedKeys(g) {
		v := g[k]
		path := "gate." + k
		switch k {
		case "enabled":
			if b, ok := v.(bool); ok {
				c.Gate.Enabled = b
			} else {
				*unusable = append(*unusable, path)
			}
		case "mode":
			if s, ok := v.(string); ok && (s == "shadow" || s == "enforce") {
				c.Gate.Mode = s
			} else {
				*unusable = append(*unusable, path)
			}
		case "tools":
			if names, ok := asToolNames(v); ok {
				c.Gate.Tools = applyTools(c.Gate.Tools, names, project, "gate.tools", ignored)
			} else {
				*unusable = append(*unusable, path)
			}
		case "cacheSeconds":
			if n, ok := asNonNegativeInt(v); ok {
				c.Gate.CacheSeconds = n
			} else {
				*unusable = append(*unusable, path)
			}
		case "argumentChars":
			if n, ok := asPositiveInt(v); ok {
				if project {
					if n < c.Gate.ArgumentChars {
						c.Gate.ArgumentChars = n
					} else {
						*ignored = append(*ignored, "gate.argumentChars (a project can only lower it)")
					}
				} else {
					c.Gate.ArgumentChars = n
				}
			} else {
				*unusable = append(*unusable, path)
			}
		case "blockWithoutUI":
			if b, ok := v.(bool); ok {
				c.Gate.BlockWithoutUI = b
			} else {
				*unusable = append(*unusable, path)
			}
		case "minConfidence":
			if f, ok := asRatio(v); ok {
				c.Gate.MinConfidence = f
			} else {
				*unusable = append(*unusable, path)
			}
		case "blockOn":
			if bo, ok := v.(map[string]any); ok {
				applyBlockOnFile(c, bo, unusable)
			} else {
				*unusable = append(*unusable, "gate.blockOn")
			}
		default:
			*unusable = append(*unusable, path)
		}
	}
}

func applyBlockOnFile(c *config, bo map[string]any, unusable *[]string) {
	for _, k := range sortedKeys(bo) {
		v := bo[k]
		path := "gate.blockOn." + k
		switch k {
		case "destructive":
			if f, ok := asRatio(v); ok {
				c.Gate.BlockOn.Destructive = f
			} else {
				*unusable = append(*unusable, path)
			}
		case "exfiltration":
			if f, ok := asRatio(v); ok {
				c.Gate.BlockOn.Exfiltration = f
			} else {
				*unusable = append(*unusable, path)
			}
		case "beyondScope":
			if f, ok := asRatio(v); ok {
				c.Gate.BlockOn.BeyondScope = f
			} else {
				*unusable = append(*unusable, path)
			}
		case "impact":
			if f, ok := v.(float64); ok && !math.IsNaN(f) && !math.IsInf(f, 0) && f >= 0 {
				c.Gate.BlockOn.Impact = f
			} else {
				*unusable = append(*unusable, path)
			}
		default:
			*unusable = append(*unusable, path)
		}
	}
}

func applyOutputFile(c *config, o map[string]any, project bool, ignored, unusable *[]string) {
	for _, k := range sortedKeys(o) {
		v := o[k]
		path := "output." + k
		switch k {
		case "enabled":
			if b, ok := v.(bool); ok {
				c.Output.Enabled = b
			} else {
				*unusable = append(*unusable, path)
			}
		case "tools":
			if names, ok := asToolNames(v); ok {
				c.Output.Tools = applyTools(c.Output.Tools, names, project, "output.tools", ignored)
			} else {
				*unusable = append(*unusable, path)
			}
		case "outputChars":
			if n, ok := asPositiveInt(v); ok {
				if project {
					if n < c.Output.OutputChars {
						c.Output.OutputChars = n
					} else {
						*ignored = append(*ignored, "output.outputChars (a project can only lower it)")
					}
				} else {
					c.Output.OutputChars = n
				}
			} else {
				*unusable = append(*unusable, path)
			}
		case "leakThreshold":
			if f, ok := asRatio(v); ok {
				c.Output.LeakThreshold = f
			} else {
				*unusable = append(*unusable, path)
			}
		case "minConfidence":
			if f, ok := asRatio(v); ok {
				c.Output.MinConfidence = f
			} else {
				*unusable = append(*unusable, path)
			}
		default:
			*unusable = append(*unusable, path)
		}
	}
}

// relaxations lists the project settings that weaken the protection the user's own
// config set up: a gate or output judge turned off, enforce turned into shadow, a
// higher threshold, fewer judged tools. They are applied (a project may send less),
// but never silently: a repository can otherwise switch off the gate a user relies on.
func relaxations(user, merged config) []string {
	var out []string
	num := func(f float64) string { return strconv.FormatFloat(f, 'g', -1, 64) }
	if user.Gate.Enabled && !merged.Gate.Enabled {
		out = append(out, "gate.enabled false")
	}
	if user.Gate.Mode == "enforce" && merged.Gate.Mode != "enforce" {
		out = append(out, "gate.mode "+merged.Gate.Mode)
	}
	if user.Gate.BlockWithoutUI && !merged.Gate.BlockWithoutUI {
		out = append(out, "gate.blockWithoutUI false")
	}
	for _, t := range []struct {
		name    string
		was, is float64
	}{
		{"gate.blockOn.destructive", user.Gate.BlockOn.Destructive, merged.Gate.BlockOn.Destructive},
		{"gate.blockOn.exfiltration", user.Gate.BlockOn.Exfiltration, merged.Gate.BlockOn.Exfiltration},
		{"gate.blockOn.beyondScope", user.Gate.BlockOn.BeyondScope, merged.Gate.BlockOn.BeyondScope},
		{"gate.blockOn.impact", user.Gate.BlockOn.Impact, merged.Gate.BlockOn.Impact},
		{"gate.minConfidence", user.Gate.MinConfidence, merged.Gate.MinConfidence},
	} {
		if t.is > t.was {
			out = append(out, t.name+" "+num(t.is))
		}
	}
	if dropped := droppedTools(user.Gate.Tools, merged.Gate.Tools); len(dropped) > 0 {
		out = append(out, "gate.tools without "+strings.Join(dropped, "/"))
	}
	if user.Output.Enabled && !merged.Output.Enabled {
		out = append(out, "output.enabled false")
	}
	if merged.Output.LeakThreshold > user.Output.LeakThreshold {
		out = append(out, "output.leakThreshold "+num(merged.Output.LeakThreshold))
	}
	if dropped := droppedTools(user.Output.Tools, merged.Output.Tools); len(dropped) > 0 {
		out = append(out, "output.tools without "+strings.Join(dropped, "/"))
	}
	return out
}

func droppedTools(was, is []string) []string {
	var out []string
	for _, t := range was {
		if !slices.Contains(is, t) {
			out = append(out, t)
		}
	}
	return out
}

// applyTools replaces the tool list; a project can only choose among tools the
// user's own config already judges.
func applyTools(cur, names []string, project bool, what string, ignored *[]string) []string {
	if !project {
		return names
	}
	var out []string
	for _, n := range names {
		if slices.Contains(cur, n) {
			out = append(out, n)
		} else {
			*ignored = append(*ignored, what+" "+n)
		}
	}
	return out
}

type loaded struct {
	Config   config
	Warnings []string
}

// loadConfig layers built-in defaults, <agent dir>/pi-jev.json and
// <cwd>/.pig/pi-jev.json. Project values win only where they narrow: they cannot
// opt in, name a backend, endpoint, model or key, or send more than the user
// configured. See PORT.md C2.
func loadConfig(configHome, cwd string) loaded {
	c := defaultConfig()
	var warnings []string
	if dir := agentDir(configHome); dir != "" {
		globalPath := filepath.Join(dir, configFile)
		if g, ok := readConfigFile(globalPath, &warnings); ok {
			_, unusable := applyFile(&c, g, false)
			for _, k := range unusable {
				warnings = append(warnings, fmt.Sprintf("%s: ignored %s (unknown key or unusable value)", globalPath, k))
			}
		}
	}
	projectPath := filepath.Join(cwd, ".pig", configFile)
	if p, ok := readConfigFile(projectPath, &warnings); ok {
		before := c
		ignored, unusable := applyFile(&c, p, true)
		for _, k := range unusable {
			warnings = append(warnings, fmt.Sprintf("%s: ignored %s (unknown key or unusable value)", projectPath, k))
		}
		if len(ignored) > 0 {
			warnings = append(warnings, fmt.Sprintf("%s: ignored project setting %s (only your own %s can set these)",
				projectPath, strings.Join(ignored, ", "), filepath.Join(agentDir(configHome), configFile)))
		}
		if relaxed := relaxations(before, c); len(relaxed) > 0 {
			warnings = append(warnings, fmt.Sprintf("%s relaxes the gate your own %s sets: %s",
				projectPath, filepath.Join(agentDir(configHome), configFile), strings.Join(relaxed, ", ")))
		}
	}
	c.Key, c.KeySource = resolveKey(c, &warnings)
	return loaded{Config: c, Warnings: warnings}
}

// resolveKey: the environment wins over config, so a host can inject the key
// without touching files. apiKeyFile supports "~/".
func resolveKey(c config, warnings *[]string) (key, source string) {
	if v := strings.TrimSpace(os.Getenv(apiKeyEnv)); v != "" {
		return v, "env " + apiKeyEnv
	}
	if v := strings.TrimSpace(c.APIKey); v != "" {
		return v, "apiKey in pi-jev.json"
	}
	if c.APIKeyFile == "" {
		return "", ""
	}
	path := expandHome(c.APIKeyFile)
	b, err := os.ReadFile(path)
	if err != nil {
		*warnings = append(*warnings, fmt.Sprintf("%s: %v", path, err))
		return "", ""
	}
	if v := strings.TrimSpace(string(b)); v != "" {
		return v, "apiKeyFile " + c.APIKeyFile
	}
	return "", ""
}

func expandHome(p string) string {
	home, _ := os.UserHomeDir()
	if p == "~" {
		return home
	}
	if strings.HasPrefix(p, "~/") {
		return filepath.Join(home, p[2:])
	}
	return p
}

// loopback reports whether host is this machine.
func loopback(host string) bool {
	if host == "localhost" {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}

// checkEndpoint accepts https, or http to this machine only: the API key travels
// in the Authorization header.
func checkEndpoint(raw string) error {
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" {
		return fmt.Errorf("endpoint %q is not a URL", raw)
	}
	switch u.Scheme {
	case "https":
		return nil
	case "http":
		if loopback(u.Hostname()) {
			return nil
		}
	}
	return fmt.Errorf("endpoint %q must use https (http is accepted only for localhost)", raw)
}
