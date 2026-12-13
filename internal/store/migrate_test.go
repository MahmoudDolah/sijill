package store

import (
	"context"
	"database/sql"
	"fmt"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/MahmoudDolah/sijill"
)

// schemaOf lists a database's schema objects and the seeded rows the
// schema owns, with whitespace normalized, so two databases built different
// ways can be compared.
func schemaOf(t *testing.T, db *sql.DB) map[string]string {
	t.Helper()
	space := regexp.MustCompile(`\s+`)
	out := map[string]string{}
	rows, err := db.Query(`SELECT type, name, coalesce(sql, '') FROM sqlite_master WHERE name NOT LIKE 'sqlite_%'`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	for rows.Next() {
		var typ, name, ddl string
		if err := rows.Scan(&typ, &name, &ddl); err != nil {
			t.Fatal(err)
		}
		out[typ+" "+name] = space.ReplaceAllString(strings.TrimSpace(ddl), " ")
	}
	seeds := map[string]string{
		"projection_state":  `SELECT projection, version, active_generation, watermark, status FROM projection_state ORDER BY projection`,
		"meta":              `SELECT key, value FROM meta WHERE key = 'schema_version'`,
		"events_fts_config": `SELECT k, v FROM events_fts_config ORDER BY k`, // FTS5 options, such as secure-delete
	}
	for name, q := range seeds {
		out["rows "+name] = rowsOf(t, db, q)
	}
	return out
}

// rowsOf prints a query's rows, one per line.
func rowsOf(t *testing.T, db *sql.DB, q string) string {
	t.Helper()
	r, err := db.Query(q)
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	cols, _ := r.Columns()
	var lines []string
	for r.Next() {
		vals := make([]any, len(cols))
		ptrs := make([]any, len(cols))
		for i := range vals {
			ptrs[i] = &vals[i]
		}
		if err := r.Scan(ptrs...); err != nil {
			t.Fatal(err)
		}
		lines = append(lines, fmt.Sprint(vals...))
	}
	return strings.Join(lines, "\n")
}

// TestMigrationsMatchReferenceSchema checks that a store built by the
// migrations has exactly the schema of spec/schemas/sqlite.sql (S4).
func TestMigrationsMatchReferenceSchema(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	st, err := Open(ctx, filepath.Join(dir, "migrated.db"), Options{})
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	ref, err := sql.Open("sqlite", filepath.Join(dir, "reference.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer ref.Close()
	ddl, err := sijill.Schemas.ReadFile(sijill.SQLiteDDLPath)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := ref.Exec(string(ddl)); err != nil {
		t.Fatal(err)
	}

	got, want := schemaOf(t, st.writer), schemaOf(t, ref)
	for k, w := range want {
		if g, ok := got[k]; !ok {
			t.Errorf("migrations do not create %s", k)
		} else if g != w {
			t.Errorf("%s differs:\nmigrated:  %s\nreference: %s", k, g, w)
		}
	}
	for k := range got {
		if _, ok := want[k]; !ok {
			t.Errorf("migrations create %s, which sqlite.sql does not", k)
		}
	}
}
