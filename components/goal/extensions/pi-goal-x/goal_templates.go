package pi_goal_x

import (
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
)

// ported from goal-templates.ts: markdown task templates in
// `.pi/goal-templates/` (project) and `<agent folder>/goal-templates/` (global).

const (
	templateBodyMaxChars = 8000
)

var (
	templateNameRE = regexp.MustCompile(`^[a-z0-9-]{1,32}$`)
	templateFront  = regexp.MustCompile(`(?s)^---\r?\n(.*?)\r?\n---\r?\n?`)
	templateDescRE = regexp.MustCompile(`(?m)^description:\s*(.+)$`)
)

type goalTemplate struct {
	name        string
	description string
	body        string
}

func readTemplateFolder(folder string, into map[string]goalTemplate) {
	entries, err := os.ReadDir(folder)
	if err != nil {
		return
	}
	names := make([]string, 0, len(entries))
	for _, e := range entries {
		if !e.IsDir() {
			names = append(names, e.Name())
		}
	}
	sort.Strings(names)
	for _, file := range names {
		if !strings.HasSuffix(file, ".md") {
			continue
		}
		name := strings.TrimSuffix(file, ".md")
		if !templateNameRE.MatchString(name) {
			continue
		}
		data, err := os.ReadFile(filepath.Join(folder, file))
		if err != nil {
			continue
		}
		text := string(data)
		desc := ""
		body := text
		if m := templateFront.FindStringSubmatchIndex(text); m != nil {
			front := text[m[2]:m[3]]
			if dm := templateDescRE.FindStringSubmatch(front); dm != nil {
				desc = jsTrim(dm[1])
			}
			body = text[m[1]:]
		}
		body = jsTrim(body)
		if jsUnicodeLen(body) > templateBodyMaxChars {
			body = truncateText(body, templateBodyMaxChars)
		}
		into[name] = goalTemplate{name: name, description: desc, body: body}
	}
}

// listTemplates returns every template by name; project templates win over global ones.
func listTemplates(cwd string, env ...map[string]string) map[string]goalTemplate {
	found := map[string]goalTemplate{}
	var e map[string]string
	if len(env) > 0 {
		e = env[0]
	}
	readTemplateFolder(filepath.Join(resolveAgentDir(e, homeDir()), "goal-templates"), found)
	readTemplateFolder(filepath.Join(cwd, ".pi", "goal-templates"), found)
	return found
}

// chooseTemplate picks the template for /goal or /sisyphus. The bool is false when the user cancelled the list.
func (c *core) chooseTemplate(topic string) (chosenTopic string, template string, ok bool) {
	templates := listTemplates(c.h.Cwd())
	if len(templates) == 0 {
		return topic, "", true
	}
	trimmed := jsTrim(topic)
	// `#name text` uses that template only when a file with that exact name exists.
	named := regexp.MustCompile(`^#([a-z0-9-]{1,32})(?:\s+([\s\S]*))?$`).FindStringSubmatch(trimmed)
	if named != nil {
		if tpl, found := templates[named[1]]; found {
			return jsTrim(named[2]), tpl.body, true
		}
	}
	if trimmed != "" || !c.h.HasUI() {
		return topic, "", true
	}
	none := "No template"
	label := func(t goalTemplate) string {
		if t.description != "" {
			return "#" + t.name + " — " + t.description
		}
		return "#" + t.name
	}
	names := make([]string, 0, len(templates))
	for n := range templates {
		names = append(names, n)
	}
	sort.Slice(names, func(i, j int) bool { return localeCompare(names[i], names[j]) < 0 })
	sorted := make([]goalTemplate, len(names))
	options := []string{none}
	for i, n := range names {
		sorted[i] = templates[n]
		options = append(options, label(sorted[i]))
	}
	var picked string
	var answered bool
	c.awaiting(func() { picked, answered = c.h.Select("Start from a template?", options) })
	if !answered || picked == "" {
		return "", "", false
	}
	for _, tpl := range sorted {
		if label(tpl) == picked {
			return topic, tpl.body, true
		}
	}
	return topic, "", true
}
