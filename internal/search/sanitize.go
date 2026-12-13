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

// kind is the role of a token in a sanitized query.
type kind int

const (
	term    kind = iota // a word or phrase, rendered
	op                  // AND, OR or NOT
	open                // (
	closing             // )
)

type token struct {
	text string
	kind kind
}

// Sanitize rewrites a query into FTS5 syntax that allows only terms,
// "phrases", OR, AND, NOT, parentheses and a trailing * (SPEC §6.3). Any
// other token, such as a column filter or NEAR, is quoted, so it is searched
// as text. It then repairs the operators and parentheses (see repair) and
// reports whether it had to. Should the result still fail to parse, use
// Fallback.
func Sanitize(q string) (string, bool) {
	var toks []token
	for _, p := range lex(q) {
		switch {
		case p.phrase:
			if strings.TrimSpace(p.text) != "" {
				toks = append(toks, token{render(p, quote(p.text)), term})
			}
		case !p.prefix && p.text == "(":
			toks = append(toks, token{p.text, open})
		case !p.prefix && p.text == ")":
			toks = append(toks, token{p.text, closing})
		case !p.prefix && (p.text == "OR" || p.text == "AND" || p.text == "NOT"):
			toks = append(toks, token{p.text, op})
		case isBareword(p.text) && p.text != "NEAR": // NEAR( is an operator; quote the word to be safe
			toks = append(toks, token{render(p, p.text), term})
		default:
			toks = append(toks, token{render(p, quote(p.text)), term})
		}
	}
	toks, repaired := repair(toks)
	out := make([]string, len(toks))
	for i, t := range toks {
		out[i] = t.text
	}
	return strings.Join(out, " "), repaired
}

// repair makes the operators and parentheses parse (SPEC §6.3). In FTS5,
// AND, OR and NOT are all binary, so a model's "a AND NOT b" or a trailing
// "OR" is a syntax error. The rules, applied until none does:
//
//   - an unmatched ")" is dropped and an unmatched "(" is closed at the end;
//   - "AND NOT" becomes "NOT";
//   - a NOT with no term or group on its left is dropped together with the
//     term or group it applies to: FTS5 cannot search for "everything but
//     b", and searching b instead would invert the query;
//   - any other operator without a term or group on each side is dropped;
//   - empty parentheses are dropped.
func repair(toks []token) ([]token, bool) {
	repaired := false
	depth := 0
	kept := toks[:0:0]
	for _, t := range toks {
		switch t.kind {
		case open:
			depth++
		case closing:
			if depth == 0 {
				repaired = true
				continue
			}
			depth--
		}
		kept = append(kept, t)
	}
	for ; depth > 0; depth-- {
		kept, repaired = append(kept, token{")", closing}), true
	}
	toks = kept

	for {
		from, to, ok := nextRepair(toks)
		if !ok {
			return toks, repaired
		}
		toks, repaired = append(toks[:from:from], toks[to:]...), true
	}
}

// nextRepair finds the next span to drop. Empty parentheses, AND NOT and a
// NOT with no left operand come first, so that in "a OR NOT b" the NOT
// takes b with it before the OR is seen as dangling.
func nextRepair(toks []token) (from, to int, ok bool) {
	ends := func(i int) bool { return i >= 0 && (toks[i].kind == term || toks[i].kind == closing) }
	starts := func(i int) bool { return i < len(toks) && (toks[i].kind == term || toks[i].kind == open) }
	isOp := func(i int, text string) bool { return i < len(toks) && toks[i].kind == op && toks[i].text == text }
	for i, t := range toks {
		switch {
		case t.kind == open && i+1 < len(toks) && toks[i+1].kind == closing:
			return i, i + 2, true
		case isOp(i, "AND") && isOp(i+1, "NOT"):
			return i, i + 1, true
		case isOp(i, "NOT") && !ends(i-1) && starts(i+1):
			return i, operandEnd(toks, i+1), true
		}
	}
	for i, t := range toks {
		if t.kind == op && (!ends(i-1) || !starts(i+1)) {
			return i, i + 1, true
		}
	}
	return 0, 0, false
}

// operandEnd returns the index just past the term or parenthesized group
// that starts at i. Parentheses are balanced when it is called.
func operandEnd(toks []token, i int) int {
	if toks[i].kind != open {
		return i + 1
	}
	depth := 0
	for j := i; j < len(toks); j++ {
		switch toks[j].kind {
		case open:
			depth++
		case closing:
			if depth--; depth == 0 {
				return j + 1
			}
		}
	}
	return len(toks)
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
