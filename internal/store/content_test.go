package store

import (
	"errors"
	"strings"
	"testing"
	"unicode/utf8"
)

func TestNormalizeTS(t *testing.T) {
	tests := []struct {
		in, want string
		wantErr  bool
	}{
		{"2026-12-06T23:54:33.116198Z", "2026-12-06T23:54:33.116198Z", false},
		{"2026-12-06T23:54:33Z", "2026-12-06T23:54:33.000000Z", false},
		{"2026-12-07T01:54:33.5+02:00", "2026-12-06T23:54:33.500000Z", false},
		{"2026-12-06T23:54:33.116198999Z", "2026-12-06T23:54:33.116198Z", false}, // truncated, not rounded
		{"2026-12-06T23:54:33.9999999Z", "2026-12-06T23:54:33.999999Z", false},
		{"2026-12-06T23:54:33", "", true}, // no offset
		{"2026-12-06 23:54:33Z", "", true},
		{"yesterday", "", true},
		{"", "", true},
	}
	for _, tt := range tests {
		got, err := normalizeTS(tt.in)
		if tt.wantErr {
			if !errors.Is(err, ErrInvalidArgument) {
				t.Errorf("normalizeTS(%q) error = %v, want ErrInvalidArgument", tt.in, err)
			}
			continue
		}
		if err != nil || got != tt.want {
			t.Errorf("normalizeTS(%q) = %q, %v; want %q", tt.in, got, err, tt.want)
		}
	}
}

func TestTruncateContent(t *testing.T) {
	tests := []struct {
		name    string
		in      string
		wantCut bool
	}{
		{"empty", "", false},
		{"exactly the limit", strings.Repeat("a", maxIndexedBytes), false},
		{"one over", strings.Repeat("a", maxIndexedBytes+1), true},
		// 3-byte runes straddle both cut points: 24576 and len-8192 are not multiples of 3 here.
		{"multibyte straddling", "x" + strings.Repeat("€", 20000), true},
		{"4-byte runes", strings.Repeat("😀", 10000), true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, cut := truncateContent(tt.in)
			if cut != tt.wantCut {
				t.Fatalf("cut = %v, want %v", cut, tt.wantCut)
			}
			if !cut {
				if got != tt.in {
					t.Error("content changed although not cut")
				}
				return
			}
			if !utf8.ValidString(got) {
				t.Error("result is not valid UTF-8")
			}
			head, tail, ok := strings.Cut(got, truncMarker)
			if !ok {
				t.Fatal("marker missing")
			}
			if len(head) > headBytes || len(head) < headBytes-3 || !strings.HasPrefix(tt.in, head) {
				t.Errorf("head is %d bytes, want %d-3..%d and a prefix of the input", len(head), headBytes, headBytes)
			}
			if len(tail) > tailBytes || len(tail) < tailBytes-3 || !strings.HasSuffix(tt.in, tail) {
				t.Errorf("tail is %d bytes, want %d-3..%d and a suffix of the input", len(tail), tailBytes, tailBytes)
			}
			if len(got) > maxIndexedBytes+len(truncMarker) {
				t.Errorf("indexed form is %d bytes, over %d", len(got), maxIndexedBytes+len(truncMarker))
			}
		})
	}
	if n := len(truncMarker); n != 19 {
		t.Errorf("marker is %d bytes, SPEC §3.4 says 19", n)
	}
}
