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

// redactStore makes a store with three notes: two in s1 (Dec 1 and 3), one
// in s2 (Dec 1). It returns the path and the event ids in that order.
func redactStore(t *testing.T) (string, []string) {
	t.Helper()
	t.Setenv("HOME", t.TempDir()) // no real config file
	t.Setenv("SIJILL_CONFIG", "")
	t.Setenv("SIJILL_STORE_PATH", "")
	path := filepath.Join(t.TempDir(), "sijill.db")
	s, err := store.Open(context.Background(), path, store.Options{Logger: slog.New(slog.DiscardHandler)})
	if err != nil {
		t.Fatal(err)
	}
	var evs []store.Event
	for _, e := range []struct{ session, ts, text string }{
		{"s1", "2026-12-01T10:00:00Z", "alpha secret"},
		{"s1", "2026-12-03T10:00:00Z", "beta"},
		{"s2", "2026-12-01T11:00:00Z", "gamma secret"},
	} {
		content := e.text
		evs = append(evs, store.Event{SessionID: e.session, TS: e.ts, Actor: "user", Kind: "note",
			Content: &content, Source: store.Source{Adapter: "test"}})
	}
	res, err := s.Append(context.Background(), evs)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	return path, []string{res[0].EventID, res[1].EventID, res[2].EventID}
}

// redactedIDs returns which of ids are redacted, in order.
func redactedIDs(t *testing.T, path string, ids []string) []string {
	t.Helper()
	s, err := store.Open(context.Background(), path, store.Options{MustExist: true, Logger: slog.New(slog.DiscardHandler)})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = s.Close() }()
	var out []string
	for _, id := range ids {
		ev, err := s.GetEvent(context.Background(), id)
		if err != nil {
			t.Fatal(err)
		}
		if ev.Redacted {
			out = append(out, id)
		}
	}
	return out
}

func TestRedactCmd(t *testing.T) {
	tests := []struct {
		name     string
		args     func(ids []string) []string
		stdin    string
		wantCode int
		redacted func(ids []string) []string
		wantOut  string
		wantErr  string
	}{
		{
			name:     "dry run changes nothing",
			args:     func([]string) []string { return []string{"--before", "2026-12-02T00:00:00Z", "--dry-run"} },
			wantCode: exitOK,
			redacted: func([]string) []string { return nil },
			wantOut:  "would redact 2 events in 2 sessions",
		},
		{
			name:     "confirmed",
			args:     func([]string) []string { return []string{"--session", "s1"} },
			stdin:    "y\n",
			wantCode: exitOK,
			redacted: func(ids []string) []string { return ids[:2] },
			wantOut:  "redacted 2 events in 1 sessions",
			wantErr:  "[y/N]",
		},
		{
			name:     "declined",
			args:     func([]string) []string { return []string{"--session", "s1"} },
			stdin:    "n\n",
			wantCode: exitFailure,
			redacted: func([]string) []string { return nil },
			wantErr:  "aborted; nothing changed",
		},
		{
			name:     "no input is no",
			args:     func([]string) []string { return []string{"--session", "s1"} },
			wantCode: exitFailure,
			redacted: func([]string) []string { return nil },
			wantErr:  "aborted",
		},
		{
			name: "yes, by event, with vacuum",
			args: func(ids []string) []string {
				return []string{"--event", ids[2], "--event", ids[0], "--yes", "--vacuum", "--reason", "test"}
			},
			wantCode: exitOK,
			redacted: func(ids []string) []string { return []string{ids[0], ids[2]} },
			wantOut:  "redacted 2 events in 2 sessions",
		},
		{
			name: "selectors combine with AND",
			args: func([]string) []string {
				return []string{"--session", "s1", "--after", "2026-12-02T00:00:00Z", "--yes"}
			},
			wantCode: exitOK,
			redacted: func(ids []string) []string { return ids[1:2] },
		},
		{
			name:     "nothing matches",
			args:     func([]string) []string { return []string{"--before", "2020-01-01T00:00:00Z"} },
			wantCode: exitOK,
			redacted: func([]string) []string { return nil },
			wantOut:  "nothing to redact",
		},
		{
			name:     "vacuum alone",
			args:     func([]string) []string { return []string{"--vacuum"} },
			wantCode: exitOK,
			redacted: func([]string) []string { return nil },
		},
		{
			name:     "no target",
			args:     func([]string) []string { return nil },
			wantCode: exitUsage,
			redacted: func([]string) []string { return nil },
			wantErr:  "give at least one of",
		},
		{
			name:     "bad time",
			args:     func([]string) []string { return []string{"--before", "soon", "--yes"} },
			wantCode: exitUsage,
			redacted: func([]string) []string { return nil },
		},
		{
			name:     "unknown session",
			args:     func([]string) []string { return []string{"--session", "nope", "--yes"} },
			wantCode: exitFailure,
			redacted: func([]string) []string { return nil },
			wantErr:  "not found",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			path, ids := redactStore(t)
			var stdout, stderr bytes.Buffer
			args := append([]string{"--db", path}, tt.args(ids)...)
			code := redactCmd(context.Background(), args, &stdout, &stderr, strings.NewReader(tt.stdin))
			if code != tt.wantCode {
				t.Fatalf("exit %d, want %d; stdout:\n%s\nstderr:\n%s", code, tt.wantCode, stdout.String(), stderr.String())
			}
			if got, want := strings.Join(redactedIDs(t, path, ids), ","), strings.Join(tt.redacted(ids), ","); got != want {
				t.Errorf("redacted %q, want %q", got, want)
			}
			if !strings.Contains(stdout.String(), tt.wantOut) {
				t.Errorf("stdout = %q, want %q", stdout.String(), tt.wantOut)
			}
			if !strings.Contains(stderr.String(), tt.wantErr) {
				t.Errorf("stderr = %q, want %q", stderr.String(), tt.wantErr)
			}
		})
	}
}

func TestRedactCmdJSON(t *testing.T) {
	path, ids := redactStore(t)
	var stdout, stderr bytes.Buffer
	code := run(context.Background(), []string{"redact", "--db", path, "--event", ids[1], "--dry-run", "--json"}, &stdout, &stderr)
	if code != exitOK {
		t.Fatalf("exit %d: %s", code, stderr.String())
	}
	var got store.RedactResult
	if err := json.Unmarshal(stdout.Bytes(), &got); err != nil {
		t.Fatalf("%v: %s", err, stdout.String())
	}
	if !got.DryRun || len(got.EventIDs) != 1 || got.EventIDs[0] != ids[1] || len(got.SessionIDs) != 1 {
		t.Errorf("JSON result = %+v", got)
	}
}
