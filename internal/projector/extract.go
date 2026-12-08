package projector

import (
	"path"
	"regexp"
	"strings"
	"unicode/utf8"
)

// Entity types (SPEC §9.1.1).
const (
	TypeURL     = "url"
	TypePath    = "path"
	TypeError   = "error"
	TypeGitRef  = "git_ref"
	TypeTool    = "tool"
	TypeCommand = "command"
)

// maxEntitiesPerEvent caps what one event contributes (§9.1.1).
const maxEntitiesPerEvent = 100

// Entity is one extracted (type, value) pair.
type Entity struct {
	Type, Value string
}

// Source is what the extractors see of one event.
type Source struct {
	Kind    string         // message, note, tool_call, tool_result
	Name    string         // a tool call's name
	Content string         // the event's text
	Args    map[string]any // a tool call's arguments, when they are a JSON object
}

var (
	urlRe    = regexp.MustCompile("https?://[^\\s<>\"'`]+")
	errorRe  = regexp.MustCompile(`\b(?:[A-Za-z_][A-Za-z0-9_]*\.)*[A-Z][A-Za-z0-9_]*(?:Error|Exception)\b`)
	errnoRe  = regexp.MustCompile(`\b(?:EACCES|EADDRINUSE|ECONNREFUSED|ECONNRESET|EEXIST|EISDIR|ENOENT|ENOTDIR|EPERM|EPIPE|ETIMEDOUT)\b`)
	wordRe   = regexp.MustCompile(`[A-Za-z0-9_-]+`) // SHA candidates: runs that a SHA must fill exactly
	shaRe    = regexp.MustCompile(`^[0-9a-f]{7,40}$`)
	onBranch = regexp.MustCompile(`On branch ([A-Za-z0-9._/-]+)`)
	refRe    = regexp.MustCompile(`^[A-Za-z0-9._/-]+$`)
	extRe    = regexp.MustCompile(`[^.]\.[A-Za-z0-9]{1,8}$`)
	lineRe   = regexp.MustCompile(`(?::\d+){1,2}$`)
	assignRe = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*=`)
	cmdRe    = regexp.MustCompile(`^[A-Za-z0-9._+-]{1,64}$`)
)

// Extract returns the entities of one event, deduplicated and capped.
func Extract(src Source) []Entity {
	c := collector{seen: map[Entity]bool{}}
	if src.Kind == "tool_call" {
		c.add(TypeTool, src.Name)
		if cmd := commandOf(src.Args); cmd != "" {
			c.add(TypeCommand, firstWord(cmd))
			for _, b := range gitBranches(cmd) {
				c.add(TypeGitRef, b)
			}
		}
	}
	text := src.Content
	if src.Kind == "tool_call" && src.Args != nil {
		text = strings.Join(stringValues(src.Args, nil), "\n") // argument values, not escaped JSON
	}
	if src.Kind == "tool_result" {
		for _, m := range onBranch.FindAllStringSubmatch(text, -1) {
			c.add(TypeGitRef, validRef(m[1]))
		}
	}
	for _, w := range wordRe.FindAllString(text, -1) {
		if shaRe.MatchString(w) && strings.ContainsAny(w, "0123456789") && strings.ContainsAny(w, "abcdef") {
			c.add(TypeGitRef, w)
		}
	}
	for _, e := range errorRe.FindAllString(text, -1) {
		c.add(TypeError, e)
	}
	for _, e := range errnoRe.FindAllString(text, -1) {
		c.add(TypeError, e)
	}
	for _, u := range urlRe.FindAllString(text, -1) {
		c.add(TypeURL, trimURL(u))
	}
	for _, p := range paths(text) {
		c.add(TypePath, p)
	}
	return c.out
}

type collector struct {
	seen map[Entity]bool
	out  []Entity
}

func (c *collector) add(typ, value string) {
	if value == "" || len(c.out) >= maxEntitiesPerEvent {
		return
	}
	e := Entity{typ, value}
	if !c.seen[e] {
		c.seen[e] = true
		c.out = append(c.out, e)
	}
}

// stringValues collects every string in a decoded JSON value, in key order
// as Go's map iteration gives it; order does not matter to a set.
func stringValues(v any, out []string) []string {
	switch x := v.(type) {
	case string:
		out = append(out, x)
	case map[string]any:
		for _, e := range x {
			out = stringValues(e, out)
		}
	case []any:
		for _, e := range x {
			out = stringValues(e, out)
		}
	}
	return out
}

func trimURL(u string) string {
	for u != "" {
		last := u[len(u)-1]
		switch {
		case strings.IndexByte(".,;:!?'\"*", last) >= 0:
		case last == ')' && strings.Count(u, "(") < strings.Count(u, ")"):
		case last == ']' && strings.Count(u, "[") < strings.Count(u, "]"):
		default:
			return u
		}
		u = u[:len(u)-1]
	}
	return u
}

// paths applies the §9.1.1 path rule to every token of text.
func paths(text string) []string {
	var out []string
	tokens := strings.FieldsFunc(text, func(r rune) bool {
		return r == ' ' || r == '\t' || r == '\n' || r == '\r' || strings.ContainsRune("\"'`()<>[]{},;=", r)
	})
	for _, tok := range tokens {
		if strings.Contains(tok, "://") {
			continue
		}
		tok = strings.Trim(tok, "*")
		tok = strings.TrimRight(tok, ".,:;")
		tok = lineRe.ReplaceAllString(tok, "")
		tok = strings.TrimRight(tok, ".,:;")
		if n := utf8.RuneCountInString(tok); n < 2 || n > 512 || strings.Contains(tok, "//") {
			continue
		}
		if isPath(tok) {
			out = append(out, tok)
		}
	}
	return out
}

