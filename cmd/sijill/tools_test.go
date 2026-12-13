package main

import (
	"bytes"
	"context"
	"encoding/json"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/MahmoudDolah/sijill/internal/store"
)

// fixtureStore loads testdata/fixtures/store-events.json into a temp store.
func fixtureStore(t *testing.T) string {
	t.Helper()
	ctx := context.Background()
	raw, err := os.ReadFile("../../testdata/fixtures/store-events.json")
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "sijill.db")
	s, err := store.Open(ctx, path, store.Options{Logger: slog.New(slog.DiscardHandler)})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	evs, err := s.ParseEvents(raw)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.Append(ctx, evs); err != nil {
		t.Fatal(err)
	}
	return path
}

func runCLI(t *testing.T, args ...string) (code int, stdout, stderr string) {
	t.Helper()
	var out, errw bytes.Buffer
	code = run(context.Background(), args, &out, &errw)
	return code, out.String(), errw.String()
}

func TestToolCommands(t *testing.T) {
	db := fixtureStore(t)
	tests := []struct {
		name     string
		args     []string
		wantCode int
		wantOut  []string // substrings of stdout
		wantErr  string   // substring of stderr
	}{
		{"search", []string{"search", "--db", db, "rounding", "function"}, exitOK,
			[]string{"fx-billing #2", "«rounding»", "1 of 1", "query: rounding function"}, ""},
		{"search filters", []string{"search", "--db", db, "--session", "fx-deploy", "--kind", "tool_result", "smoke"}, exitOK,
			[]string{"tool/tool_result bash", "«smoke»"}, ""},
		{"search no hits", []string{"search", "--db", db, "xylophone"}, exitOK, []string{"no matches", "hint:"}, ""},
		{"search repaired", []string{"search", "--db", db, "rounding", "OR"}, exitOK, []string{"query: rounding\n", "hint: Your query was changed"}, ""},
		{"search no query", []string{"search", "--db", db}, exitUsage, nil, "missing query"},
		{"read window", []string{"read", "--db", db, "--session", "fx-deploy", "--before", "1", "--after", "0"}, exitOK,
			[]string{"session fx-deploy, 5 events", "earlier events", "#4", "smoke: 12 passed", "#5"}, ""},
		{"read range", []string{"read", "--db", db, "--session", "fx-billing", "--from", "5", "--to", "6"}, exitOK,
			[]string{"#5", "roundHalfEven in src/money.go", "#6", "user/note"}, ""},
		{"read bad mode", []string{"read", "--db", db, "--from", "1"}, exitFailure, nil, "invalid_argument"},
		{"read unknown", []string{"read", "--db", db, "01ZZZZZZZZZZZZZZZZZZZZZZZZ"}, exitFailure, nil, "not_found"},
		{"query", []string{"query", "--db", db, "--param", "fx-billing", "SELECT kind, count(*) AS n FROM v_events WHERE session_id = ? GROUP BY kind ORDER BY kind"}, exitOK,
			[]string{"kind", "message", "tool_call", "(5 rows,"}, ""},
		{"query typed param", []string{"query", "--db", db, "--param", "4", "SELECT seq FROM v_events WHERE seq = ? AND session_id = 'fx-deploy'"}, exitOK,
			[]string{"(1 rows,"}, ""},
		{"query forbidden", []string{"query", "--db", db, "SELECT * FROM events"}, exitFailure, nil, "forbidden"},
		{"describe", []string{"describe", "--db", db}, exitOK,
			[]string{"store       11 events in 2 sessions", "fx-deploy", "billing-service", "v_events(event_id", "Search:"}, ""},
		{"describe include", []string{"describe", "--db", db, "--include", "views"}, exitOK, []string{"v_tool_calls("}, ""},
		{"missing store", []string{"search", "--db", filepath.Join(t.TempDir(), "none.db"), "x"}, exitFailure, nil, "cannot open store"},
		{"input conflict", []string{"search", "--db", db, "--input", `{"query":"x"}`, "--limit", "3"}, exitUsage, nil, "--input cannot be combined"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			code, out, errw := runCLI(t, tt.args...)
			if code != tt.wantCode {
				t.Fatalf("exit %d, want %d\nstdout:\n%s\nstderr:\n%s", code, tt.wantCode, out, errw)
			}
			for _, w := range tt.wantOut {
				if !strings.Contains(out, w) {
					t.Errorf("stdout lacks %q:\n%s", w, out)
				}
			}
			if !strings.Contains(errw, tt.wantErr) {
				t.Errorf("stderr = %q, want %q", errw, tt.wantErr)
			}
		})
	}
}

func TestToolCommandsJSON(t *testing.T) {
	db := fixtureStore(t)

	code, out, errw := runCLI(t, "search", "--db", db, "--json", "--input", `{"query":"deploy*","limit":1}`)
	if code != exitOK {
		t.Fatalf("exit %d: %s", code, errw)
	}
	var res struct {
		Hits []struct {
			EventID string `json:"event_id"`
		} `json:"hits"`
		TotalEstimate int  `json:"total_estimate"`
		NextOffset    *int `json:"next_offset"`
	}
	if err := json.Unmarshal([]byte(out), &res); err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	if len(res.Hits) != 1 || res.TotalEstimate != 2 || res.NextOffset == nil || *res.NextOffset != 1 {
		t.Errorf("result %+v", res)
	}

	// Errors are printed as the tool's error object in --json mode.
	code, out, _ = runCLI(t, "query", "--db", db, "--json", "PRAGMA table_info(events)")
	if code != exitFailure || !strings.Contains(out, `"code": "forbidden"`) {
		t.Errorf("exit %d, stdout %s", code, out)
	}

	// The read output for a hit links back to the same event.
	code, out, _ = runCLI(t, "read", "--db", db, "--json", res.Hits[0].EventID)
	if code != exitOK || !strings.Contains(out, res.Hits[0].EventID) || !strings.Contains(out, `"missing_event_ids": []`) {
		t.Errorf("read by id: exit %d\n%s", code, out)
	}
}
