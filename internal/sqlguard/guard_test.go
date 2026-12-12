package sqlguard_test

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/MahmoudDolah/sijill/internal/sqlguard"
	"github.com/MahmoudDolah/sijill/internal/store"
)

func str(s string) *string { return &s }

// openGuard creates a temp store with a few events and a guard over it.
func openGuard(t *testing.T, opts sqlguard.Options) *sqlguard.Guard {
	t.Helper()
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "sijill.db")
	st, err := store.Open(ctx, path, store.Options{Logger: slog.New(slog.DiscardHandler)})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	src := store.Source{Adapter: "test"}
	_, err = st.Append(ctx, []store.Event{
		{SessionID: "s1", TS: "2026-12-01T10:00:00Z", Actor: "user", Kind: "message",
			Content: str(strings.Repeat("x", 5000)), Payload: json.RawMessage(`{"role":"user"}`), Source: src},
		{SessionID: "s1", TS: "2026-12-01T10:00:01Z", Actor: "assistant", Kind: "message",
			Content: str("hello"), Payload: json.RawMessage(`{"role":"assistant"}`), Source: src},
		{SessionID: "s1", TS: "2026-12-01T10:00:02Z", Actor: "assistant", Kind: "tool_call", Name: "memory_search",
			Payload: json.RawMessage(`{"tool_call_id":"t1","arguments":{}}`), Source: src, Internal: true},
	})
	if err != nil {
		t.Fatal(err)
	}
	g, err := sqlguard.Open(ctx, path, opts)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = g.Close() })
	return g
}

func TestCheck(t *testing.T) {
	tests := []struct {
		sql  string
		want error // nil, ErrSyntax or ErrForbidden
	}{
		{`SELECT 1`, nil},
		{`select 1;`, nil},
		{`  -- comment
		  WITH x AS (SELECT 1) SELECT * FROM x;;`, nil},
		{`SELECT ';' AS semi, "a;b" FROM v_events`, nil},
		{`SELECT 1 /* ; */`, nil},
		{`SELECT * FROM v_events AS v_alias`, nil},
		{`SELECT CAST(seq AS TEXT) AS v_x FROM v_events`, nil},
		{``, sqlguard.ErrSyntax},
		{`;`, sqlguard.ErrSyntax},
		{`SELECT 'unterminated`, sqlguard.ErrSyntax},
		{`SELECT 1; SELECT 2`, sqlguard.ErrForbidden},
		{`SELECT 1; DROP TABLE events`, sqlguard.ErrForbidden},
		{`PRAGMA table_info(events)`, sqlguard.ErrForbidden},
		{`ATTACH 'x.db' AS x`, sqlguard.ErrForbidden},
		{`INSERT INTO events DEFAULT VALUES`, sqlguard.ErrForbidden},
		{`EXPLAIN SELECT 1`, sqlguard.ErrForbidden},
		{`VALUES (1)`, sqlguard.ErrForbidden},
		{`WITH v_events AS (SELECT * FROM events) SELECT * FROM v_events`, sqlguard.ErrForbidden},
		{`WITH x AS (SELECT 1), V_Events(a) AS (SELECT 1) SELECT 1`, sqlguard.ErrForbidden},
		{`WITH "v_events" AS MATERIALIZED (SELECT 1) SELECT 1`, sqlguard.ErrForbidden},
		{`WITH [v_x] AS NOT MATERIALIZED (SELECT 1) SELECT 1`, sqlguard.ErrForbidden},
		{`SELECT * FROM (WITH v_y AS (SELECT * FROM meta) SELECT * FROM v_y)`, sqlguard.ErrForbidden},
	}
	for _, tt := range tests {
		err := sqlguard.Check(tt.sql)
		switch {
		case tt.want == nil && err != nil:
			t.Errorf("Check(%q) = %v, want ok", tt.sql, err)
		case tt.want != nil && !errors.Is(err, tt.want):
			t.Errorf("Check(%q) = %v, want %v", tt.sql, err, tt.want)
		}
	}
}

