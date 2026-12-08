package projector

import (
	"regexp"
	"strings"
)

// Lengths from SPEC §9.1.2 and §9.1.3, in characters (runes).
const (
	titleLen = 80
	noteLen  = 500
)

var (
	openTagRe = regexp.MustCompile(`<([A-Za-z][A-Za-z0-9_:-]*)(?:\s[^<>]*)?>`)
	anyTagRe  = regexp.MustCompile(`</?[A-Za-z][A-Za-z0-9_:-]*(?:\s[^<>]*)?/?>`)
)

// shorten collapses whitespace and cuts s to at most n runes, at a word
// boundary when there is one in the second half, ending with "…".
func shorten(s string, n int) string {
	s = strings.Join(strings.Fields(s), " ")
	r := []rune(s)
	if len(r) <= n {
		return s
	}
	cut := r[:n-1] // leave room for the ellipsis
	if i := strings.LastIndex(string(cut), " "); i > len(string(cut))/2 {
		return strings.TrimRight(string(cut)[:i], " ") + "…"
	}
	return strings.TrimRight(string(cut), " ") + "…"
}

// cleanTitle turns a first user message into a title (§9.1.3): tag blocks
// and lone tags removed, whitespace collapsed, cut to titleLen.
func cleanTitle(s string) string {
	// Go's regexp has no backreferences, so blocks are matched by hand: an
	// opening tag, then the next closing tag of the same name.
	var b strings.Builder
	for {
		loc := openTagRe.FindStringSubmatchIndex(s)
		if loc == nil {
			b.WriteString(s)
			break
		}
		name := s[loc[2]:loc[3]]
		end := strings.Index(s[loc[1]:], "</"+name+">")
		b.WriteString(s[:loc[0]])
		if end < 0 { // no closing tag: drop just the tag
			s = s[loc[1]:]
			continue
		}
		s = s[loc[1]+end+len("</"+name+">"):]
		b.WriteString(" ")
	}
	return shorten(anyTagRe.ReplaceAllString(b.String(), " "), titleLen)
}
