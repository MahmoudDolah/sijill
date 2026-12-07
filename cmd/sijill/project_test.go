package main

import (
	"bytes"
	"context"
	"path/filepath"
	"strings"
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
	path := seededStore(t)
	tests := []struct {
		name string
		args []string
		code int
		want []string
	}{
		{"catch up", []string{"--db", path}, exitOK, []string{"l1_entities", "watermark 1", "caught up", "l1_session_titles", "l0_facts"}},
		{"rebuild one", []string{"--db", path, "--rebuild", "--projection", "l1_entities"}, exitOK,
			[]string{"l1_entities        v1  generation 1  watermark 1  1 events read  rebuilt", "l0_facts           v1  generation 0"}},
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
