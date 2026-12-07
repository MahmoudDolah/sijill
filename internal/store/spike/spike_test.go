package spike

import (
	"context"
	"database/sql"
	"errors"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/MahmoudDolah/sijill"
)

// SQLite authorizer action and return codes, from sqlite3.h. They are part of
// SQLite's stable C ABI, so defining them here keeps the shared policy free of
// driver-specific types.
const (
	sqliteOK   = 0
	sqliteDeny = 1

	actionRead      = 20
	actionSelect    = 21
	actionFunction  = 31
	actionRecursive = 33
)

// authorizerFunc is the driver-neutral shape of SQLite's authorizer callback:
// the action code and its four string arguments. view is the inner-most
// trigger or view responsible for the access, or "" when there is none.
type authorizerFunc func(action int, arg1, arg2, dbName, view string) int

// driverUnderTest adapts one candidate driver to the shared checks.
type driverUnderTest struct {
	name       string // for logs
	sqlName    string // name registered with database/sql
	writerDSN  func(path string) string
	readerDSN  func(path string, modeRO, queryOnly bool) string
	authorizer func(conn *sql.Conn, fn authorizerFunc) error
	// viewArgVisible says whether the driver passes SQLite's fourth string
	// argument (the inner-most view) to the Go callback. The §5.1 rule needs it.
	viewArgVisible bool
}

// allowedFunctions is the SQLITE_FUNCTION allowlist for the spike: the
// functions the views use plus a few a model would plausibly call.
var allowedFunctions = map[string]bool{
	"json_extract": true, "substr": true, "count": true, "max": true, "min": true,
	"coalesce": true, "lower": true, "upper": true, "length": true,
}

// documentedViews are the SPEC §5 views, matched exactly. A v_ prefix test is
// not enough: SQLite reports a CTE's name in the same "view" argument, so
// "WITH v_x AS (SELECT * FROM events)" would pass a prefix check.
var documentedViews = map[string]bool{
	"v_events": true, "v_sessions": true, "v_tool_calls": true,
	"v_feedback": true, "v_facts": true, "v_entities": true,
}

// viewsOnlyPolicy is the SPEC §5.1 authorizer rule as amended in M0: allow
// SELECT, RECURSIVE and allowlisted functions; allow READ when the table or
// the reporting view is a documented view (exact name), or when the read has
// no schema (a recursive CTE's self-reference); deny everything else.
//
// It is still not sufficient on its own: a CTE named exactly like a view
// spoofs the view argument (see TestAuthorizerSpoofedByCTE). sqlguard (M2)
// must also reject statements that define such a CTE.
func viewsOnlyPolicy(action int, arg1, arg2, dbName, view string) int {
	switch action {
	case actionSelect, actionRecursive: // WITH RECURSIVE is a SELECT (Q2); the timeout bounds it (Q4)
		return sqliteOK
	case actionFunction:
		if allowedFunctions[strings.ToLower(arg2)] {
			return sqliteOK
		}
	case actionRead:
		if documentedViews[arg1] || documentedViews[view] {
			return sqliteOK
		}
		// A recursive CTE's reference to itself arrives as a READ of the CTE
		// name with no schema. Stored tables always report one ("main").
		if dbName == "" {
			return sqliteOK
		}
	}
	return sqliteDeny
}

// runSpike runs every check against one driver.
func runSpike(t *testing.T, d driverUnderTest) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "spike.db") // temp file, not :memory:, so WAL behaves as in production
	w := openWriter(t, d, path)

	var version string
	if err := w.QueryRow(`SELECT sqlite_version()`).Scan(&version); err != nil {
		t.Fatal(err)
	}
	t.Logf("%s: SQLite %s", d.name, version)

	t.Run("pragmas", func(t *testing.T) { checkPragmas(t, w) })
	t.Run("fts5_and_json", func(t *testing.T) { checkFTSAndJSON(t, w) })
	t.Run("immutability", func(t *testing.T) { checkImmutability(t, w) })
	t.Run("authorizer", func(t *testing.T) { checkAuthorizer(t, d, path) })
	t.Run("interrupt", func(t *testing.T) { checkInterrupt(t, w) })
	t.Run("wal_readonly", func(t *testing.T) { checkWALReadOnly(t, d, w, path) })
}

func openWriter(t *testing.T, d driverUnderTest, path string) *sql.DB {
	t.Helper()
	db, err := sql.Open(d.sqlName, d.writerDSN(path))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	ddl, err := sijill.Schemas.ReadFile(sijill.SQLiteDDLPath)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(string(ddl)); err != nil {
		t.Fatalf("load sqlite.sql: %v", err)
	}
	seed(t, db)
	return db
}

