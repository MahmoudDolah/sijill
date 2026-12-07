package main

import (
	"bytes"
	"context"
	"encoding/json"
	"log/slog"
	"path/filepath"
	"strings"
	"testing"

	"github.com/MahmoudDolah/sijill/internal/store"
)

func newStore(t *testing.T) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "sijill.db")
	s, err := store.Open(context.Background(), path, store.Options{Logger: slog.New(slog.DiscardHandler)})
	if err != nil {
		t.Fatal(err)
	}
	content := "hello"
	if _, err := s.Append(context.Background(), []store.Event{{
		SessionID: "s1", TS: "2026-12-01T10:00:00Z", Actor: "user", Kind: "note", Content: &content,
		Source: store.Source{Adapter: "test"},
	}}); err != nil {
		t.Fatal(err)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestDoctorHealthy(t *testing.T) {
	path := newStore(t)
	var stdout, stderr bytes.Buffer
	if code := run(context.Background(), []string{"doctor", "--db", path}, &stdout, &stderr); code != exitOK {
		t.Fatalf("exit %d, stdout:\n%s\nstderr:\n%s", code, stdout.String(), stderr.String())
	}
	for _, want := range []string{"healthy", "1 in 1 sessions", "fts5 ok", "migration 1 of 1", "l1_entities"} {
		if !strings.Contains(stdout.String(), want) {
			t.Errorf("output lacks %q:\n%s", want, stdout.String())
		}
	}
}

func TestDoctorJSON(t *testing.T) {
	path := newStore(t)
	var stdout, stderr bytes.Buffer
	if code := run(context.Background(), []string{"doctor", "--db", path, "--json"}, &stdout, &stderr); code != exitOK {
		t.Fatalf("exit %d: %s", code, stderr.String())
	}
	var got struct {
		Healthy bool  `json:"healthy"`
		Events  int64 `json:"events"`
	}
	if err := json.Unmarshal(stdout.Bytes(), &got); err != nil || !got.Healthy || got.Events != 1 {
		t.Errorf("JSON = %s (%v)", stdout.String(), err)
	}
}

func TestDoctorMissingStore(t *testing.T) {
	path := filepath.Join(t.TempDir(), "missing.db")
	var stdout, stderr bytes.Buffer
	if code := run(context.Background(), []string{"doctor", "--db", path}, &stdout, &stderr); code != exitFailure {
		t.Errorf("exit %d, want %d", code, exitFailure)
	}
	if matches, _ := filepath.Glob(path + "*"); len(matches) != 0 {
		t.Errorf("doctor created files: %v", matches)
	}
}

func TestDefaultStorePath(t *testing.T) {
	tests := []struct {
		env  map[string]string
		want string
	}{
		{map[string]string{"SIJILL_STORE_PATH": "/x/s.db", "XDG_DATA_HOME": "/d", "HOME": "/h"}, "/x/s.db"},
		{map[string]string{"XDG_DATA_HOME": "/d", "HOME": "/h"}, "/d/sijill/sijill.db"},
		{map[string]string{"HOME": "/h"}, "/h/.local/share/sijill/sijill.db"},
	}
	for _, tt := range tests {
		// A map lookup returns "" for missing keys, which matches os.Getenv.
		got, err := defaultStorePath(func(k string) string { return tt.env[k] })
		if err != nil || got != tt.want {
			t.Errorf("defaultStorePath(%v) = %q, %v; want %q", tt.env, got, err, tt.want)
		}
	}
}
