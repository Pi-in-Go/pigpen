package pi_typesafe

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"

	pitypesafe "github.com/MichaelKinsy/pigpen/components/pi-typesafe-api"
)

const hintStateFile = "state.json"

// Hint trigger kinds.
const (
	hintMissingCloudKey   = "missing_cloud_key"
	hintCloudContextLimit = "cloud_context_limit"
	hintCloudTimeout      = "cloud_timeout"
)

func hintStatePath() string { return filepath.Join(pitypesafe.TypeSafeDir(), hintStateFile) }

func readHintShown(path string) (shown bool, known bool) {
	data, err := os.ReadFile(path)
	if err != nil {
		return false, os.IsNotExist(err)
	}
	var obj map[string]any
	if json.Unmarshal(data, &obj) != nil {
		// Unreadable non-ENOENT state files count as shown so broken permissions never cause repeated nagging.
		return true, true
	}
	v, _ := obj["wardenS1HintShown"].(bool)
	return v, true
}

func writeHintShown(path string) {
	data, _ := json.MarshalIndent(map[string]any{"wardenS1HintShown": true}, "", "  ")
	_ = os.MkdirAll(filepath.Dir(path), 0o700)
	_ = os.WriteFile(path, append(data, '\n'), 0o600)
}

// consumeHint returns WARDEN_S1_HINT once, for a missing cloud key, context limit, or timeout; it never
// returns it for the local backend and never repeats it across calls or sessions.
func (s *state) consumeHint(kind string) string {
	s.mu.Lock()
	backend := s.route.backend
	memory := s.hintShown
	s.mu.Unlock()
	if memory || backend == pitypesafe.BackendWardenS1 {
		return ""
	}
	if kind != hintMissingCloudKey && kind != hintCloudContextLimit && kind != hintCloudTimeout {
		return ""
	}
	path := hintStatePath()
	shown, _ := readHintShown(path)
	if shown {
		s.mu.Lock()
		s.hintShown = true
		s.mu.Unlock()
		return ""
	}
	writeHintShown(path)
	s.mu.Lock()
	s.hintShown = true
	s.mu.Unlock()
	return pitypesafe.WardenS1Hint
}

func withOptionalLines(lines ...string) string {
	out := make([]string, 0, len(lines))
	for _, l := range lines {
		if strings.TrimSpace(l) != "" {
			out = append(out, l)
		}
	}
	return strings.Join(out, "\n")
}