// seed inserts the same fixture events as spec/checks/test_ddl.py.
func seed(t *testing.T, db *sql.DB) {
	t.Helper()
	type ev struct {
		id, sid       string
		seq           int
		ts, actor     string
		kind          string
		name, content any // nil means SQL NULL
		payload       any
		internal      int
		ref, parent   any
	}
	evs := []ev{
		{"01A", "s1", 1, "2026-12-01T10:00:00.000000Z", "harness", "session_start", nil, nil, `{"project":"sijill"}`, 0, nil, nil},
		{"01B", "s1", 2, "2026-12-01T10:00:01.000000Z", "user", "message", nil, "after the migration which price column is right: prc_usd or prc_v2?", `{"role":"user"}`, 0, nil, nil},
		{"01C", "s1", 3, "2026-12-01T10:00:02.000000Z", "assistant", "tool_call", "bash", nil, `{"tool_call_id":"t1","arguments":{"cmd":"psql -c '\\d items'"}}`, 0, nil, nil},
		{"01D", "s1", 4, "2026-12-01T10:00:03.000000Z", "tool", "tool_result", "bash", "column prc_v2 numeric added by migration 0042", `{"tool_call_id":"t1","is_error":false}`, 0, nil, "01C"},
		{"01E", "s1", 5, "2026-12-01T10:00:04.000000Z", "assistant", "tool_call", "memory_search", nil, `{"tool_call_id":"t2","arguments":{"query":"x"}}`, 1, nil, nil},
		{"01F", "s2", 1, "2026-12-02T09:00:00.000000Z", "user", "note", nil, "I prefer tabs over spaces", nil, 0, "r1", nil},
	}
	for _, e := range evs {
		_, err := db.Exec(`INSERT INTO events (event_id, session_id, seq, ts, ingested_at, actor, kind, name, content,
		                   payload, source_adapter, source_model, source_ref, internal, parent_id)
		                   VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, 'proxy', 'm1', ?, ?, ?)`,
			e.id, e.sid, e.seq, e.ts, e.ts, e.actor, e.kind, e.name, e.content, e.payload, e.ref, e.internal, e.parent)
		if err != nil {
			t.Fatalf("seed %s: %v", e.id, err)
		}
	}
}

func checkPragmas(t *testing.T, w *sql.DB) {
	tests := []struct{ pragma, want string }{
		{"journal_mode", "wal"},
		{"foreign_keys", "1"},
		{"secure_delete", "1"},
		{"busy_timeout", "5000"},
	}
	for _, tt := range tests {
		var got string
		if err := w.QueryRow("PRAGMA " + tt.pragma).Scan(&got); err != nil {
			t.Fatalf("PRAGMA %s: %v", tt.pragma, err)
		}
		if got != tt.want {
			t.Errorf("PRAGMA %s = %q, want %q", tt.pragma, got, tt.want)
		}
	}
}

func checkFTSAndJSON(t *testing.T, w *sql.DB) {
	var fts5 int
	if err := w.QueryRow(`SELECT sqlite_compileoption_used('ENABLE_FTS5')`).Scan(&fts5); err != nil {
		t.Fatal(err)
	}
	if fts5 != 1 {
		t.Errorf("ENABLE_FTS5 not compiled in")
	}

	var v string
	var valid int
	if err := w.QueryRow(`SELECT json_extract('{"a":{"b":"x"}}', '$.a.b'), json_valid('{"a":1}')`).Scan(&v, &valid); err != nil {
		t.Fatalf("JSON functions: %v", err)
	}
	if v != "x" || valid != 1 {
		t.Errorf("json_extract/json_valid = %q/%d, want x/1", v, valid)
	}

	tests := []struct {
		query string
		want  []string
	}{
		{"migration", []string{"01B", "01D"}}, // order not checked, only the set
		{`"prc_v2"`, []string{"01B", "01D"}},
		{"migrat*", []string{"01B", "01D"}},
		{"tabs NOT spaces", nil},
		{"bash", []string{"01C", "01D"}}, // matches the name column
	}
	for _, tt := range tests {
		got := search(t, w, tt.query)
		if !sameSet(got, tt.want) {
			t.Errorf("MATCH %q = %v, want %v", tt.query, got, tt.want)
		}
	}

	var snip string
	err := w.QueryRow(`SELECT snippet(events_fts, 0, '«', '»', '…', 8)
	                   FROM events_fts WHERE events_fts MATCH 'prefer'`).Scan(&snip)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(snip, "«prefer»") {
		t.Errorf("snippet = %q, want «prefer»", snip)
	}
}

