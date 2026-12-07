package store

import (
	"fmt"
	"strings"
	"time"
	"unicode/utf8"
)

// Content limits (SPEC §3.4).
const (
	maxIndexedBytes = 32768
	headBytes       = 24576
	tailBytes       = 8192
	truncMarker     = "\n…[truncated]…\n"
)

// tsLayout is the normalized timestamp form (SPEC §3.3): UTC, exactly six
// fractional digits, trailing Z. Go layouts are written with the reference
// time Mon Jan 2 15:04:05 MST 2006, not with %-style verbs.
const tsLayout = "2006-01-02T15:04:05.000000Z"

// normalizeTS parses an RFC 3339 timestamp and returns it in tsLayout.
// Digits past the sixth are truncated, not rounded, so normalization never
// moves a time across a second boundary.
func normalizeTS(s string) (string, error) {
	t, err := time.Parse(time.RFC3339Nano, s)
	if err != nil {
		return "", fmt.Errorf("ts %q is not RFC 3339: %w", s, ErrInvalidArgument)
	}
	return formatTS(t)
}

func formatTS(t time.Time) (string, error) {
	t = t.UTC().Truncate(time.Microsecond)
	if y := t.Year(); y < 1 || y > 9999 {
		return "", fmt.Errorf("ts year %d out of range: %w", y, ErrInvalidArgument)
	}
	return t.Format(tsLayout), nil
}

// truncateContent returns the indexed form of s and whether it was cut. s
// must be valid UTF-8. Over the limit, the head keeps at most headBytes and
// the tail at most tailBytes, each cut on a character boundary.
func truncateContent(s string) (string, bool) {
	if len(s) <= maxIndexedBytes {
		return s, false
	}
	head := headBytes
	for head > 0 && !utf8.RuneStart(s[head]) {
		head-- // back up to the first byte of the character that straddles the cut
	}
	tail := len(s) - tailBytes
	for tail < len(s) && !utf8.RuneStart(s[tail]) {
		tail++ // move forward past the straddling character
	}
	var b strings.Builder
	b.Grow(head + len(truncMarker) + len(s) - tail)
	b.WriteString(s[:head])
	b.WriteString(truncMarker)
	b.WriteString(s[tail:])
	return b.String(), true
}
