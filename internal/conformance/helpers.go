package conformance

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/MahmoudDolah/sijill/internal/store"
)

func str(s string) *string { return &s }

// msg returns a valid user message event.
func msg(session, ts, content string) store.Event {
	return store.Event{
		SessionID: session, TS: ts, Actor: "user", Kind: "message", Content: str(content),
		Payload: json.RawMessage(`{"role":"user"}`), Source: store.Source{Adapter: "conformance"},
	}
}

func mustAppend(t *testing.T, s Store, evs ...store.Event) []store.AppendResult {
	t.Helper()
	res, err := s.Append(context.Background(), evs)
	if err != nil {
		t.Fatalf("Append: %v", err)
	}
	if len(res) != len(evs) {
		t.Fatalf("Append returned %d results for %d events", len(res), len(evs))
	}
	return res
}

func mustGet(t *testing.T, s Store, id string) store.Event {
	t.Helper()
	ev, err := s.GetEvent(context.Background(), id)
	if err != nil {
		t.Fatalf("GetEvent(%s): %v", id, err)
	}
	return ev
}

func count(t *testing.T, b Backend, query string, args ...any) int {
	t.Helper()
	var n int
	if err := b.DB.QueryRowContext(context.Background(), query, args...).Scan(&n); err != nil {
		t.Fatalf("%s: %v", query, err)
	}
	return n
}

// ftsMatch returns the event ids FTS finds for q.
func ftsMatch(t *testing.T, b Backend, q string) []string {
	t.Helper()
	rows, err := b.DB.QueryContext(context.Background(),
		`SELECT e.event_id FROM events_fts JOIN events e ON e.id = events_fts.rowid WHERE events_fts MATCH ? ORDER BY e.id`, q)
	if err != nil {
		t.Fatalf("MATCH %q: %v", q, err)
	}
	defer rows.Close()
	var ids []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			t.Fatal(err)
		}
		ids = append(ids, id)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return ids
}

func exec(t *testing.T, b Backend, query string, args ...any) {
	t.Helper()
	if _, err := b.DB.ExecContext(context.Background(), query, args...); err != nil {
		t.Fatalf("%s: %v", query, err)
	}
}
