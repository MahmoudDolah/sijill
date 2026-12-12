package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func write(t *testing.T, body string) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), "sijill.yaml")
	if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	return p
}

func noEnv(string) string { return "" }

func TestDefaultsWhenMissing(t *testing.T) {
	cfg, err := Load(filepath.Join(t.TempDir(), "none.yaml"), false, "/home/u", noEnv)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Store.Path != "/home/u/.local/share/sijill/sijill.db" || cfg.Proxy.Listen != "127.0.0.1:8787" ||
		!cfg.Proxy.InjectTools || cfg.Proxy.Budget.MaxCalls != 8 || cfg.Admin.Listen != "127.0.0.1:8788" {
		t.Errorf("defaults %+v", cfg)
	}
	if _, err := Load(filepath.Join(t.TempDir(), "none.yaml"), true, "/home/u", noEnv); err == nil {
		t.Error("a required missing file was accepted")
	}
}

func TestFileAndEnv(t *testing.T) {
	p := write(t, `
store:
  path: ~/data/s.db
proxy:
  upstream: http://127.0.0.1:11434/v1
  inject_l0: false
  budget: {max_calls: 3}
scrub:
  extra_patterns: ['foo\d+']
`)
	env := map[string]string{"SIJILL_PROXY_LISTEN": "127.0.0.1:9999", "SIJILL_PROXY_BUDGET_MAX_SECONDS": "2.5",
		"SIJILL_PROXY_INJECT_TOOLS": "false"}
	cfg, err := Load(p, true, "/home/u", func(k string) string { return env[k] })
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Store.Path != "/home/u/data/s.db" || cfg.Proxy.Upstream != "http://127.0.0.1:11434/v1" || cfg.Proxy.InjectL0 ||
		cfg.Proxy.InjectTools || cfg.Proxy.Listen != "127.0.0.1:9999" || cfg.Proxy.Budget.MaxCalls != 3 ||
		cfg.Proxy.Budget.MaxResultTokens != 12000 || cfg.Proxy.Budget.MaxSeconds != 2.5 || cfg.Scrub.ExtraPatterns[0] != `foo\d+` {
		t.Errorf("loaded %+v", cfg)
	}
}

func TestErrors(t *testing.T) {
	tests := []struct{ name, body, env, want string }{
		{"unknown key", "proxy:\n  listn: x\n", "", "listn"},
		{"bad env int", "", "SIJILL_PROXY_L0_MAX_TOKENS=lots", "SIJILL_PROXY_L0_MAX_TOKENS"},
		{"bad value", "proxy:\n  queue_size: 0\n", "", "queue_size"},
		{"zero idle", "projector:\n  summaries:\n    idle_minutes: 0\n", "", "idle_minutes"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			k, v, _ := strings.Cut(tt.env, "=")
			_, err := Load(write(t, tt.body), true, "/h", func(s string) string {
				if s == k {
					return v
				}
				return ""
			})
			if err == nil || !strings.Contains(err.Error(), tt.want) {
				t.Errorf("err = %v, want it to mention %q", err, tt.want)
			}
		})
	}
	if _, err := Load(write(t, ""), true, "/h", noEnv); err != nil {
		t.Errorf("empty file: %v", err)
	}
}
