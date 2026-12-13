// Package search turns model-written search queries into FTS5 queries and
// builds the ranked search SQL (SPEC §6.3). It does no I/O; the store runs
// the SQL.
package search

import (
	"strings"
	"unicode/utf8"
)

// part is one lexical piece of a user query.
type part struct {
	text   string // word text, or phrase contents without the quotes
	phrase bool   // written as "…"
	prefix bool   // followed by * (phrases) or ending in * (words)
}

// lex splits a query into words, "phrases" and parentheses. An unterminated
// phrase runs to the end of the query. A NUL counts as a space: FTS5 would
// read it as the end of the query and fail with a non-syntax error.
func lex(q string) []part {
	q = strings.ReplaceAll(q, "\x00", " ")
	var parts []part
	for i := 0; i < len(q); {
		c := q[i]
		switch c {
		case ' ', '\t', '\n', '\r':
			i++
		case '(', ')':
			parts = append(parts, part{text: string(c)})
			i++
		case '"':
			end := strings.IndexByte(q[i+1:], '"')
			var text string
			if end < 0 {
				text, i = q[i+1:], len(q)
			} else {
				text, i = q[i+1:i+1+end], i+1+end+1
			}
			p := part{text: text, phrase: true}
			if i < len(q) && q[i] == '*' {
				p.prefix = true
				i++
			}
			parts = append(parts, p)
		default:
			j := i
			for j < len(q) && !strings.ContainsRune(" \t\n\r()\"", rune(q[j])) {
				j++
			}
			w := q[i:j]
			p := part{text: w}
			if len(w) > 1 && strings.HasSuffix(w, "*") {
				p.text, p.prefix = strings.TrimRight(w, "*"), true
			}
			parts = append(parts, p)
			i = j
		}
	}
	return parts
}

// isBareword reports whether FTS5 accepts s unquoted: ASCII letters, digits
// and underscore, or any non-ASCII character.
func isBareword(s string) bool {
	if s == "" {
		return false
	}
	for _, r := range s {
		if r >= utf8.RuneSelf {
			continue
		}
		if r != '_' && (r < '0' || r > '9') && (r < 'a' || r > 'z') && (r < 'A' || r > 'Z') {
			return false
		}
	}
	return true
}

func quote(s string) string { return `"` + strings.ReplaceAll(s, `"`, `""`) + `"` }

func render(p part, text string) string {
	if p.prefix {
		return text + "*"
	}
	return text
}

// Sanitize rewrites a query into FTS5 syntax that allows only terms,
// "phrases", OR, AND, NOT, parentheses and a trailing * (SPEC §6.3). Any
// other token, such as a column filter or NEAR, is quoted, so it is searched
// as text. The result can still fail to parse (a leading NOT, a dangling OR,
// unbalanced parentheses); use Fallback then.
func Sanitize(q string) string {
	var out []string
	for _, p := range lex(q) {
		switch {
		case p.phrase:
			if strings.TrimSpace(p.text) != "" {
				out = append(out, render(p, quote(p.text)))
			}
		case !p.prefix && (p.text == "(" || p.text == ")" || p.text == "OR" || p.text == "AND" || p.text == "NOT"):
			out = append(out, p.text)
		case isBareword(p.text) && p.text != "NEAR": // NEAR( is an operator; quote the word to be safe
			out = append(out, render(p, p.text))
		default:
			out = append(out, render(p, quote(p.text)))
		}
	}
	return strings.Join(out, " ")
}

// Fallback quotes every token of the query, operators included, so the
// result always parses: an implicit AND of terms and phrases. Bare
// parentheses are dropped.
func Fallback(q string) string {
	var out []string
	for _, p := range lex(q) {
		if (!p.phrase && (p.text == "(" || p.text == ")")) || strings.TrimSpace(p.text) == "" {
			continue
		}
		out = append(out, render(p, quote(p.text)))
	}
	return strings.Join(out, " ")
}