func search(t *testing.T, db *sql.DB, q string) []string {
	t.Helper()
	rows, err := db.Query(`SELECT e.event_id FROM events_fts JOIN events e ON e.id = events_fts.rowid
	                       WHERE events_fts MATCH ? AND e.internal = 0
	                       ORDER BY bm25(events_fts, 1.0, 2.0), e.ts DESC`, q)
	if err != nil {
		t.Fatalf("search %q: %v", q, err)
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

func sameSet(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	m := make(map[string]int, len(a))
	for _, s := range a {
		m[s]++
	}
	for _, s := range b {
		m[s]--
	}
	for _, n := range m {
		if n != 0 {
			return false
		}
	}
	return true
}

func checkImmutability(t *testing.T, w *sql.DB) {
	rejected := []struct{ why, sql string }{
		{"content edit", `UPDATE events SET content = 'x' WHERE event_id = '01B'`},
		{"redaction that also changes ts", `UPDATE events SET redacted = 1, content = NULL, payload = NULL, attrs = NULL, ts = '2020' WHERE event_id = '01B'`},
		{"redaction that keeps content", `UPDATE events SET redacted = 1 WHERE event_id = '01B'`},
		{"delete", `DELETE FROM events WHERE event_id = '01B'`},
	}
	for _, tt := range rejected {
		if _, err := w.Exec(tt.sql); err == nil {
			t.Errorf("%s: accepted, want rejection", tt.why)
		} else if !strings.Contains(err.Error(), "sijill: events are") {
			t.Errorf("%s: rejected by something other than the trigger: %v", tt.why, err)
		}
	}

	// The one allowed UPDATE: the redaction transition (SPEC §11.2).
	res, err := w.Exec(`UPDATE events SET redacted = 1, content = NULL, payload = NULL, attrs = NULL, blob_sha256 = NULL
	                    WHERE event_id = '01D'`)
	if err != nil {
		t.Fatalf("redaction UPDATE rejected: %v", err)
	}
	if n, _ := res.RowsAffected(); n != 1 {
		t.Fatalf("redaction affected %d rows, want 1", n)
	}
	if got := search(t, w, "migration"); !sameSet(got, []string{"01B"}) {
		t.Errorf("after redaction, MATCH migration = %v, want [01B]", got)
	}
	if _, err := w.Exec(`INSERT INTO events_fts (events_fts) VALUES ('integrity-check')`); err != nil {
		t.Errorf("FTS integrity-check after redaction: %v", err)
	}
	if _, err := w.Exec(`UPDATE events SET redacted = 1, content = NULL, payload = NULL, attrs = NULL WHERE event_id = '01D'`); err == nil {
		t.Errorf("re-redaction accepted, want rejection")
	}
}

// openAuthorizedConn opens a read-only connection with fn installed.
func openAuthorizedConn(t *testing.T, d driverUnderTest, path string, fn authorizerFunc) *sql.Conn {
	t.Helper()
	ctx := context.Background()
	db, err := sql.Open(d.sqlName, d.readerDSN(path, true, true))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	// The authorizer is per physical connection; sql.Conn pins one from the pool.
	conn, err := db.Conn(ctx)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	if err := d.authorizer(conn, fn); err != nil {
		t.Fatalf("install authorizer: %v", err)
	}
	return conn
}

func checkAuthorizer(t *testing.T, d driverUnderTest, path string) {
	ctx := context.Background()
	conn := openAuthorizedConn(t, d, path, viewsOnlyPolicy)

	viewQueries := []string{
		`SELECT count(*) FROM v_events`,
		`SELECT count(*) FROM v_sessions`, // the view has a subquery on projection_state
		`SELECT count(*) FROM v_tool_calls`,
		`WITH x AS (SELECT * FROM v_events) SELECT count(*) FROM x`,
		`WITH RECURSIVE n(i) AS (SELECT 1 UNION ALL SELECT i + 1 FROM n WHERE i < 3) SELECT count(*) FROM n, v_sessions`,
	}
	for _, q := range viewQueries {
		var n int
		err := conn.QueryRowContext(ctx, q).Scan(&n)
		switch {
		case d.viewArgVisible && err != nil:
			t.Errorf("%s: %v, want allowed", q, err)
		case !d.viewArgVisible && err == nil:
			t.Errorf("%s: allowed, but this driver was expected to hide the view argument; re-check ADR 0001", q)
		case !d.viewArgVisible:
			t.Logf("%s: denied as expected (no view argument): %v", q, err)
		}
	}

	denied := []string{
		`SELECT * FROM events`,
		`SELECT * FROM meta`,
		`WITH v_x AS (SELECT * FROM events) SELECT * FROM v_x`, // passes a v_ prefix rule; denied by exact names
		`SELECT * FROM v_events WHERE event_id IN (SELECT event_id FROM events)`,
		`SELECT load_extension('x')`,
		`PRAGMA table_info(events)`,
		`ATTACH 'x.db' AS x`,
	}
	for _, q := range denied {
		err := queryErr(ctx, conn, q)
		if err == nil {
			t.Errorf("%s: allowed, want denied", q)
			continue
		}
		if !strings.Contains(err.Error(), "not authorized") && !strings.Contains(err.Error(), "prohibited") {
			t.Errorf("%s: denied with unexpected error: %v", q, err)
		}
	}
}

// queryErr runs q and returns its error, closing any rows it produced.
func queryErr(ctx context.Context, conn *sql.Conn, q string) error {
	rows, err := conn.QueryContext(ctx, q)
	if err != nil {
		return err
	}
	defer rows.Close()
	return rows.Err()
}

func checkInterrupt(t *testing.T, w *sql.DB) {
	// A recursive CTE that would run for hours if not interrupted.
	const q = `WITH RECURSIVE c(x) AS (SELECT 1 UNION ALL SELECT x + 1 FROM c WHERE x < 1000000000000)
	           SELECT count(*) FROM c`
	ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
	defer cancel()

	start := time.Now()
	var n int64
	err := w.QueryRowContext(ctx, q).Scan(&n)
	elapsed := time.Since(start)
	if err == nil {
		t.Fatalf("query finished (%d), want interrupted", n)
	}
	if elapsed > 2*time.Second {
		t.Errorf("interrupt took %v, want well under 2s", elapsed)
	}
	t.Logf("interrupted after %v: %v (errors.Is DeadlineExceeded: %v)", elapsed.Round(time.Millisecond), err,
		errors.Is(err, context.DeadlineExceeded))

	// The pool must still be usable after an interrupted statement.
	if err := w.QueryRow(`SELECT count(*) FROM events`).Scan(&n); err != nil {
		t.Errorf("connection unusable after interrupt: %v", err)
	}
}

func checkWALReadOnly(t *testing.T, d driverUnderTest, w *sql.DB, path string) {
	ctx := context.Background()
	readers := []struct {
		name              string
		modeRO, queryOnly bool
	}{
		{"mode=ro+query_only", true, true},
		{"query_only alone", false, true}, // proves PRAGMA query_only blocks writes by itself
	}
	for _, rd := range readers {
		t.Run(rd.name, func(t *testing.T) {
			r, err := sql.Open(d.sqlName, d.readerDSN(path, rd.modeRO, rd.queryOnly))
			if err != nil {
				t.Fatal(err)
			}
			defer r.Close()

			var qo int
			if err := r.QueryRow(`PRAGMA query_only`).Scan(&qo); err != nil || qo != 1 {
				t.Fatalf("PRAGMA query_only = %d, %v; want 1", qo, err)
			}
			if _, err := r.Exec(`INSERT INTO meta (key, value) VALUES ('x-' || random(), 'y')`); err == nil {
				t.Errorf("write on read-only connection accepted")
			} else {
				t.Logf("write rejected: %v", err)
			}

			// Open a read transaction, then commit a write on the writer. WAL lets
			// both proceed, and the reader keeps its snapshot until it ends.
			tx, err := r.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
			if err != nil {
				t.Fatal(err)
			}
			before := countSessions(t, tx)
			if _, err := w.Exec(`INSERT INTO events (event_id, session_id, seq, ts, ingested_at, actor, kind, source_adapter)
			                     VALUES (?, ?, 1, '2026-12-03T00:00:00.000000Z', '2026-12-03T00:00:00.000000Z', 'user', 'message', 'proxy')`,
				"W-"+rd.name, "s-"+strings.ReplaceAll(rd.name, " ", "_")); err != nil {
				t.Fatalf("writer blocked while reader open: %v", err)
			}
			if got := countSessions(t, tx); got != before {
				t.Errorf("reader saw %d sessions mid-transaction, want snapshot %d", got, before)
			}
			if err := tx.Rollback(); err != nil {
				t.Fatal(err)
			}
			var after int
			if err := r.QueryRow(`SELECT count(*) FROM sessions`).Scan(&after); err != nil {
				t.Fatal(err)
			}
			if after != before+1 {
				t.Errorf("after reader tx: %d sessions, want %d", after, before+1)
			}
		})
	}
}

func countSessions(t *testing.T, tx *sql.Tx) int {
	t.Helper()
	var n int
	if err := tx.QueryRow(`SELECT count(*) FROM sessions`).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}
