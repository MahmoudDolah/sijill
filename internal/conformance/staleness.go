package conformance

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/MahmoudDolah/sijill/internal/store"
	"github.com/MahmoudDolah/sijill/internal/tools"
)

// testStaleness checks that derived values report stale correctly before
// and after projection (SPEC §9.5, §13).
func testStaleness(t *testing.T, newBackend func(t *testing.T) Backend) {
	ctx := context.Background()
	project := func(t *testing.T, b Backend) {
		t.Helper()
		if err := b.Project(ctx); err != nil {
			t.Fatal(err)
		}
	}
	// row reads one row through memory_query, the public surface.
	row := func(t *testing.T, b Backend, sql string) string {
		t.Helper()
		rows := call(t, b, tools.Query, sqlInput(sql))["rows"].([]any)
		if len(rows) != 1 {
			t.Fatalf("%s: %d rows, want 1", sql, len(rows))
		}
		return jsonString(rows[0])
	}
	start := func(session, ts, name string) store.Event {
		return store.Event{SessionID: session, TS: ts, Actor: "harness", Kind: "session_start",
			Payload: json.RawMessage(`{"project":"` + name + `"}`), Source: store.Source{Adapter: "conformance"}}
	}

	t.Run("project.current", func(t *testing.T) {
		b := newBackend(t)
		mustAppend(t, b.Store, start("a", "2026-12-01T10:00:00Z", "alpha"))
		project(t, b)
		if got := row(t, b, `SELECT key, value, stale FROM v_facts`); got != `["project.current","alpha",0]` {
			t.Fatalf("after projection: %s", got)
		}

		mustAppend(t, b.Store, start("b", "2026-12-02T10:00:00Z", "beta"))
		if got := row(t, b, `SELECT value, stale FROM v_facts`); got != `["alpha",1]` {
			t.Errorf("before projection: %s, want the old value marked stale", got)
		}
		facts := list(call(t, b, tools.Describe, `{"include":["facts"]}`), "facts")
		if len(facts) != 1 || facts[0]["stale"] != true {
			t.Errorf("memory_describe facts %v", facts)
		}

		project(t, b)
		if got := row(t, b, `SELECT value, stale FROM v_facts`); got != `["beta",0]` {
			t.Errorf("after projection: %s", got)
		}
	})

	t.Run("redacted note", func(t *testing.T) {
		b := newBackend(t)
		note := msg("s1", "2026-12-01T10:00:00Z", "remember the launch code zebra")
		note.Actor, note.Kind = "user", "note"
		res := mustAppend(t, b.Store, note)
		project(t, b)
		if got := row(t, b, `SELECT value, stale FROM v_facts`); got != `["remember the launch code zebra",0]` {
			t.Fatalf("note fact %s", got)
		}
		redact(t, b, res[0].EventID)
		if got := row(t, b, `SELECT value, stale FROM v_facts`); got != `["",1]` {
			t.Errorf("after redaction: %s, want a stale placeholder without content", got)
		}
		project(t, b)
		if n := count(t, b, `SELECT count(*) FROM v_facts`); n != 0 {
			t.Errorf("%d facts after projection, want the note's fact gone", n)
		}
	})

	t.Run("redacted first message", func(t *testing.T) {
		b := newBackend(t)
		res := mustAppend(t, b.Store,
			msg("s1", "2026-12-01T10:00:00Z", "where is the zebra config"),
			msg("s1", "2026-12-01T10:00:01Z", "and the deploy script"),
		)
		if got := row(t, b, `SELECT title, title_stale FROM v_sessions WHERE session_id = 's1'`); got != `[null,null]` {
			t.Errorf("before projection: %s, want no title yet", got)
		}
		project(t, b)
		if got := row(t, b, `SELECT title, title_stale FROM v_sessions WHERE session_id = 's1'`); got != `["where is the zebra config",0]` {
			t.Fatalf("title %s", got)
		}
		hits := list(call(t, b, tools.Search, `{"query":"deploy"}`), "hits")
		if len(hits) != 1 || hits[0]["session_title"] != "where is the zebra config" || hits[0]["session_title_stale"] != false {
			t.Errorf("search hit title %v", hits)
		}

		redact(t, b, res[0].EventID)
		if got := row(t, b, `SELECT title, title_stale FROM v_sessions WHERE session_id = 's1'`); got != `[null,1]` {
			t.Errorf("after redaction: %s, want a stale placeholder without content", got)
		}
		project(t, b)
		if got := row(t, b, `SELECT title, title_stale FROM v_sessions WHERE session_id = 's1'`); got != `["and the deploy script",0]` {
			t.Errorf("after projection: %s", got)
		}
		var s1 map[string]any
		for _, s := range list(call(t, b, tools.Describe, `{"include":["sessions"]}`), "recent_sessions") {
			if s["session_id"] == "s1" {
				s1 = s
			}
		}
		if s1 == nil || s1["title"] != "and the deploy script" || s1["title_stale"] != false {
			t.Errorf("memory_describe session s1 %v", s1)
		}
	})
}

func redact(t *testing.T, b Backend, id string) {
	t.Helper()
	if _, err := b.Store.Redact(context.Background(), store.RedactRequest{
		Target: store.RedactTarget{EventIDs: []string{id}}, Reason: "conformance"}); err != nil {
		t.Fatal(err)
	}
}