func isPath(tok string) bool {
	last := path.Base(tok)
	switch {
	case strings.HasPrefix(tok, "~/"), strings.HasPrefix(tok, "./"), strings.HasPrefix(tok, "../"):
		return len(strings.TrimLeft(tok, "~./")) > 0
	case strings.HasPrefix(tok, "/"):
		return strings.Count(strings.Trim(tok, "/"), "/") >= 1 || extRe.MatchString(last)
	default:
		return strings.Contains(tok, "/") && extRe.MatchString(last)
	}
}

// commandOf returns a tool call's shell command, if it has one.
func commandOf(args map[string]any) string {
	for _, k := range []string{"command", "cmd"} {
		if s, ok := args[k].(string); ok {
			return s
		}
	}
	return ""
}

var wrappers = map[string]bool{"sudo": true, "env": true, "time": true, "nohup": true}

// shellKeywords start compound commands; they name no program.
var shellKeywords = map[string]bool{"for": true, "while": true, "until": true, "if": true, "case": true, "select": true}

// firstWord is the program a command runs (§9.1.1 command rule).
func firstWord(cmd string) string {
	fields := strings.Fields(cmd)
	wrapped := false
	for _, f := range fields {
		f = strings.Trim(f, `"'`)
		switch {
		case assignRe.MatchString(f):
			continue
		case wrappers[f]:
			wrapped = true
			continue
		case wrapped && strings.HasPrefix(f, "-"):
			continue // a wrapper's own flags
		}
		w := path.Base(f)
		if cmdRe.MatchString(w) && !shellKeywords[w] {
			return w
		}
		return ""
	}
	return ""
}

// gitBranches finds branch names in the git commands of a shell command line.
func gitBranches(cmd string) []string {
	var tokens []string
	for _, f := range strings.Fields(cmd) {
		tokens = append(tokens, strings.Trim(f, `"'`))
	}
	var out []string
	for i := 0; i < len(tokens); i++ {
		if path.Base(tokens[i]) != "git" {
			continue
		}
		args := commandArgs(tokens[i+1:])
		// Global options before the subcommand; -C and -c take a value.
		for len(args) > 0 && strings.HasPrefix(args[0], "-") {
			if args[0] == "-C" || args[0] == "-c" {
				args = args[1:]
			}
			args = args[1:]
		}
		if len(args) == 0 {
			continue
		}
		sub, rest := args[0], args[1:]
		switch sub {
		case "checkout", "switch":
			if v := flagValue(rest, "-b", "-B", "-c", "-C"); v != "" {
				out = append(out, validRef(v))
			} else if pos := positional(rest); len(pos) > 0 {
				out = append(out, validRef(pos[0]))
			}
		case "branch", "merge", "rebase":
			if pos := positional(rest); len(pos) > 0 {
				out = append(out, validRef(pos[0]))
			}
		case "push":
			if pos := positional(rest); len(pos) > 1 {
				out = append(out, validRef(pos[1]))
			}
		}
	}
	return out
}

// commandArgs cuts a token list at the first shell separator.
func commandArgs(tokens []string) []string {
	for i, t := range tokens {
		if t == "&&" || t == "||" || t == ";" || t == "|" {
			return tokens[:i]
		}
		if strings.HasSuffix(t, ";") {
			out := append(append([]string(nil), tokens[:i]...), strings.TrimSuffix(t, ";"))
			return out
		}
	}
	return tokens
}

func flagValue(args []string, names ...string) string {
	for i, a := range args {
		for _, n := range names {
			if a == n && i+1 < len(args) {
				return args[i+1]
			}
		}
	}
	return ""
}

// positional returns the arguments that are not flags, up to "--".
func positional(args []string) []string {
	var out []string
	for _, a := range args {
		if a == "--" {
			break
		}
		if !strings.HasPrefix(a, "-") {
			out = append(out, a)
		}
	}
	return out
}

func validRef(s string) string {
	if !refRe.MatchString(s) || strings.HasPrefix(s, "-") || s == "." || s == ".." || s == "HEAD" {
		return ""
	}
	return s
}
