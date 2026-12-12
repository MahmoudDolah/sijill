// Package scrub replaces secrets with [REDACTED:<type>] before anything is
// written to the store (SPEC §11.1).
package scrub

import (
	"fmt"
	"regexp"
	"strings"
)

// Pattern is one secret detector. If Re has a capture group named "secret",
// only that group is replaced, so "password=hunter22" becomes
// "password=[REDACTED:password]" and the key name stays searchable.
// Otherwise the whole match is replaced.
type Pattern struct {
	Name string
	Re   *regexp.Regexp
}

// NewPattern compiles a configured pattern (sijill.yaml scrub.extra_patterns).
func NewPattern(name, expr string) (Pattern, error) {
	if name == "" {
		return Pattern{}, fmt.Errorf("scrub: pattern name is empty")
	}
	re, err := regexp.Compile(expr)
	if err != nil {
		return Pattern{}, fmt.Errorf("scrub: pattern %q: %w", name, err)
	}
	return Pattern{Name: name, Re: re}, nil
}

// DefaultPatterns returns the built-in detectors, most specific first. It is
// a function, not a package-level var, so callers can't mutate a shared list.
func DefaultPatterns() []Pattern {
	// regexp.MustCompile panics on a bad expression; that is fine for
	// constant expressions, which tests exercise.
	p := func(name, expr string) Pattern { return Pattern{Name: name, Re: regexp.MustCompile(expr)} }
	return []Pattern{
		p("private_key", `-----BEGIN [A-Z0-9 ]*PRIVATE KEY-----[\s\S]*?-----END [A-Z0-9 ]*PRIVATE KEY-----`),
		p("aws_access_key", `\b(?:AKIA|ASIA)[0-9A-Z]{16}\b`),
		p("aws_secret_key", `(?i)aws_secret_access_key["']?\s*[=:]\s*["']?(?P<secret>[A-Za-z0-9/+=]{40})`),
		p("google_api_key", `\bAIza[0-9A-Za-z_-]{35}\b`),
		p("github_token", `\b(?:gh[pousr]_[A-Za-z0-9]{36,255}|github_pat_[A-Za-z0-9_]{22,255})\b`),
		p("slack_token", `\bxox[abposr]-[A-Za-z0-9-]{10,}\b`),
		p("slack_webhook", `https://hooks\.slack\.com/services/[A-Za-z0-9_/]+`),
		p("stripe_key", `\b[rs]k_live_[0-9A-Za-z]{24,}\b`),
		p("llm_api_key", `\bsk-(?:ant-|proj-)?[A-Za-z0-9_-]{32,}`),
		p("jwt", `\beyJ[A-Za-z0-9_-]{10,}\.eyJ[A-Za-z0-9_-]{10,}\.[A-Za-z0-9_-]{10,}`),
		p("bearer_token", `(?i)\bbearer\s+(?P<secret>[A-Za-z0-9\-._~+/]{16,}=*)`),
		p("password", `(?i)(?:password|passwd|pwd|api[_-]?key|secret[_-]?key|client[_-]?secret|access[_-]?token|auth[_-]?token)["']?\s*[=:]\s*(?P<secret>"[^"\s]{4,}"|'[^'\s]{4,}'|[^\s"'&,;]{4,})`),
	}
}

// Scrubber applies patterns in order. It holds only compiled regexps, which
// are safe for concurrent use.
type Scrubber struct {
	patterns []Pattern
}

// New returns a Scrubber with the default patterns followed by extra.
func New(extra ...Pattern) *Scrubber {
	return &Scrubber{patterns: append(DefaultPatterns(), extra...)}
}

// String returns s with every secret replaced, and how many were replaced.
func (s *Scrubber) String(in string) (string, int) {
	total := 0
	for _, p := range s.patterns {
		idx := p.Re.SubexpIndex("secret") // -1 when the pattern has no such group
		var n int
		in, n = replace(in, p, idx)
		total += n
	}
	return in, total
}

func replace(in string, p Pattern, group int) (string, int) {
	matches := p.Re.FindAllStringSubmatchIndex(in, -1)
	if matches == nil {
		return in, 0
	}
	marker := "[REDACTED:" + p.Name + "]"
	var b strings.Builder
	last, n := 0, 0
	for _, m := range matches {
		// m holds start/end pairs: m[0:2] is the whole match, m[2g:2g+2] group g.
		start, end := m[0], m[1]
		if group > 0 && m[2*group] >= 0 {
			start, end = m[2*group], m[2*group+1]
		}
		b.WriteString(in[last:start])
		b.WriteString(marker)
		last = end
		n++
	}
	b.WriteString(in[last:])
	return b.String(), n
}

// Value scrubs every string inside a decoded JSON value (maps, slices,
// strings), returning the new value and the number of replacements. Map keys
// are left alone, but a string under a key is scrubbed as "key=value", so
// {"password": "hunter22"} is caught as password=hunter22 would be. Other
// types pass through unchanged.
func (s *Scrubber) Value(v any) (any, int) {
	switch x := v.(type) {
	case string:
		return s.String(x)
	case map[string]any:
		total := 0
		for k, val := range x {
			var (
				nv any
				n  int
			)
			if str, ok := val.(string); ok {
				nv, n = s.keyed(k, str)
			} else {
				nv, n = s.Value(val)
			}
			x[k] = nv
			total += n
		}
		return x, total
	case []any:
		total := 0
		for i, val := range x {
			nv, n := s.Value(val)
			x[i] = nv
			total += n
		}
		return x, total
	default:
		return v, 0
	}
}

// keyed scrubs a string value as "key=value" and returns the value part. If
// a match reached into the key, the value is scrubbed on its own instead.
func (s *Scrubber) keyed(key, val string) (string, int) {
	prefix := key + "="
	out, n := s.String(prefix + val)
	if rest, ok := strings.CutPrefix(out, prefix); ok {
		return rest, n
	}
	return s.String(val)
}
