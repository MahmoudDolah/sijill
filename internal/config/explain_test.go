package config

import (
	"os"
	"regexp"
	"slices"
	"strings"
	"testing"

	"go.yaml.in/yaml/v3"
)

func TestExplain(t *testing.T) {
	file := write(t, "proxy:\n  listen: 127.0.0.1:9000\n  budget: {max_calls: 4}\n  queue_size: 0\nadmin:\n  token: s3cret\n")
	env := map[string]string{"SIJILL_PROXY_UPSTREAM": "http://gpu:8080/v1", "XDG_DATA_HOME": "/xdg"}
	rep, err := Explain(file, true, "/home/u", func(k string) string { return env[k] })
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]Setting{}
	for _, s := range rep.Settings {
		got[s.Key] = s
	}
	tests := []struct {
		key    string
		value  any
		source string
	}{
		{"proxy.listen", "127.0.0.1:9000", "file"},
		{"proxy.budget.max_calls", 4, "file"},
		{"proxy.budget.max_seconds", 10.0, "default"},
		{"proxy.upstream", "http://gpu:8080/v1", "env SIJILL_PROXY_UPSTREAM"},
		{"store.path", "/xdg/sijill/sijill.db", "default (XDG_DATA_HOME)"},
		{"admin.token", "(set)", "file"},
	}
	for _, tt := range tests {
		if s := got[tt.key]; s.Value != tt.value || s.Source != tt.source {
			t.Errorf("%s = %v from %q, want %v from %q", tt.key, s.Value, s.Source, tt.value, tt.source)
		}
	}
	if !slices.Equal(Keys(), keysOf(rep.Settings)) {
		t.Errorf("settings %v, want every key %v", keysOf(rep.Settings), Keys())
	}
	if rep.File != file || len(rep.Errors) != 1 || !strings.Contains(rep.Errors[0], "queue_size") {
		t.Errorf("file %q, errors %q; want the queue_size error", rep.File, rep.Errors)
	}
	if _, err := Explain(write(t, "proxy:\n  listn: x\n"), true, "/home/u", noEnv); err == nil {
		t.Error("an unknown file key was accepted")
	}
}

func keysOf(ss []Setting) []string {
	var out []string
	for _, s := range ss {
		out = append(out, s.Key)
	}
	return out
}

func TestUnknownEnv(t *testing.T) {
	got := UnknownEnv([]string{"SIJILL_PROXY_LISTEN=x", "SIJILL_PROXY_LISTN=x", "SIJILL_CONFIG=/c", "HOME=/h",
		"SIJILL_ADMIN_TOKEN=t", "SIJILL_BUDGET_MAX_CALLS=3"})
	if want := []string{"SIJILL_BUDGET_MAX_CALLS", "SIJILL_PROXY_LISTN"}; !slices.Equal(got, want) {
		t.Errorf("UnknownEnv = %v, want %v", got, want)
	}
}

// SPEC §12's sijill.yaml example must list exactly the keys the code reads.
func TestSpecDocumentsEveryKey(t *testing.T) {
	spec, err := os.ReadFile("../../spec/SPEC.md")
	if err != nil {
		t.Fatal(err)
	}
	section := regexp.MustCompile("(?s)## 12\\. Configuration.*?```yaml\n(.*?)```").FindSubmatch(spec)
	if section == nil {
		t.Fatal("no yaml block in SPEC §12")
	}
	var tree map[string]any
	if err := yaml.Unmarshal(section[1], &tree); err != nil {
		t.Fatal(err)
	}
	documented := map[string]bool{}
	flattenAll(tree, "", documented)
	for _, k := range Keys() {
		if !documented[k] {
			t.Errorf("SPEC §12 does not document %s", k)
		}
		delete(documented, k)
	}
	for k := range documented {
		t.Errorf("SPEC §12 documents %s, which the code does not read", k)
	}
}

// flattenAll is flatten that also keeps keys with empty values.
func flattenAll(tree map[string]any, prefix string, out map[string]bool) {
	for k, v := range tree {
		key := k
		if prefix != "" {
			key = prefix + "." + k
		}
		if sub, ok := v.(map[string]any); ok {
			flattenAll(sub, key, out)
			continue
		}
		out[key] = true
	}
}
