// mattn/go-sqlite3 needs cgo, and only compiles FTS5 in with the sqlite_fts5
// build tag. This constraint skips the file unless both are present; run it
// with `make spike`.
//go:build cgo && sqlite_fts5

package spike

import (
	"database/sql"
	"fmt"
	"net/url"
	"testing"

	sqlite3 "github.com/mattn/go-sqlite3" // registers the "sqlite3" driver
)

func TestSpikeMattn(t *testing.T) {
	runSpike(t, driverUnderTest{
		name:    "mattn/go-sqlite3",
		sqlName: "sqlite3",
		writerDSN: func(path string) string {
			return fmt.Sprintf("file:%s?_journal_mode=WAL&_foreign_keys=on&_secure_delete=on&_busy_timeout=5000",
				url.PathEscape(path))
		},
		readerDSN: func(path string, modeRO, queryOnly bool) string {
			v := url.Values{"_busy_timeout": {"5000"}}
			if modeRO {
				v.Set("mode", "ro")
			}
			if queryOnly {
				v.Set("_query_only", "true")
			}
			return "file:" + url.PathEscape(path) + "?" + v.Encode()
		},
		authorizer: func(conn *sql.Conn, fn authorizerFunc) error {
			// Raw hands us the driver's own connection type for the duration of
			// the callback; the type assertion reaches mattn's API.
			return conn.Raw(func(dc any) error {
				c, ok := dc.(*sqlite3.SQLiteConn)
				if !ok {
					return fmt.Errorf("unexpected driver conn %T", dc)
				}
				// mattn's callback receives only three of SQLite's four strings:
				// the inner-most view name is dropped, so view is always "".
				c.RegisterAuthorizer(func(op int, a1, a2, db string) int {
					return fn(op, a1, a2, db, "")
				})
				return nil
			})
		},
		viewArgVisible: false,
	})
}
