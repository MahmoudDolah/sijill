package store

import (
	"context"
	"database/sql"
	"embed"
	"errors"
	"fmt"
	"log/slog"
	"net/url"
	"path/filepath"
	"time"

	_ "modernc.org/sqlite" // registers the "sqlite" database/sql driver (ADR 0001)

	"github.com/MahmoudDolah/sijill/internal/scrub"
)

// Options configures Open. The zero value is usable.
type Options struct {
	// Now is the clock for ingested_at and event ids. Defaults to time.Now.
	Now func() time.Time
	// Scrubber is applied to content, payload and attrs before every write.
	// Defaults to scrub.New().
	Scrubber *scrub.Scrubber
	// Logger defaults to slog.Default().
	Logger *slog.Logger
	// MustExist makes Open fail instead of creating a missing database. Used
	// by `sijill doctor`, which should never create a store.
	MustExist bool
}

// Store is the SQLite event store. It is safe for concurrent use.
type Store struct {
	path      string
	writer    *sql.DB // one connection: SQLite has a single writer anyway, and this serializes seq assignment
	reader    *sql.DB // query_only connections for reads
	now       func() time.Time
	ids       *idSource
	scrubber  *scrub.Scrubber
	validator *validator
	log       *slog.Logger
}

// minSQLiteVersion is the oldest SQLite the reference DDL supports, in
// SQLite's X*1000000 + Y*1000 + Z form: 3.43 added FTS5's secure-delete
// option, which redaction relies on (SPEC §11.2).
const minSQLiteVersion = 3043000

// versionNumber turns "3.54.1" into 3054001.
func versionNumber(v string) (int, error) {
	var major, minor, patch int
	if _, err := fmt.Sscanf(v, "%d.%d.%d", &major, &minor, &patch); err != nil {
		return 0, fmt.Errorf("parse SQLite version %q: %w", v, err)
	}
	return major*1000000 + minor*1000 + patch, nil
}

// Open opens or creates the store at path, applies the connection pragmas
// (SPEC §4.1 S6), checks FTS5 and JSON support (S5) and runs pending
// migrations (S4).
func Open(ctx context.Context, path string, opts Options) (*Store, error) {
	if opts.Now == nil {
		opts.Now = time.Now
	}
	if opts.Scrubber == nil {
		opts.Scrubber = scrub.New()
	}
	if opts.Logger == nil {
		opts.Logger = slog.Default()
	}
	abs, err := filepath.Abs(path)
	if err != nil {
		return nil, fmt.Errorf("store path: %w", err)
	}
	v, err := newValidator()
	if err != nil {
		return nil, err
	}

	mode := "rwc"
	if opts.MustExist {
		mode = "rw"
	}
	writer, err := sql.Open("sqlite", dsn(abs, url.Values{
		"mode": {mode},
		// synchronous(NORMAL) is safe in WAL mode: a power cut may lose the last
		// commits but never corrupts the file, and each commit skips an fsync.
		"_pragma": {"busy_timeout(5000)", "journal_mode(WAL)", "synchronous(NORMAL)", "foreign_keys(1)", "secure_delete(1)"},
		"_txlock": {"immediate"}, // take the write lock at BEGIN, so concurrent writers wait instead of failing on upgrade
	}))
	if err != nil {
		return nil, err
	}
	writer.SetMaxOpenConns(1)

	s := &Store{
		path: abs, writer: writer, now: opts.Now, ids: newIDSource(opts.Now),
		scrubber: opts.Scrubber, validator: v, log: opts.Logger,
	}
	if err := s.init(ctx); err != nil {
		_ = writer.Close()
		return nil, err
	}

	s.reader, err = sql.Open("sqlite", dsn(abs, url.Values{
		"mode":        {"ro"},
		"_pragma":     {"busy_timeout(5000)"},
		"_query_only": {"true"},
	}))
	if err != nil {
		_ = writer.Close()
		return nil, err
	}
	return s, nil
}

// dsn builds a SQLite URI. EscapedPath keeps the slashes but escapes
// characters such as '?' and '#' that would otherwise end the path.
func dsn(abs string, q url.Values) string {
	return "file:" + (&url.URL{Path: abs}).EscapedPath() + "?" + q.Encode()
}

func (s *Store) init(ctx context.Context) error {
	if err := s.writer.PingContext(ctx); err != nil {
		return fmt.Errorf("open %s: %w", s.path, err)
	}
	if err := checkCapabilities(ctx, s.writer); err != nil {
		return err
	}
	return s.migrate(ctx)
}

