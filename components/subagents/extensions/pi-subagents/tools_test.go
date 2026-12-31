package pi_subagents_test

import (
	"path/filepath"
	"strings"
	"testing"
)

// The new tools accept the old flat fields and the options object, and subagent_agents takes options.search too.
func TestAgentsToolOptionsSearchAndQuotedFrontmatter(t *testing.T) {
	h, _ := refusedHost(t)
	dir := h.opts.Cwd
	writeFile(t, filepath.Join(dir, ".pi", "agents", "critic.md"), "---\nname: critic\ndescription: Reviews code\ntools: \"read\", \"grep\"\nexcludeTools: \"bash\", \"write\"\n---\n\nReview.\n")
	raw, failure := h.Tool("subagent_agents", map[string]any{"options": map[string]any{"search": "reviews"}})
	eq(t, failure, "", "options.search")
	if !strings.Contains(toolContent(t, raw), "- critic (project): Reviews code") {
		t.Errorf("search result:\n%s", toolContent(t, raw))
	}
	raw, failure = h.Tool("subagent_agents", map[string]any{"agent": "critic"})
	eq(t, failure, "", "get")
	content := toolContent(t, raw)
	for _, want := range []string{"Tools: read, grep", "Excluded tools: bash, write"} {
		if !strings.Contains(content, want) {
			t.Errorf("get lacks %q:\n%s", want, content)
		}
	}
}
