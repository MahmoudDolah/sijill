package store

import (
	"context"
	"fmt"
	"strings"
)

// Report is the result of Check, printed by `sijill doctor` (SPEC §8.3).
type Report struct {
	Path            string             `json:"path"`
	SQLiteVersion   string             `json:"sqlite_version"`
	FTS5            bool               `json:"fts5"`
	JSON            bool               `json:"json"`
	SchemaVersion   string             `json:"schema_version"`
	Migration       int                `json:"migration"`
	KnownMigrations int                `json:"known_migrations"`
	StoreID         string             `json:"store_id"`
	Events          int64              `json:"events"`
	Sessions        int64              `json:"sessions"`
	Integrity       string             `json:"integrity"`
	FTSIntegrity    string             `json:"fts_integrity"`
	Projections     []ProjectionStatus `json:"projections"`
	Problems        []string           `json:"problems"`
}

// ProjectionStatus is one row of projection_state. Lag is the number of log
// positions the projection has not processed yet.
type ProjectionStatus struct {
	Name       string `json:"name"`
	Version    string `json:"version"`
	Status     string `json:"status"`
	Generation int64  `json:"generation"`
	Watermark  int64  `json:"watermark"`
	Lag        int64  `json:"lag"`
}

// Healthy reports whether Check found no problems.
func (r Report) Healthy() bool { return len(r.Problems) == 0 }

// Check inspects the store: capabilities, schema version, migrations,
// SQLite and FTS integrity, and projection status. Problems are collected in
// the report rather than returned as an error; the error is only for failing
// to run the checks at all.
func (s *Store) Check(ctx context.Context) (Report, error) {
	r := Report{Path: s.path, KnownMigrations: len(migrations()), Problems: []string{}}
	problem := func(format string, args ...any) { r.Problems = append(r.Problems, fmt.Sprintf(format, args...)) }

	db := s.writer // the FTS integrity-check is phrased as an INSERT, so it needs the writable connection
	var fts5, js int
	if err := db.QueryRowContext(ctx, `SELECT sqlite_version(), sqlite_compileoption_used('ENABLE_FTS5'), json_valid('{}')`).
		Scan(&r.SQLiteVersion, &fts5, &js); err != nil {
		return r, fmt.Errorf("doctor: %w", err)
	}
	r.FTS5, r.JSON = fts5 == 1, js == 1
	if !r.FTS5 {
		problem("FTS5 is not available")
	}
	if !r.JSON {
		problem("JSON functions are not available")
	}

	if err := db.QueryRowContext(ctx, `PRAGMA user_version`).Scan(&r.Migration); err != nil {
		return r, fmt.Errorf("doctor: %w", err)
	}
	if r.Migration != r.KnownMigrations {
		problem("schema is at migration %d, this binary expects %d", r.Migration, r.KnownMigrations)
	}
	if err := db.QueryRowContext(ctx,
		`SELECT coalesce((SELECT value FROM meta WHERE key = 'schema_version'), ''),
		        coalesce((SELECT value FROM meta WHERE key = 'store_id'), '')`).Scan(&r.SchemaVersion, &r.StoreID); err != nil {
		return r, fmt.Errorf("doctor: %w", err)
	}
	if r.SchemaVersion != SchemaVersion {
		problem("schema_version is %q, want %q", r.SchemaVersion, SchemaVersion)
	}

	if err := db.QueryRowContext(ctx, `SELECT (SELECT count(*) FROM events), (SELECT count(*) FROM sessions)`).
		Scan(&r.Events, &r.Sessions); err != nil {
		return r, fmt.Errorf("doctor: %w", err)
	}

	integrity, err := integrityCheck(ctx, s)
	if err != nil {
		return r, err
	}
	r.Integrity = integrity
	if integrity != "ok" {
		problem("integrity_check: %s", integrity)
	}
	r.FTSIntegrity = "ok"
	if _, err := db.ExecContext(ctx, `INSERT INTO events_fts (events_fts) VALUES ('integrity-check')`); err != nil {
		r.FTSIntegrity = err.Error()
		problem("FTS integrity-check: %v", err)
	}

	if err := s.projections(ctx, &r); err != nil {
		return r, err
	}
	for _, p := range r.Projections {
		if p.Status == "failed" {
			problem("projection %s failed", p.Name)
		}
	}
	return r, nil
}

func integrityCheck(ctx context.Context, s *Store) (string, error) {
	rows, err := s.writer.QueryContext(ctx, `PRAGMA integrity_check`)
	if err != nil {
		return "", fmt.Errorf("doctor: integrity_check: %w", err)
	}
	defer rows.Close()
	var msgs []string
	for rows.Next() {
		var m string
		if err := rows.Scan(&m); err != nil {
			return "", err
		}
		msgs = append(msgs, m)
	}
	return strings.Join(msgs, "; "), rows.Err()
}

func (s *Store) projections(ctx context.Context, r *Report) error {
	ps, err := s.Projections(ctx)
	if err != nil {
		return fmt.Errorf("doctor: %w", err)
	}
	r.Projections = ps
	return nil
}

// Projections returns every projection's state and lag (SPEC §8.1.8 health).
func (s *Store) Projections(ctx context.Context) ([]ProjectionStatus, error) {
	rows, err := s.writer.QueryContext(ctx, `SELECT projection, version, status, active_generation, watermark,
		(SELECT coalesce(max(id), 0) FROM events) - watermark
		FROM projection_state ORDER BY projection`)
	if err != nil {
		return nil, fmt.Errorf("projections: %w", err)
	}
	defer rows.Close()
	var out []ProjectionStatus
	for rows.Next() {
		var p ProjectionStatus
		if err := rows.Scan(&p.Name, &p.Version, &p.Status, &p.Generation, &p.Watermark, &p.Lag); err != nil {
			return nil, err
		}
		out = append(out, p)
	}
	return out, rows.Err()
}
