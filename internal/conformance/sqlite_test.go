package conformance

import (
	"context"
	"database/sql"
	"errors"
	"log/slog"
	"path/filepath"
	"testing"

	_ "modernc.org/sqlite"

	"github.com/MahmoudDolah/sijill/internal/projector"
	"github.com/MahmoudDolah/sijill/internal/sqlguard"
	"github.com/MahmoudDolah/sijill/internal/store"
	"github.com/MahmoudDolah/sijill/internal/tools"
)

// TestReferenceStore runs the suite against the SQLite reference store.
func TestReferenceStore(t *testing.T) {
	Run(t, func(t *testing.T) Backend {
		ctx := context.Background()
		log := slog.New(slog.DiscardHandler)
		path := filepath.Join(t.TempDir(), "sijill.db") // a temp file, not :memory:, so WAL behaves as in production
		s, err := store.Open(ctx, path, store.Options{Logger: log})
		if err != nil {
			t.Fatal(err)
		}
		g, err := sqlguard.Open(ctx, path, sqlguard.Options{})
		if err != nil {
			t.Fatal(err)
		}
		tl, err := tools.New(s, g, tools.Options{Logger: log})
		if err != nil {
			t.Fatal(err)
		}
		raw, err := sql.Open("sqlite", "file:"+path+"?_pragma=foreign_keys(1)&_pragma=busy_timeout(5000)")
		if err != nil {
			t.Fatal(err)
		}
		closeAll := func() error { return errors.Join(g.Close(), s.Close()) }
		t.Cleanup(func() { _ = raw.Close(); _ = closeAll() })
		p := projector.New(s, projector.Options{Logger: log})
		project := func(ctx context.Context) error { _, err := p.Run(ctx); return err }
		return Backend{Store: s, DB: raw, Tools: tl, Close: closeAll, Project: project}
	})
}
