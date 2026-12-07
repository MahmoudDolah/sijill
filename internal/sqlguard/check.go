package sqlguard

import (
	"fmt"
	"strings"
	"unicode"
	"unicode/utf8"
)

type tokKind int

const (
	tIdent  tokKind = iota // bare or quoted identifier (text is unquoted)
	tString                // 'literal'
	tNumber
	tParam // ?, ?1, :name, @name, $name
	tPunct // any other single character
)

type token struct {
	kind   tokKind
	text   string
	quoted bool // identifier was written "x", `x` or [x]
}

// tokenize is a small SQLite lexer: just enough to find statement
// boundaries and CTE names without being fooled by strings, quoted
// identifiers or comments. SQLite itself still parses the statement.
func tokenize(s string) ([]token, error) {
	var toks []token
	for i := 0; i < len(s); {
		c := s[i]
		switch {
		case c == ' ' || c == '\t' || c == '\n' || c == '\r' || c == '\f':
			i++
		case strings.HasPrefix(s[i:], "--"):
			end := strings.IndexByte(s[i:], '\n')
			if end < 0 {
				return toks, nil
			}
			i += end + 1
		case strings.HasPrefix(s[i:], "/*"):
			end := strings.Index(s[i+2:], "*/")
			if end < 0 {
				return toks, nil // SQLite accepts an unterminated comment at the end
			}
			i += 2 + end + 2
		case c == '\'':
			text, n, err := quoted(s[i:], '\'')
			if err != nil {
				return nil, err
			}
			toks = append(toks, token{kind: tString, text: text})
			i += n
		case c == '"' || c == '`':
			text, n, err := quoted(s[i:], c)
			if err != nil {
				return nil, err
			}
			toks = append(toks, token{kind: tIdent, text: text, quoted: true})
			i += n
		case c == '[':
			end := strings.IndexByte(s[i:], ']')
			if end < 0 {
				return nil, fmt.Errorf("unterminated [identifier")
			}
			toks = append(toks, token{kind: tIdent, text: s[i+1 : i+end], quoted: true})
			i += end + 1
		case c >= '0' && c <= '9' || c == '.' && i+1 < len(s) && s[i+1] >= '0' && s[i+1] <= '9':
			j := i + 1
			for j < len(s) && (isIdentByte(s, j) || s[j] == '.' ||
				(s[j] == '+' || s[j] == '-') && (s[j-1] == 'e' || s[j-1] == 'E')) {
				j++
			}
			toks = append(toks, token{kind: tNumber, text: s[i:j]})
			i = j
		case c == '?' || c == ':' || c == '@' || c == '$':
			j := i + 1
			for j < len(s) && isIdentByte(s, j) {
				j++
			}
			toks = append(toks, token{kind: tParam, text: s[i:j]})
			i = j
		case isIdentByte(s, i):
			j := i
			for j < len(s) && isIdentByte(s, j) {
				j++
			}
			toks = append(toks, token{kind: tIdent, text: s[i:j]})
			i = j
		default:
			toks = append(toks, token{kind: tPunct, text: s[i : i+1]})
			i++
		}
	}
	return toks, nil
}

// quoted reads a literal opened by q, where a doubled q is an escaped q.
// It returns the unescaped text and the number of bytes consumed.
func quoted(s string, q byte) (string, int, error) {
	var b strings.Builder
	for i := 1; i < len(s); i++ {
		if s[i] != q {
			b.WriteByte(s[i])
			continue
		}
		if i+1 < len(s) && s[i+1] == q {
			b.WriteByte(q)
			i++
			continue
		}
		return b.String(), i + 1, nil
	}
	return "", 0, fmt.Errorf("unterminated %c literal", q)
}

// isIdentByte reports whether s[i] can be part of a bare identifier. Bytes
// of non-ASCII characters count, as in SQLite.
func isIdentByte(s string, i int) bool {
	c := s[i]
	if c >= utf8.RuneSelf {
		return true
	}
	return c == '_' || c == '$' && i > 0 || unicode.IsLetter(rune(c)) || unicode.IsDigit(rune(c))
}

func isKeyword(t token, kw string) bool {
	return t.kind == tIdent && !t.quoted && strings.EqualFold(t.text, kw)
}

// Check applies the statement rules of SPEC §5.1 that the authorizer cannot:
// exactly one statement (Q2), which starts with SELECT or WITH (Q2), and no
// CTE named v_* (the CTE-spoofing rule under Q6). The errors wrap
// ErrSyntax or ErrForbidden.
func Check(sql string) error {
	toks, err := tokenize(sql)
	if err != nil {
		return fmt.Errorf("%w: %w", ErrSyntax, err)
	}
	// Trailing semicolons are harmless; any other one starts a second statement.
	for len(toks) > 0 && toks[len(toks)-1].kind == tPunct && toks[len(toks)-1].text == ";" {
		toks = toks[:len(toks)-1]
	}
	if len(toks) == 0 {
		return fmt.Errorf("%w: empty statement", ErrSyntax)
	}
	for _, t := range toks {
		if t.kind == tPunct && t.text == ";" {
			return fmt.Errorf("%w: only one statement is allowed", ErrForbidden)
		}
	}
	if !isKeyword(toks[0], "select") && !isKeyword(toks[0], "with") {
		return fmt.Errorf("%w: only SELECT or WITH ... SELECT is allowed", ErrForbidden)
	}
	if name, ok := viewNamedCTE(toks); ok {
		return fmt.Errorf("%w: a CTE may not be named %q: names starting with v_ are reserved for the views", ErrForbidden, name)
	}
	return nil
}

// viewNamedCTE finds a CTE definition whose name starts with v_. A CTE
// definition is `name [(columns)] AS [NOT] [MATERIALIZED] (`, which no other
// SQLite construct matches: a table alias is `v_x AS alias`, and CAST's
// `AS type` is never followed by a parenthesis. This catches CTEs in
// subqueries too.
func viewNamedCTE(toks []token) (string, bool) {
	for i, t := range toks {
		if t.kind != tIdent || !strings.HasPrefix(strings.ToLower(t.text), "v_") {
			continue
		}
		j := i + 1
		if j < len(toks) && toks[j].kind == tPunct && toks[j].text == "(" {
			j = skipParens(toks, j)
		}
		if j >= len(toks) || !isKeyword(toks[j], "as") {
			continue
		}
		j++
		if j < len(toks) && isKeyword(toks[j], "not") {
			j++
		}
		if j < len(toks) && isKeyword(toks[j], "materialized") {
			j++
		}
		if j < len(toks) && toks[j].kind == tPunct && toks[j].text == "(" {
			return t.text, true
		}
	}
	return "", false
}

// skipParens returns the index after the parenthesis that closes toks[open].
func skipParens(toks []token, open int) int {
	depth := 0
	for i := open; i < len(toks); i++ {
		if toks[i].kind != tPunct {
			continue
		}
		switch toks[i].text {
		case "(":
			depth++
		case ")":
			depth--
			if depth == 0 {
				return i + 1
			}
		}
	}
	return len(toks)
}
