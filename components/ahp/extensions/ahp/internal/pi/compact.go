package pi

import (
	"regexp"
	"strings"
	"unicode"
)

// CompactCommand is the slash command this host runs as Pi's manual compaction.
const CompactCommand = "compact"

var compactPattern = regexp.MustCompile(`(?s)^/(\S+)(?:\s+([\s\S]*))?$`)

// parseCompact reports whether a message is `/compact`, with any instructions for the summary.
// Like Pi, it reads a command only when it opens the message, so prose mentioning /compact is
// left alone.
func parseCompact(text string) (instructions string, ok bool) {
	trimmed := strings.TrimRightFunc(text, unicode.IsSpace)
	m := compactPattern.FindStringSubmatch(trimmed)
	if m == nil || m[1] != CompactCommand {
		return "", false
	}
	return m[2], true
}
