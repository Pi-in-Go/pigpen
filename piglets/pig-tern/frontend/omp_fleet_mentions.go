package frontend

import (
	"regexp"
	"sort"
	"strings"
)

// Fleet mentions in a reply's prose: omp v19.8.8 chips only explicit
// `agent://<id>` and `proc://<id>` references (modes/fleet-threads.ts,
// fleetMentions; modes/view-model/prompt/markdown-prose.ts, splitNonProse). A
// bare word that happens to name an agent or a job stays prose.

// ompFleetKnown is a fleet item as last seen: an agent or a background job
// and its tray status.
type ompFleetKnown struct {
	kind   string // "agent" | "job"
	status string // omp.tray's status vocabulary
}

// ompMarkdownLink is a Markdown link or image, its text and destination
// together.
var ompMarkdownLink = regexp.MustCompile(`!?\[[^\]\n]*\]\([^)\n]*\)`)

// ompFleetReference is `agent://<id>` or `proc://<id>`, the id captured.
var ompFleetReference = regexp.MustCompile(`(?:agent|proc)://([\w-]+(?:\.[\w-]+)*)`)

// ompFleetCodeReference is an inline code span holding just a reference.
var ompFleetCodeReference = regexp.MustCompile("^`+ ?(?:agent|proc)://([\\w-]+(?:\\.[\\w-]+)*) ?`+$")

var ompTagName = regexp.MustCompile(`^[A-Za-z][A-Za-z0-9-]*`)

func ompIsWordByte(b byte) bool {
	return b == '_' || (b >= '0' && b <= '9') || (b >= 'a' && b <= 'z') || (b >= 'A' && b <= 'Z')
}

type ompCodeSpan struct{ from, to int }

func ompOpeningFence(line string) (ch byte, n int, ok bool) {
	trimmed := strings.TrimLeft(line, " ")
	if len(line)-len(trimmed) > 3 || len(trimmed) < 3 {
		return 0, 0, false
	}
	ch = trimmed[0]
	if ch != '`' && ch != '~' {
		return 0, 0, false
	}
	for n < len(trimmed) && trimmed[n] == ch {
		n++
	}
	if n < 3 {
		return 0, 0, false
	}
	// A backtick fence's info string holds no backtick.
	if ch == '`' && strings.IndexByte(trimmed[n:], '`') >= 0 {
		return 0, 0, false
	}
	return ch, n, true
}

func ompClosesFence(line string, ch byte, n int) bool {
	trimmed := strings.TrimLeft(line, " ")
	if len(line)-len(trimmed) > 3 {
		return false
	}
	run := 0
	for run < len(trimmed) && trimmed[run] == ch {
		run++
	}
	return run >= n && strings.TrimSpace(trimmed[run:]) == ""
}

func ompFindTagEnd(text string, j int) int {
	var quote byte
	for k := j; k < len(text); k++ {
		c := text[k]
		if quote != 0 {
			if c == quote {
				quote = 0
			}
			continue
		}
		switch c {
		case '"', '\'':
			quote = c
		case '>':
			return k
		case '<':
			return -1
		}
	}
	return -1
}

func ompFindMatchingClose(text string, start int, name string, masked []bool) int {
	depth := 1
	for k := start; k < len(text); {
		if masked[k] || text[k] != '<' {
			k++
			continue
		}
		m := k + 1
		isClose := false
		if m < len(text) && text[m] == '/' {
			isClose = true
			m++
		}
		nm := ""
		if m < len(text) {
			nm = ompTagName.FindString(text[m:])
		}
		if nm == "" {
			k++
			continue
		}
		gt := ompFindTagEnd(text, m+len(nm))
		if gt < 0 {
			k++
			continue
		}
		if strings.EqualFold(nm, name) {
			if isClose {
				depth--
				if depth == 0 {
					return gt + 1
				}
			} else if text[gt-1] != '/' {
				depth++
			}
		}
		k = gt + 1
	}
	return -1
}

// ompMaskTagAt masks the HTML or XML construct that begins at text[i] == '<':
// a comment, a closing or self-closing tag alone, or an opening tag with its
// content through the matching close tag. It returns the index just past it,
// or i when the '<' begins no tag.
func ompMaskTagAt(text string, i int, masked []bool) int {
	mask := func(from, to int) {
		for p := from; p < to; p++ {
			masked[p] = true
		}
	}
	if strings.HasPrefix(text[i:], "<!--") {
		stop := len(text)
		if end := strings.Index(text[i+4:], "-->"); end >= 0 {
			stop = i + 4 + end + 3
		}
		mask(i, stop)
		return stop
	}
	j := i + 1
	closing := false
	if j < len(text) && text[j] == '/' {
		closing = true
		j++
	}
	nm := ""
	if j < len(text) {
		nm = ompTagName.FindString(text[j:])
	}
	if nm == "" {
		return i
	}
	gt := ompFindTagEnd(text, j+len(nm))
	if gt < 0 {
		return i
	}
	tagEnd := gt + 1
	mask(i, tagEnd)
	if closing || text[gt-1] == '/' {
		return tagEnd
	}
	end := ompFindMatchingClose(text, tagEnd, nm, masked)
	if end < 0 {
		return tagEnd
	}
	mask(tagEnd, end)
	return end
}

