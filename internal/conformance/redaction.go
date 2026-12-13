package conformance

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/MahmoudDolah/sijill/internal/store"
)

func testRedaction(t *testing.T, newBackend func(t *testing.T) Backend) {
	ctx := context.Background()

	t.Run("by event id", func(t *testing.T) {
		b := newBackend(t)
		big := "shared " + strings.Repeat("x", 40000)
		target := msg("s1", "2026-12-01T10:00:00Z", "the launch code is zebra "+big)
		target.Attrs = map[string]any{"sijill.k": "v"}
		res := mustAppend(t, b.Store,
			target,
			msg("s1", "2026-12-01T10:00:01Z", "unrelated zebra"),
			msg("s2", "2026-12-01T10:00:02Z", "the launch code is zebra "+big), // same blob
		)
		before := mustGet(t, b.Store, res[0].EventID)

		// Derived rows that depend on the target, as the projector will write them.
		exec(t, b, `INSERT INTO l0_facts (generation, key, value, source_event_ids, as_of_event_id, updated_at)
		            VALUES (0, 'note:x', 'launch code zebra', json_array(?), ?, 't')`, before.EventID, before.EventID)
		exec(t, b, `INSERT INTO provenance VALUES ('l0_facts', 0, 'note:x', ?)`, before.EventID)
		exec(t, b, `INSERT INTO l1_session_summaries (generation, session_id, title, summary, input_hash, as_of_event_id, created_at)
		            VALUES (0, 's1', 'Launch codes', 'zebra', 'h', ?, 't')`, before.EventID)
		exec(t, b, `INSERT INTO provenance VALUES ('l1_session_summaries', 0, 's1', ?)`, before.EventID)
		exec(t, b, `INSERT INTO l1_entities VALUES (0, 'path', '/launch', ?, 's1', 't')`, before.EventID)
		exec(t, b, `INSERT INTO llm_cache VALUES ('h1', 'l1_session_summaries', 'm', 'zebra summary', 't'), ('h2', 'x', 'm', 'other', 't')`)
		exec(t, b, `INSERT INTO llm_cache_sources VALUES ('h1', ?), ('h2', ?)`, before.EventID, res[1].EventID)

		rr, err := b.Store.Redact(ctx, store.RedactRequest{Target: store.RedactTarget{EventIDs: []string{before.EventID}}, Reason: "test"})
		if err != nil {
			t.Fatalf("Redact: %v", err)
		}
		if len(rr.EventIDs) != 1 || rr.RedactionEventID == "" {
			t.Fatalf("Redact result = %+v", rr)
		}

		after := mustGet(t, b.Store, before.EventID)
		if !after.Redacted || after.Content != nil || after.Payload != nil || after.Attrs != nil || after.BlobSHA256 != "" {
			t.Errorf("redacted event still has content: %+v", after)
		}
		if after.Seq != before.Seq || after.TS != before.TS || after.Actor != before.Actor || after.Kind != before.Kind || after.SessionID != before.SessionID {
			t.Errorf("redaction changed the log's shape: before %+v after %+v", before, after)
		}
		if got := ftsMatch(t, b, "zebra"); len(got) != 2 || got[0] == before.EventID || got[1] == before.EventID {
			t.Errorf("FTS still finds the redacted event: %v", got)
		}
		if _, err := b.Store.GetBlob(ctx, before.BlobSHA256); err != nil {
			t.Errorf("blob shared with another event was deleted: %v", err)
		}
		exec(t, b, `INSERT INTO events_fts (events_fts) VALUES ('integrity-check')`)

		// Derived rows.
		if n := count(t, b, `SELECT count(*) FROM l0_facts WHERE key = 'note:x' AND stale = 1 AND value = ''`); n != 1 {
			t.Error("fact derived from the redacted event not invalidated")
		}
		if n := count(t, b, `SELECT count(*) FROM l1_session_summaries WHERE session_id = 's1' AND stale = 1 AND title IS NULL AND summary IS NULL`); n != 1 {
			t.Error("summary derived from the redacted event not invalidated")
		}
		if n := count(t, b, `SELECT count(*) FROM l1_entities WHERE event_id = ?`, before.EventID); n != 0 {
			t.Error("entity rows for the redacted event remain")
		}
		if n := count(t, b, `SELECT count(*) FROM llm_cache WHERE input_hash = 'h1'`); n != 0 {
			t.Error("cached model output built from the redacted event remains")
		}
		if n := count(t, b, `SELECT count(*) FROM llm_cache WHERE input_hash = 'h2'`); n != 1 {
			t.Error("unrelated cached model output was deleted")
		}

		// The redaction event: admin session, targets and reason, no content.
		red := mustGet(t, b.Store, rr.RedactionEventID)
		if red.SessionID != store.AdminSession || red.Kind != "redaction" || red.Content != nil {
			t.Errorf("redaction event = %+v", red)
		}
		var p struct {
			Target store.RedactTarget `json:"target"`
			Reason string             `json:"reason"`
		}
		if err := json.Unmarshal(red.Payload, &p); err != nil || p.Reason != "test" || len(p.Target.EventIDs) != 1 {
			t.Errorf("redaction payload = %s (%v)", red.Payload, err)
		}
		if strings.Contains(string(red.Payload), "zebra") {
			t.Error("redaction event records redacted content")
		}

		// Redacting the other holder of the blob deletes the blob.
		if _, err := b.Store.Redact(ctx, store.RedactRequest{Target: store.RedactTarget{EventIDs: []string{res[2].EventID}}}); err != nil {
			t.Fatal(err)
		}
		if _, err := b.Store.GetBlob(ctx, before.BlobSHA256); !errors.Is(err, store.ErrNotFound) {
			t.Errorf("orphaned blob not deleted: %v", err)
		}

		// Re-redacting is a no-op.
		again, err := b.Store.Redact(ctx, store.RedactRequest{Target: store.RedactTarget{EventIDs: []string{before.EventID}}})
		if err != nil || again.RedactionEventID != "" || len(again.EventIDs) != 0 {
			t.Errorf("re-redaction = %+v, %v; want nothing done", again, err)
		}
	})

	t.Run("tokens leave the index", func(t *testing.T) {
		// A delete marker hides a row from MATCH but can leave its tokens in
		// the index's stored segments; redaction must remove them (§11.2).
		b := newBackend(t)
		res := mustAppend(t, b.Store,
			msg("s1", "2026-12-01T10:00:00Z", "my codename is quokkalantern"),
			msg("s1", "2026-12-01T10:00:01Z", "something else"))
		stored := `SELECT count(*) FROM events_fts_data WHERE instr(block, 'quokkalant') > 0`
		if count(t, b, stored) == 0 {
			t.Fatal("the token is not in the index before redaction; the check below proves nothing")
		}
		if _, err := b.Store.Redact(ctx, store.RedactRequest{Target: store.RedactTarget{EventIDs: []string{res[0].EventID}}}); err != nil {
			t.Fatal(err)
		}
		if n := count(t, b, stored); n != 0 {
			t.Errorf("%d index blocks still hold a redacted token", n)
		}
		exec(t, b, `INSERT INTO events_fts (events_fts) VALUES ('integrity-check')`)
	})

	t.Run("session project", func(t *testing.T) {
		// sessions.project is copied from a session_start payload, which
		// redaction clears; v_sessions must not keep showing it.
		b := newBackend(t)
		start := func(ts, project string) store.Event {
			return store.Event{SessionID: "s1", TS: ts, Actor: "harness", Kind: "session_start",
				Payload: json.RawMessage(`{"project":"` + project + `"}`), Source: store.Source{Adapter: "conformance"}}
		}
		res := mustAppend(t, b.Store, start("2026-12-01T10:00:00Z", "secret-project"),
			msg("s1", "2026-12-01T10:00:01Z", "hello"), start("2026-12-01T10:00:02Z", "later-project"))
		project := func() string {
			var p *string
			if err := b.DB.QueryRowContext(ctx, `SELECT project FROM v_sessions WHERE session_id = 's1'`).Scan(&p); err != nil {
				t.Fatal(err)
			}
			if p == nil {
				return "<null>"
			}
			return *p
		}
		if got := project(); got != "secret-project" {
			t.Fatalf("project before redaction = %s", got)
		}
		if _, err := b.Store.Redact(ctx, store.RedactRequest{Target: store.RedactTarget{EventIDs: []string{res[0].EventID}}}); err != nil {
			t.Fatal(err)
		}
		if got := project(); got != "later-project" {
			t.Errorf("project after redacting the first session_start = %s, want later-project", got)
		}
		if _, err := b.Store.Redact(ctx, store.RedactRequest{Target: store.RedactTarget{EventIDs: []string{res[2].EventID}}}); err != nil {
			t.Fatal(err)
		}
		if got := project(); got != "<null>" {
			t.Errorf("project after redacting every session_start = %s, want NULL", got)
		}
	})

	t.Run("by session and time range", func(t *testing.T) {
		b := newBackend(t)
		res := mustAppend(t, b.Store,
			msg("s1", "2026-12-01T10:00:00Z", "one"), msg("s1", "2026-12-02T10:00:00Z", "two"),
			msg("s2", "2026-12-01T10:00:00Z", "three"), msg("s2", "2026-12-03T10:00:00Z", "four"))

		rr, err := b.Store.Redact(ctx, store.RedactRequest{Target: store.RedactTarget{SessionID: "s1"}})
		if err != nil || len(rr.EventIDs) != 2 {
			t.Fatalf("session redaction = %+v, %v", rr, err)
		}
		rr, err = b.Store.Redact(ctx, store.RedactRequest{Target: store.RedactTarget{Before: "2026-12-02T00:00:00Z"}})
		if err != nil || len(rr.EventIDs) != 1 || rr.EventIDs[0] != res[2].EventID {
			t.Fatalf("time-range redaction = %+v, %v; want only %s", rr, err, res[2].EventID)
		}
		if got := mustGet(t, b.Store, res[3].EventID); got.Redacted {
			t.Error("event outside every target was redacted")
		}
		// Redaction events are never targets.
		rr, err = b.Store.Redact(ctx, store.RedactRequest{Target: store.RedactTarget{SessionID: store.AdminSession}})
		if err != nil || len(rr.EventIDs) != 0 {
			t.Errorf("redacting the admin session = %+v, %v; want nothing", rr, err)
		}
		if n := count(t, b, `SELECT count(*) FROM events WHERE kind = 'redaction' AND session_id = ?`, store.AdminSession); n != 2 {
			t.Errorf("%d redaction events in the admin session, want 2", n)
		}
	})

	t.Run("dry run", func(t *testing.T) {
		b := newBackend(t)
		res := mustAppend(t, b.Store,
			msg("s1", "2026-12-01T10:00:00Z", "dry one"), msg("s2", "2026-12-01T10:00:01Z", "dry two"),
			msg("s2", "2026-12-03T10:00:00Z", "dry three"))
		rr, err := b.Store.Redact(ctx, store.RedactRequest{
			Target: store.RedactTarget{Before: "2026-12-02T00:00:00Z"}, Reason: "password=hunter22", DryRun: true})
		if err != nil {
			t.Fatalf("dry run: %v", err)
		}
		if !rr.DryRun || rr.RedactionEventID != "" || len(rr.EventIDs) != 2 || rr.EventIDs[0] != res[0].EventID ||
			strings.Join(rr.SessionIDs, ",") != "s1,s2" {
			t.Errorf("dry run result = %+v, want events %s and %s in s1,s2", rr, res[0].EventID, res[1].EventID)
		}
		if n := count(t, b, `SELECT count(*) FROM events WHERE redacted = 1 OR kind = 'redaction'`); n != 0 {
			t.Errorf("a dry run changed %d events", n)
		}
		if got := ftsMatch(t, b, "dry"); len(got) != 3 {
			t.Errorf("FTS after a dry run finds %d events, want 3", len(got))
		}

		// The real run records the reason scrubbed (§11.1).
		rr, err = b.Store.Redact(ctx, store.RedactRequest{
			Target: store.RedactTarget{Before: "2026-12-02T00:00:00Z"}, Reason: "password=hunter22"})
		if err != nil || len(rr.EventIDs) != 2 {
			t.Fatalf("redact = %+v, %v", rr, err)
		}
		if red := mustGet(t, b.Store, rr.RedactionEventID); strings.Contains(string(red.Payload), "hunter22") {
			t.Errorf("redaction event stores the reason unscrubbed: %s", red.Payload)
		}
	})

	t.Run("errors", func(t *testing.T) {
		b := newBackend(t)
		mustAppend(t, b.Store, msg("s1", "2026-12-01T10:00:00Z", "keep"))
		tests := []struct {
			name   string
			target store.RedactTarget
			want   error
		}{
			{"no target", store.RedactTarget{}, store.ErrInvalidArgument},
			{"unknown event", store.RedactTarget{EventIDs: []string{"01ARZ3NDEKTSV4RRFFQ69G5FAV"}}, store.ErrNotFound},
			{"unknown session", store.RedactTarget{SessionID: "nope"}, store.ErrNotFound},
			{"bad time", store.RedactTarget{Before: "soon"}, store.ErrInvalidArgument},
			{"empty range", store.RedactTarget{After: "2026-12-02T00:00:00Z", Before: "2026-12-01T00:00:00Z"}, store.ErrInvalidArgument},
		}
		for _, tt := range tests {
			if _, err := b.Store.Redact(ctx, store.RedactRequest{Target: tt.target}); !errors.Is(err, tt.want) {
				t.Errorf("%s: error = %v, want %v", tt.name, err, tt.want)
			}
		}
		if n := count(t, b, `SELECT count(*) FROM events WHERE redacted = 1 OR kind = 'redaction'`); n != 0 {
			t.Errorf("failed redactions changed %d events", n)
		}
	})
}
