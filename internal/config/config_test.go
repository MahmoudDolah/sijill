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

func TestStorePathOrder(t *testing.T) {
	file := write(t, "store:\n  path: ~/f.db\n")
	none := filepath.Join(t.TempDir(), "none.yaml")
	tests := []struct {
		name, path string
		env        map[string]string
		want       string
	}{
		{"env wins", file, map[string]string{"SIJILL_STORE_PATH": "/e.db", "XDG_DATA_HOME": "/d"}, "/e.db"},
		{"file over XDG", file, map[string]string{"XDG_DATA_HOME": "/d"}, "/home/u/f.db"},
		{"XDG over home", none, map[string]string{"XDG_DATA_HOME": "/d"}, "/d/sijill/sijill.db"},
		{"home", none, nil, "/home/u/.local/share/sijill/sijill.db"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			cfg, err := Load(tt.path, false, "/home/u", func(k string) string { return tt.env[k] })
			if err != nil || cfg.Store.Path != tt.want {
				t.Errorf("store.path = %q, %v; want %q", cfg.Store.Path, err, tt.want)
			}
		})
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
		{"bad pattern", "scrub:\n  extra_patterns: [\"(\"]\n", "", "extra_patterns[0]"},
		{"zero idle", "projector:\n  summaries:\n    enabled: true\n    model: m\n    idle_minutes: 0\n", "", "idle_minutes"},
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

// A pattern can hold a comma ({6,8}); splitting the variable on commas
// would turn it into other patterns, which scrub stored content for good.
func TestListFromEnv(t *testing.T) {
	none := filepath.Join(t.TempDir(), "none.yaml")
	tests := []struct {
		name, val string
		want      []string
	}{
		{"one pattern with a comma", `EMP-[0-9]{6,8}`, []string{`EMP-[0-9]{6,8}`}},
		{"one per line", "EMP-[0-9]{6,8}\nfoo\\d+\n", []string{`EMP-[0-9]{6,8}`, `foo\d+`}},
		{"list", `["EMP-[0-9]{6,8}", 'foo\d+']`, []string{`EMP-[0-9]{6,8}`, `foo\d+`}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			cfg, err := Load(none, false, "/home/u", func(k string) string {
				if k == "SIJILL_SCRUB_EXTRA_PATTERNS" {
					return tt.val
				}
				return ""
			})
			if err != nil {
				t.Fatal(err)
			}
			if got := cfg.Scrub.ExtraPatterns; strings.Join(got, "\x00") != strings.Join(tt.want, "\x00") {
				t.Errorf("extra_patterns = %q, want %q", got, tt.want)
			}
		})
	}
	if _, err := Load(none, false, "/home/u", func(k string) string {
		if k == "SIJILL_SCRUB_EXTRA_PATTERNS" {
			return `["unclosed`
		}
		return ""
	}); err == nil {
		t.Error("a malformed list was accepted")
	}
}

// idle_minutes is read only when summaries run, so an unused 0 is no error.
func TestIdleMinutesUnusedWhenSummariesOff(t *testing.T) {
	for _, body := range []string{
		"projector:\n  summaries:\n    enabled: false\n    idle_minutes: 0\n",
		"projector:\n  enabled: false\n  summaries:\n    enabled: true\n    model: m\n    idle_minutes: 0\n",
	} {
		if _, err := Load(write(t, body), true, "/h", func(string) string { return "" }); err != nil {
			t.Errorf("%q: %v", body, err)
		}
	}
}
