package main

import (
	"bytes"
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/MahmoudDolah/sijill/internal/store"
)

func seededStore(t *testing.T) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "sijill.db")
	st, err := store.Open(context.Background(), path, store.Options{})
	if err != nil {
		t.Fatal(err)
	}
	content := "Why does cmd/sijill/serve.go hang?"
	if _, err := st.Append(context.Background(), []store.Event{{SessionID: "s1", TS: "2026-12-01T10:00:00Z", Actor: "user",
		Kind: "message", Content: &content, Source: store.Source{Adapter: "test"}}}); err != nil {
		t.Fatal(err)
	}
	if err := st.Close(); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestProjectCommand(t *testing.T) {
	t.Setenv("SIJILL_CONFIG", writeConfig(t, "{}")) // not the developer's own config
	path := seededStore(t)
	tests := []struct {
		name string
		args []string
		code int
		want []string
	}{
		{"catch up", []string{"--db", path}, exitOK, []string{"l1_entities", "watermark 1", "caught up", "l1_session_titles", "l0_facts"}},
		{"rebuild one", []string{"--db", path, "--rebuild", "--projection", "l1_entities"}, exitOK,
			[]string{"l1_entities          v1  generation 1  watermark 1  1 events read  rebuilt", "l0_facts             v1  generation 0"}},
		{"unknown projection", []string{"--db", path, "--rebuild", "--projection", "nope"}, exitUsage, nil},
		{"projection needs rebuild", []string{"--db", path, "--projection", "l0_facts"}, exitUsage, nil},
		{"missing store", []string{"--db", filepath.Join(t.TempDir(), "none.db")}, exitFailure, nil},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var stdout, stderr bytes.Buffer
			code := run(context.Background(), append([]string{"project"}, tt.args...), &stdout, &stderr)
			if code != tt.code {
				t.Fatalf("exit %d, want %d; stderr %s", code, tt.code, stderr.String())
			}
			for _, w := range tt.want {
				if !strings.Contains(stdout.String(), w) {
					t.Errorf("output lacks %q:\n%s", w, stdout.String())
				}
			}
		})
	}

	var stdout, stderr bytes.Buffer
	run(context.Background(), []string{"search", "--db", path, "--json", "serve"}, &stdout, &stderr)
	if !strings.Contains(stdout.String(), `"session_title": "Why does cmd/sijill/serve.go hang?"`) {
		t.Errorf("search hit has no session title:\n%s", stdout.String())
	}
}

func writeConfig(t *testing.T, body string) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), "sijill.yaml")
	if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	return p
}

// TestProjectSummaries is M8's acceptance check: a rebuild with an
// unchanged prompt and model makes zero model calls.
func TestProjectSummaries(t *testing.T) {
	var calls atomic.Int64
	model := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		calls.Add(1)
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, `{"choices":[{"message":{"role":"assistant","content":"{\"title\":\"Serve hangs\",\"summary\":\"Why serve.go hangs.\",\"topics\":[\"serve\"]}"}}]}`)
	}))
	defer model.Close()
	t.Setenv("SIJILL_CONFIG", writeConfig(t, "projector:\n  summaries:\n    enabled: true\n    model: m\n    endpoint: "+model.URL+"/v1\n"))
	path := seededStore(t)

	steps := []struct {
		args  []string
		want  string
		calls int64
	}{
		{nil, "l1_session_summaries v1/p1/m  generation 1  watermark 1  1 summarized, 1 model calls, 0 failed  rebuilt", 1},
		{nil, "l1_session_summaries v1/p1/m  generation 1  watermark 1  0 summarized, 0 model calls, 0 failed  caught up", 1},
		{[]string{"--rebuild", "--projection", "l1_session_summaries"}, "generation 2  watermark 1  1 summarized, 0 model calls", 1},
	}
	for _, st := range steps {
		var stdout, stderr bytes.Buffer
		if code := run(context.Background(), append([]string{"project", "--db", path}, st.args...), &stdout, &stderr); code != exitOK {
			t.Fatalf("%v: exit %d: %s", st.args, code, stderr.String())
		}
		if !strings.Contains(stdout.String(), st.want) || calls.Load() != st.calls {
			t.Fatalf("%v: %d calls, output:\n%s", st.args, calls.Load(), stdout.String())
		}
	}

	var stdout, stderr bytes.Buffer
	run(context.Background(), []string{"describe", "--db", path, "--json"}, &stdout, &stderr)
	if !strings.Contains(stdout.String(), `"title": "Serve hangs"`) || !strings.Contains(stdout.String(), `"summary": "Why serve.go hangs."`) {
		t.Fatalf("describe does not show the summary:\n%s%s", stdout.String(), stderr.String())
	}
}
