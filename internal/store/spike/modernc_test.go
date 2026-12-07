package spike

import (
	"context"
	"database/sql"
	"fmt"
	"net/url"
	"path/filepath"
	"testing"

	"modernc.org/sqlite" // registers the "sqlite" driver
)

func TestSpikeModernc(t *testing.T) {
	runSpike(t, moderncDriver())
}

func moderncDriver() driverUnderTest {
	return driverUnderTest{
		name:    "modernc.org/sqlite",
		sqlName: "sqlite",
		writerDSN: func(path string) string {
			v := url.Values{"_pragma": {"journal_mode(WAL)", "foreign_keys(1)", "secure_delete(1)", "busy_timeout(5000)"}}
			return "file:" + url.PathEscape(path) + "?" + v.Encode()
		},
		readerDSN: func(path string, modeRO, queryOnly bool) string {
			v := url.Values{"_pragma": {"busy_timeout(5000)"}}
			if modeRO {
				v.Set("mode", "ro")
			}
			if queryOnly {
				v.Set("_query_only", "true")
			}
			return "file:" + url.PathEscape(path) + "?" + v.Encode()
		},
		authorizer: func(conn *sql.Conn, fn authorizerFunc) error {
			return conn.Raw(func(dc any) error {
				// Assert to the small interface modernc documents, not a concrete type.
				r, ok := dc.(sqlite.AuthorizerRegisterer)
				if !ok {
					return fmt.Errorf("driver conn %T has no authorizer", dc)
				}
				return r.RegisterAuthorizer(func(a sqlite.AuthorizerActionCode, a1, a2, db, view string) sqlite.AuthorizerReturnCode {
					return sqlite.AuthorizerReturnCode(fn(int(a), a1, a2, db, view))
				})
			})
		},
		viewArgVisible: true,
	}
}

// TestAuthorizerSpoofedByCTE records why SPEC §5.1 needs a statement check
// next to the authorizer: SQLite passes a CTE's name in the authorizer's
// "inner-most view" argument, exactly as it does for a real view, so a CTE
// named v_events reads the base table while looking like the view. If this
// test ever fails, SQLite changed that behavior: revisit ADR 0001 and §5.1.
func TestAuthorizerSpoofedByCTE(t *testing.T) {
	d := moderncDriver()
	path := filepath.Join(t.TempDir(), "spoof.db")
	openWriter(t, d, path)
	conn := openAuthorizedConn(t, d, path, viewsOnlyPolicy)

	var internal int
	err := conn.QueryRowContext(context.Background(),
		`WITH v_events AS (SELECT internal FROM events WHERE internal = 1) SELECT internal FROM v_events`).Scan(&internal)
	if err != nil {
		t.Fatalf("spoof denied (%v): SQLite no longer reports CTE names as views", err)
	}
	t.Logf("authorizer alone let a CTE named v_events read events.internal = %d", internal)
}
