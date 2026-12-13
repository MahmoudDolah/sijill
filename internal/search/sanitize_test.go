package search

import "testing"

func TestSanitize(t *testing.T) {
	tests := []struct{ in, want string }{
		{`price column`, `price column`},
		{`prc_usd`, `prc_usd`},
		{`"price column"`, `"price column"`},
		{`migrat*`, `migrat*`},
		{`"price col"*`, `"price col"*`},
		{`a OR b`, `a OR b`},
		{`a NOT b`, `a NOT b`},
		{`(a OR b) c`, `( a OR b ) c`},
		{`or and not`, `or and not`}, // lowercase words are plain terms in FTS5
		{`content:foo`, `"content:foo"`},
		{`NEAR(a b)`, `"NEAR" ( a b )`},
		{`NEAR`, `"NEAR"`},
		{`foo^`, `"foo^"`},
		{`prc-usd`, `"prc-usd"`},
		{`a.b*`, `"a.b"*`},
		{`*`, `"*"`},
		{`say "hi`, `say "hi"`},
		{`""`, ``},
		{`café`, `café`},
		{`it's`, `"it's"`},
		{"a\x00b", `a b`},
		{"\"a\x00b\"", `"a b"`},
	}
	for _, tt := range tests {
		if got, repaired := Sanitize(tt.in); got != tt.want || repaired {
			t.Errorf("Sanitize(%q) = %q, %v, want %q, false", tt.in, got, repaired, tt.want)
		}
	}
}

func TestSanitizeRepairs(t *testing.T) {
	tests := []struct{ in, want string }{
		{`a AND NOT b`, `a NOT b`},
		{`a AND (NOT b)`, `a`},
		{`a OR NOT b`, `a`},
		{`NOT b`, ``},
		{`NOT (b OR c) d`, `d`},
		{`a NOT`, `a`},
		{`hello OR`, `hello`},
		{`OR hello`, `hello`},
		{`hello OR OR world`, `hello OR world`},
		{`a AND OR b`, `a OR b`},
		{`a OR )`, `a`},
		{`(a OR`, `( a )`},
		{`(a OR b c`, `( a OR b c )`},
		{`a) b`, `a b`},
		{`a () b`, `a b`},
		{`a ( ( ) ) b`, `a b`},
		{`(NOT b) c`, `c`},
		{`AND`, ``},
		{`a AND AND NOT b`, `a NOT b`},
	}
	for _, tt := range tests {
		if got, repaired := Sanitize(tt.in); got != tt.want || !repaired {
			t.Errorf("Sanitize(%q) = %q, %v, want %q, true", tt.in, got, repaired, tt.want)
		}
	}
}

func TestFallback(t *testing.T) {
	tests := []struct{ in, want string }{
		{`NOT foo`, `"NOT" "foo"`},
		{`(a OR`, `"a" "OR"`},
		{`"x y" z*`, `"x y" "z"*`},
		{`a"b`, `"a" "b"`},
		{"a\x00b", `"a" "b"`},
	}
	for _, tt := range tests {
		if got := Fallback(tt.in); got != tt.want {
			t.Errorf("Fallback(%q) = %q, want %q", tt.in, got, tt.want)
		}
	}
}
