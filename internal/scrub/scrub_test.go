package scrub

import (
	"fmt"
	"strings"
	"testing"
)

func TestDefaultPatterns(t *testing.T) {
	s := New()
	tests := []struct {
		name string
		in   string
		want string
	}{
		{"private_key",
			"key:\n-----BEGIN RSA PRIVATE KEY-----\nMIIEow\nIBAAK\n-----END RSA PRIVATE KEY-----\ndone",
			"key:\n[REDACTED:private_key]\ndone"},
		{"openssh private key", "-----BEGIN OPENSSH PRIVATE KEY-----\nb3Bl\n-----END OPENSSH PRIVATE KEY-----", "[REDACTED:private_key]"},
		{"aws_access_key", "id=AKIAIOSFODNN7EXAMPLE ok", "id=[REDACTED:aws_access_key] ok"},
		{"aws_secret_key", "aws_secret_access_key = wJalrXUtnFEMI/K7MDENG/bPxRfiCYEXAMPLEKEY", "aws_secret_access_key = [REDACTED:aws_secret_key]"},
		{"google_api_key", "AIzaSyA-1234567890abcdefghijklmnopqrstu", "[REDACTED:google_api_key]"},
		{"github_token classic", "token ghp_" + strings.Repeat("a", 36), "token [REDACTED:github_token]"},
		{"github_token fine-grained", "github_pat_" + strings.Repeat("B", 30), "[REDACTED:github_token]"},
		{"slack_token", "xoxb-1234567890-abcdefghij", "[REDACTED:slack_token]"},
		{"slack_webhook", "post to https://hooks.slack.com/services/T000/B000/XXXX now", "post to [REDACTED:slack_webhook] now"},
		{"stripe_key", "sk_live_" + strings.Repeat("x", 24), "[REDACTED:stripe_key]"},
		{"llm_api_key anthropic", "sk-ant-" + strings.Repeat("k", 40), "[REDACTED:llm_api_key]"},
		{"llm_api_key openai", "OPENAI=sk-proj-" + strings.Repeat("Q", 40), "OPENAI=[REDACTED:llm_api_key]"},
		{"jwt", "eyJhbGciOiJIUzI1NiJ9.eyJzdWIiOiIxMjM0NTY3ODkwIn0.dozjgNryP4J3jVmNHl0w5N_XgL0n3I9PlFUP0THsR8U", "[REDACTED:jwt]"},
		{"bearer_token", "Authorization: Bearer abcdef0123456789xyz", "Authorization: Bearer [REDACTED:bearer_token]"},
		{"password assignment", "password=hunter22", "password=[REDACTED:password]"},
		{"password quoted", `DB_PASSWORD: "s3cr3t!x"`, `DB_PASSWORD: [REDACTED:password]`},
		{"api_key json", `{"api_key": "abcd1234"}`, `{"api_key": [REDACTED:password]}`},
		{"two secrets", "AKIAIOSFODNN7EXAMPLE and AKIAIOSFODNN7EXAMPL2", "[REDACTED:aws_access_key] and [REDACTED:aws_access_key]"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, n := s.String(tt.in)
			if got != tt.want {
				t.Errorf("String(%q)\n got %q\nwant %q", tt.in, got, tt.want)
			}
			if n == 0 {
				t.Errorf("replacement count = 0")
			}
		})
	}
}

func TestNoFalsePositives(t *testing.T) {
	s := New()
	for _, in := range []string{
		"the migration added column prc_v2",
		"password: ***", // too short to be a secret value
		"ask the user for their password",
		"see docs at https://example.com/api/key",
		"AKIA is a prefix but AKIA123 is too short",
		"sk-short",
		"bearer of bad news",
		"ghp_tooShort",
	} {
		if got, n := s.String(in); n != 0 || got != in {
			t.Errorf("String(%q) = %q (%d), want unchanged", in, got, n)
		}
	}
}

func TestValue(t *testing.T) {
	s := New()
	v := map[string]any{
		"cmd":                  "curl -H 'Authorization: Bearer abcdef0123456789xyz' x",
		"list":                 []any{"AKIAIOSFODNN7EXAMPLE", 3.0, true, nil},
		"AKIAIOSFODNN7EXAMPLE": "keys are not scrubbed",
	}
	got, n := s.Value(v)
	m := got.(map[string]any)
	if n != 2 {
		t.Errorf("count = %d, want 2", n)
	}
	if m["cmd"] != "curl -H 'Authorization: Bearer [REDACTED:bearer_token]' x" {
		t.Errorf("cmd = %q", m["cmd"])
	}
	if l := m["list"].([]any); l[0] != "[REDACTED:aws_access_key]" || l[1] != 3.0 {
		t.Errorf("list = %v", l)
	}
}

func TestExtraPattern(t *testing.T) {
	p, err := NewPattern("internal_id", `EMP-[0-9]{6}`)
	if err != nil {
		t.Fatal(err)
	}
	if got, _ := New(p).String("employee EMP-123456"); got != "employee [REDACTED:internal_id]" {
		t.Errorf("got %q", got)
	}
	if _, err := NewPattern("bad", `(`); err == nil {
		t.Error("NewPattern accepted an invalid expression")
	}
}

// A secret under a key that names it (a tool call's parsed arguments, say)
// is caught as the same text would be in content: "password=hunter22".
func TestValueKeyedSecret(t *testing.T) {
	s := New()
	tests := []struct {
		name string
		in   map[string]any
		key  string
		want any
	}{
		{"password", map[string]any{"password": "hunter22"}, "password", "[REDACTED:password]"},
		{"api_key", map[string]any{"api_key": "abcd1234"}, "api_key", "[REDACTED:password]"},
		{"nested", map[string]any{"env": map[string]any{"DB_PASSWORD": "s3cr3t!x"}}, "env",
			map[string]any{"DB_PASSWORD": "[REDACTED:password]"}},
		{"value with more text", map[string]any{"password": "hunter22 is set"}, "password", "[REDACTED:password] is set"},
		{"key that names no secret", map[string]any{"query": "hunter22"}, "query", "hunter22"},
		{"value too short", map[string]any{"password": "***"}, "password", "***"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, _ := s.Value(tt.in)
			g := got.(map[string]any)[tt.key]
			if fmt.Sprint(g) != fmt.Sprint(tt.want) {
				t.Errorf("%s = %v, want %v", tt.key, g, tt.want)
			}
		})
	}
}