func TestQuerySafety(t *testing.T) {
	ctx := context.Background()
	g := openGuard(t, sqlguard.Options{})

	allowed := []string{
		`SELECT count(*) FROM v_events`,
		`SELECT count(*) FROM v_sessions`,
		`SELECT count(*) FROM v_tool_calls`,
		`SELECT count(*) FROM v_feedback`,
		`SELECT count(*) FROM v_facts`,
		`SELECT count(*) FROM v_entities`,
		`WITH x AS (SELECT * FROM v_events) SELECT count(*) FROM x`,
		`WITH RECURSIVE n(i) AS (SELECT 1 UNION ALL SELECT i + 1 FROM n WHERE i < 3) SELECT count(*) FROM n, v_sessions`,
		`SELECT e.event_id FROM v_events e JOIN v_sessions s USING (session_id) WHERE e.content LIKE '%hel%'`,
		`SELECT session_id, row_number() OVER (ORDER BY ts) FROM v_events`,
		`SELECT date(ts), group_concat(actor) FROM v_events GROUP BY 1`,
		`SELECT '{"a":1}' ->> '$.a'`,
	}
	for _, q := range allowed {
		if _, err := g.Query(ctx, q, nil, 0); err != nil {
			t.Errorf("%s: %v, want allowed", q, err)
		}
	}

	forbidden := []string{
		`SELECT * FROM events`,
		`SELECT * FROM meta`,
		`SELECT * FROM blobs`,
		`SELECT * FROM events_fts`,
		`SELECT * FROM sqlite_master`,
		`SELECT * FROM v_events WHERE event_id IN (SELECT event_id FROM events)`,
		`WITH x AS (SELECT payload FROM events) SELECT * FROM x`,
		`WITH v_events AS (SELECT * FROM events) SELECT * FROM v_events`,
		`SELECT load_extension('x')`,
		`SELECT zeroblob(1000000000)`,
		`SELECT hex(randomblob(10))`,
		`SELECT * FROM json_each('[1]')`,
		`PRAGMA table_info(events)`,
		`ATTACH 'x.db' AS x`,
		`SELECT 1; DELETE FROM events`,
		`DELETE FROM events`,
	}
	for _, q := range forbidden {
		_, err := g.Query(ctx, q, nil, 0)
		if !errors.Is(err, sqlguard.ErrForbidden) {
			t.Errorf("%s: %v, want ErrForbidden", q, err)
		}
	}

	for _, q := range []string{`SELECT FROM`, `SELECT nope FROM v_events`, `SELECT * FROM no_such_view`} {
		if _, err := g.Query(ctx, q, nil, 0); !errors.Is(err, sqlguard.ErrSyntax) && !errors.Is(err, sqlguard.ErrForbidden) {
			t.Errorf("%s: %v, want ErrSyntax or ErrForbidden", q, err)
		}
	}
	if _, err := g.Query(ctx, `SELECT nope FROM v_events`, nil, 0); !errors.Is(err, sqlguard.ErrSyntax) {
		t.Errorf("unknown column: %v, want ErrSyntax", err)
	}
	if _, err := g.Query(ctx, `SELECT ?`, nil, 0); !errors.Is(err, sqlguard.ErrSyntax) {
		t.Errorf("missing param: %v, want ErrSyntax", err)
	}
}

func TestQueryViewsHideInternal(t *testing.T) {
	g := openGuard(t, sqlguard.Options{})
	res, err := g.Query(context.Background(), `SELECT count(*) FROM v_events`, nil, 0)
	if err != nil {
		t.Fatal(err)
	}
	if got := res.Rows[0][0]; got != int64(2) {
		t.Errorf("v_events count = %v, want 2 (the internal event is hidden)", got)
	}
}