// ompSplitNonProse reports which bytes of text are not prose (fenced code,
// inline code spans, HTML or XML tags with what they enclose) and the inline
// code spans that stand in prose, in text order.
func ompSplitNonProse(text string) (masked []bool, codeSpans []ompCodeSpan) {
	n := len(text)
	masked = make([]bool, n)
	if !strings.ContainsAny(text, "`<") && !strings.Contains(text, "~~~") {
		return masked, nil
	}
	var fenceChar byte
	fenceLen := 0
	for lineStart := 0; lineStart <= n; {
		nl := strings.IndexByte(text[lineStart:], '\n')
		if nl < 0 {
			nl = n
		} else {
			nl += lineStart
		}
		line := text[lineStart:nl]
		if fenceChar != 0 {
			for p := lineStart; p < nl; p++ {
				masked[p] = true
			}
			if ompClosesFence(line, fenceChar, fenceLen) {
				fenceChar, fenceLen = 0, 0
			}
		} else if ch, ln, ok := ompOpeningFence(line); ok {
			fenceChar, fenceLen = ch, ln
			for p := lineStart; p < nl; p++ {
				masked[p] = true
			}
		}
		if nl == n {
			break
		}
		lineStart = nl + 1
	}
	runEnd := func(i int) int {
		for i < n && text[i] == '`' {
			i++
		}
		return i
	}
	for i := 0; i < n; {
		if masked[i] {
			i++
			continue
		}
		switch text[i] {
		case '`':
			end := runEnd(i)
			closeAt := -1
			for k := end; k < n; {
				if masked[k] {
					k++
					continue
				}
				if text[k] == '`' {
					e := runEnd(k)
					if e-k == end-i {
						closeAt = e
						break
					}
					k = e
					continue
				}
				k++
			}
			if closeAt >= 0 {
				for p := i; p < closeAt; p++ {
					masked[p] = true
				}
				codeSpans = append(codeSpans, ompCodeSpan{i, closeAt})
				i = closeAt
			} else {
				i = end
			}
		case '<':
			if end := ompMaskTagAt(text, i, masked); end > i {
				i = end
			} else {
				i++
			}
		default:
			i++
		}
	}
	return masked, codeSpans
}

// ompFleetMentions is omp's fleetMentions: each prose reference
// `agent://<id>` or `proc://<id>` to a known item is shortened to its id under
// an `agent://<id>` or `job://<id>` mark that carries the item's status. An
// inline code span holding just a reference counts too, backticks and all.
// References in other code, in HTML, in a Markdown link, inside a word or a
// longer URL, or to a resource under the item (`agent://<id>/output`) stay as
// written. ok is false when text references no known item. Mark offsets are
// UTF-16 units of the returned text, as omp's are.
func ompFleetMentions(text string, known map[string]ompFleetKnown) (out string, marks []any, ok bool) {
	if len(known) == 0 || (!strings.Contains(text, "agent://") && !strings.Contains(text, "proc://")) {
		return text, nil, false
	}
	var links [][]int
	if strings.Contains(text, "](") {
		links = ompMarkdownLink.FindAllStringIndex(text, -1)
	}
	masked, codeSpans := ompSplitNonProse(text)
	type ref struct {
		from, to int
		id       string
	}
	var refs []ref
	for _, m := range ompFleetReference.FindAllStringSubmatchIndex(text, -1) {
		from, to := m[0], m[1]
		if masked[from] {
			continue
		}
		// Not inside a word, a path or a longer URL.
		if from > 0 {
			if b := text[from-1]; ompIsWordByte(b) || b == '.' || b == '/' || b == ':' || b == '-' {
				continue
			}
		}
		// Not a resource under the item; a trailing `.` ends the sentence.
		if to < len(text) {
			b := text[to]
			if ompIsWordByte(b) || b == '/' || b == '-' {
				continue
			}
			if b == '.' && to+1 < len(text) && (ompIsWordByte(text[to+1]) || text[to+1] == '-') {
				continue
			}
		}
		refs = append(refs, ref{from, to, text[m[2]:m[3]]})
	}
	for _, span := range codeSpans {
		if m := ompFleetCodeReference.FindStringSubmatch(text[span.from:span.to]); m != nil {
			refs = append(refs, ref{span.from, span.to, m[1]})
		}
	}
	sort.Slice(refs, func(i, j int) bool { return refs[i].from < refs[j].from })
	var b strings.Builder
	units := 0 // UTF-16 length of b so far
	at := 0
	write := func(piece string) {
		b.WriteString(piece)
		units += utf16Len(piece)
	}
	for _, r := range refs {
		item, found := known[r.id]
		if !found {
			continue
		}
		inLink := false
		for _, link := range links {
			if r.from < link[1] && r.to > link[0] {
				inLink = true
				break
			}
		}
		if inLink {
			continue
		}
		write(text[at:r.from])
		from := units
		write(r.id)
		marks = append(marks, map[string]any{
			"t":      r.id,
			"from":   from,
			"to":     units,
			"href":   item.kind + "://" + r.id,
			"status": item.status,
		})
		at = r.to
	}
	if len(marks) == 0 {
		return text, nil, false
	}
	b.WriteString(text[at:])
	return b.String(), marks, true
}

// ompFleetKnownLocked is what the session knows of its fleet: every agent the
// hub lists and every background job the progress HUD follows. s.mu is held.
func (s *session) ompFleetKnownLocked() map[string]ompFleetKnown {
	if len(s.agentHub.Agents) == 0 && len(s.progressHud.Jobs) == 0 {
		return nil
	}
	known := make(map[string]ompFleetKnown, len(s.agentHub.Agents)+len(s.progressHud.Jobs))
	for _, job := range s.progressHud.Jobs {
		if job.ID != "" {
			known[job.ID] = ompFleetKnown{kind: "job", status: ompTrayJobStatus(job.Status)}
		}
	}
	for _, agent := range s.agentHub.Agents {
		if agent.ID != "" {
			known[agent.ID] = ompFleetKnown{kind: "agent", status: ompTrayAgentStatus(agent.Status)}
		}
	}
	return known
}