// Close runs PRAGMA optimize, which gathers the statistics the query
// planner needs as the store grows (SQLite's advice for long-lived
// connections), and closes both connection pools.
func (s *Store) Close() error {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if _, err := s.writer.ExecContext(ctx, `PRAGMA analysis_limit = 400; PRAGMA optimize`); err != nil {
		s.log.Warn("PRAGMA optimize at close failed", "err", err)
	}
	return errors.Join(s.reader.Close(), s.writer.Close())
}

// Path returns the absolute path of the database file.
func (s *Store) Path() string { return s.path }

// checkCapabilities refuses to run without FTS5, the JSON functions and a
// recent enough SQLite (SPEC §4.1 S5).
func checkCapabilities(ctx context.Context, db *sql.DB) error {
	var version string
	var fts5 int
	if err := db.QueryRowContext(ctx,
		`SELECT sqlite_version(), sqlite_compileoption_used('ENABLE_FTS5')`).Scan(&version, &fts5); err != nil {
		return fmt.Errorf("capability check: %w", err)
	}
	if n, err := versionNumber(version); err != nil || n < minSQLiteVersion {
		return fmt.Errorf("SQLite %s is older than the required 3.43.0", version)
	}
	if fts5 != 1 {
		return errors.New("SQLite was built without FTS5")
	}
	var ok int
	if err := db.QueryRowContext(ctx, `SELECT json_valid('{"a":[1]}')`).Scan(&ok); err != nil {
		return fmt.Errorf("SQLite JSON functions unavailable: %w", err)
	}
	if ok != 1 {
		return errors.New("SQLite JSON functions returned a wrong result")
	}
	return nil
}

// migration is one forward-only schema step. The applied count is kept in
// PRAGMA user_version.
type migration struct {
	name  string
	apply func(ctx context.Context, tx *sql.Tx, s *Store) error
}

// migrationFiles holds the frozen migration scripts. 0001 is the reference
// schema as first released; spec/schemas/sqlite.sql moves on, and each later
// file upgrades a store to match it (SPEC §4.1 S4).
//
//go:embed migrations/*.sql
var migrationFiles embed.FS

// sqlStep runs one embedded migration file.
func sqlStep(file string) func(ctx context.Context, tx *sql.Tx, s *Store) error {
	return func(ctx context.Context, tx *sql.Tx, _ *Store) error {
		ddl, err := migrationFiles.ReadFile("migrations/" + file)
		if err != nil {
			return err
		}
		_, err = tx.ExecContext(ctx, string(ddl))
		return err
	}
}

func migrations() []migration {
	return []migration{
		{"0001 reference schema", func(ctx context.Context, tx *sql.Tx, s *Store) error {
			if err := sqlStep("0001_initial.sql")(ctx, tx, s); err != nil {
				return err
			}
			id, err := s.ids.next()
			if err != nil {
				return err
			}
			created, err := formatTS(s.now())
			if err != nil {
				return err
			}
			_, err = tx.ExecContext(ctx, `INSERT INTO meta (key, value) VALUES ('store_id', ?), ('created_at', ?)`, id, created)
			return err
		}},
		{"0002 session titles and read-time staleness", sqlStep("0002_titles_staleness.sql")},
		{"0003 FTS secure-delete and indexed v_tool_calls", sqlStep("0003_fts_secure_delete_tool_calls.sql")},
	}
}

func (s *Store) migrate(ctx context.Context) error {
	tx, err := s.writer.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }() // no-op after Commit

	var current int
	if err := tx.QueryRowContext(ctx, `PRAGMA user_version`).Scan(&current); err != nil {
		return err
	}
	all := migrations()
	if current > len(all) {
		return fmt.Errorf("database schema %d is newer than this binary supports (%d)", current, len(all))
	}
	for i := current; i < len(all); i++ {
		if err := all[i].apply(ctx, tx, s); err != nil {
			return fmt.Errorf("migration %s: %w", all[i].name, err)
		}
		s.log.InfoContext(ctx, "applied migration", "migration", all[i].name, "path", s.path)
	}
	// PRAGMA does not take bound parameters; the value is an int we control.
	if _, err := tx.ExecContext(ctx, fmt.Sprintf("PRAGMA user_version = %d", len(all))); err != nil {
		return err
	}
	return tx.Commit()
}