func TestQueryParamsAndCaps(t *testing.T) {
	ctx := context.Background()
	g := openGuard(t, sqlguard.Options{MaxCell: 100})

	res, err := g.Query(ctx, `SELECT content FROM v_events WHERE actor = ? AND seq >= ?`, []any{"user", int64(1)}, 0)
	if err != nil {
		t.Fatal(err)
	}
	if res.RowCount != 1 || !res.Truncated {
		t.Fatalf("got %d rows, truncated %v; want 1 row with a cut cell", res.RowCount, res.Truncated)
	}
	cell := res.Rows[0][0].(string)
	if n := len([]rune(cell)); n != 100 || !strings.HasSuffix(cell, "…") {
		t.Errorf("cell has %d runes, ends %q; want 100 ending in …", n, cell[len(cell)-6:])
	}

	res, err = g.Query(ctx, `WITH RECURSIVE n(i) AS (SELECT 1 UNION ALL SELECT i + 1 FROM n WHERE i < 1000) SELECT i FROM n`, nil, 0)
	if err != nil {
		t.Fatal(err)
	}
	if res.RowCount != sqlguard.DefaultRows || !res.Truncated {
		t.Errorf("default cap: %d rows, truncated %v", res.RowCount, res.Truncated)
	}
	res, err = g.Query(ctx, `WITH RECURSIVE n(i) AS (SELECT 1 UNION ALL SELECT i + 1 FROM n WHERE i < 1000) SELECT i FROM n`, nil, 10000)
	if err != nil {
		t.Fatal(err)
	}
	if res.RowCount != sqlguard.MaxRows {
		t.Errorf("max cap: %d rows, want %d", res.RowCount, sqlguard.MaxRows)
	}
	res, err = g.Query(ctx, `SELECT 1 WHERE 0`, nil, 0)
	if err != nil || res.RowCount != 0 || res.Truncated || res.Rows == nil {
		t.Errorf("empty result: %+v, %v", res, err)
	}
}

func TestQueryTimeout(t *testing.T) {
	g := openGuard(t, sqlguard.Options{Timeout: 200 * time.Millisecond})
	start := time.Now()
	_, err := g.Query(context.Background(),
		`WITH RECURSIVE c(x) AS (SELECT 1 UNION ALL SELECT x + 1 FROM c WHERE x < 1000000000000) SELECT count(*) FROM c`, nil, 0)
	if !errors.Is(err, sqlguard.ErrTimeout) {
		t.Fatalf("err = %v, want ErrTimeout", err)
	}
	if d := time.Since(start); d > 2*time.Second {
		t.Errorf("interrupt took %v", d)
	}
	// The pool must still work after an interrupted statement.
	if _, err := g.Query(context.Background(), `SELECT count(*) FROM v_events`, nil, 0); err != nil {
		t.Errorf("after timeout: %v", err)
	}
}

func TestQueryValueLimit(t *testing.T) {
	g := openGuard(t, sqlguard.Options{MaxValue: 1 << 16})
	_, err := g.Query(context.Background(), `SELECT printf('%.*c', 1000000, 'x')`, nil, 0)
	if !errors.Is(err, sqlguard.ErrTooLarge) {
		t.Errorf("err = %v, want ErrTooLarge", err)
	}
}

// Named parameters are not bound (params bind to ? placeholders); using one
// is the model's mistake, so it is a syntax error, not an internal one.
func TestQueryNamedParams(t *testing.T) {
	g := openGuard(t, sqlguard.Options{})
	for _, q := range []string{`SELECT :since`, `SELECT @x`, `SELECT $x`} {
		if _, err := g.Query(context.Background(), q, []any{"x"}, 0); !errors.Is(err, sqlguard.ErrSyntax) {
			t.Errorf("%s: err %v, want ErrSyntax", q, err)
		}
	}
}

// JSON has no infinity, so an infinite float (1e999, or a float overflow)
// must come back as a value the tool result can encode.
func TestQueryInfinity(t *testing.T) {
	g := openGuard(t, sqlguard.Options{})
	res, err := g.Query(context.Background(), `SELECT 1e999, -1e999, 1.5`, nil, 0)
	if err != nil {
		t.Fatal(err)
	}
	b, err := json.Marshal(res.Rows)
	if err != nil {
		t.Fatalf("rows do not encode: %v", err)
	}
	if string(b) != `[["Infinity","-Infinity",1.5]]` {
		t.Errorf("rows %s", b)
	}
}
