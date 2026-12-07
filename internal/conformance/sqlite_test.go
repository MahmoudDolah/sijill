package conformance

import (
	"context"
	"database/sql"
	"log/slog"
	"path/filepath"
	"testing"

	_ "modernc.org/sqlite"

	"github.com/MahmoudDolah/sijill/internal/store"
)

// TestReferenceStore runs the suite against the SQLite reference store.
func TestReferenceStore(t *testing.T) {
	Run(t, func(t *testing.T) Backend {
		path := filepath.Join(t.TempDir(), "sijill.db") // a temp file, not :memory:, so WAL behaves as in production
		s, err := store.Open(context.Background(), path, store.Options{Logger: slog.New(slog.DiscardHandler)})
		if err != nil {
			t.Fatal(err)
		}
		raw, err := sql.Open("sqlite", "file:"+path+"?_pragma=foreign_keys(1)&_pragma=busy_timeout(5000)")
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = raw.Close(); _ = s.Close() })
		return Backend{Store: s, DB: raw}
	})
}
