package store

import (
	"context"
	"fmt"
	"log/slog"
	"path/filepath"
	"strings"
	"testing"
)

func openTemp(t *testing.T, opts Options) (*Store, string) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "sijill.db")
	if opts.Logger == nil {
		opts.Logger = slog.New(slog.DiscardHandler)
	}
	s, err := Open(context.Background(), path, opts)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close() })
	return s, path
}

func TestOpenAppliesPragmasAndMigrations(t *testing.T) {
	ctx := context.Background()
	s, path := openTemp(t, Options{})

	for pragma, want := range map[string]string{
		"journal_mode": "wal", "synchronous": "1", "foreign_keys": "1", "secure_delete": "1", "busy_timeout": "5000", "user_version": fmt.Sprint(len(migrations())),
	} {
		var got string
		if err := s.writer.QueryRowContext(ctx, "PRAGMA "+pragma).Scan(&got); err != nil {
			t.Fatal(err)
		}
		if got != want {
			t.Errorf("PRAGMA %s = %s, want %s", pragma, got, want)
		}
	}
	var storeID string
	if err := s.reader.QueryRowContext(ctx, `SELECT value FROM meta WHERE key = 'store_id'`).Scan(&storeID); err != nil {
		t.Fatal(err)
	}

	// Reopening runs no migration again and keeps the store id.
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	s2, err := Open(ctx, path, Options{MustExist: true})
	if err != nil {
		t.Fatalf("reopen: %v", err)
	}
	defer s2.Close()
	var again string
	if err := s2.reader.QueryRowContext(ctx, `SELECT value FROM meta WHERE key = 'store_id'`).Scan(&again); err != nil || again != storeID {
		t.Errorf("store_id after reopen = %q, %v; want %q", again, err, storeID)
	}
}

func TestOpenMustExist(t *testing.T) {
	_, err := Open(context.Background(), filepath.Join(t.TempDir(), "missing.db"), Options{MustExist: true})
	if err == nil {
		t.Fatal("Open created a missing database with MustExist")
	}
}

func TestOpenRefusesNewerSchema(t *testing.T) {
	ctx := context.Background()
	s, path := openTemp(t, Options{})
	if _, err := s.writer.ExecContext(ctx, `PRAGMA user_version = 99`); err != nil {
		t.Fatal(err)
	}
	_ = s.Close()
	_, err := Open(ctx, path, Options{})
	if err == nil || !strings.Contains(err.Error(), "newer") {
		t.Fatalf("Open = %v, want a 'newer schema' error", err)
	}
}

func TestReaderIsReadOnly(t *testing.T) {
	s, _ := openTemp(t, Options{})
	_, err := s.reader.ExecContext(context.Background(), `INSERT INTO meta (key, value) VALUES ('x', 'y')`)
	if err == nil {
		t.Fatal("reader accepted a write")
	}
}

func TestCheckHealthy(t *testing.T) {
	s, _ := openTemp(t, Options{})
	r, err := s.Check(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if !r.Healthy() {
		t.Fatalf("fresh store unhealthy: %v", r.Problems)
	}
	if len(r.Projections) != 4 || r.SchemaVersion != SchemaVersion || r.StoreID == "" {
		t.Errorf("report = %+v", r)
	}
}

func TestVersionNumber(t *testing.T) {
	for in, want := range map[string]int{"3.54.1": 3054001, "3.35.0": 3035000, "3.9.10": 3009010} {
		if got, err := versionNumber(in); err != nil || got != want {
			t.Errorf("versionNumber(%q) = %d, %v; want %d", in, got, err, want)
		}
	}
	if _, err := versionNumber("banana"); err == nil {
		t.Error("versionNumber accepted garbage")
	}
}
