package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"os"

	"github.com/MahmoudDolah/sijill/internal/store"
)

// doctor implements `sijill doctor [--db path] [--json]` (SPEC §8.3). It
// never creates a store, and exits 1 if the store is missing or unhealthy.
func doctor(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("doctor", flag.ContinueOnError)
	fs.SetOutput(stderr)
	db := fs.String("db", "", "store path (default $SIJILL_STORE_PATH or ~/.local/share/sijill/sijill.db)")
	asJSON := fs.Bool("json", false, "print the report as JSON")
	if err := fs.Parse(args); err != nil {
		return exitUsage
	}
	path := *db
	if path == "" {
		var err error
		if path, err = defaultStorePath(os.Getenv); err != nil {
			fmt.Fprintln(stderr, "sijill doctor:", err)
			return exitFailure
		}
	}

	logger := slog.New(slog.NewTextHandler(stderr, &slog.HandlerOptions{Level: slog.LevelWarn}))
	s, err := store.Open(ctx, path, store.Options{MustExist: true, Logger: logger})
	if err != nil {
		fmt.Fprintf(stderr, "sijill doctor: cannot open store %s: %v\n", path, err)
		return exitFailure
	}
	defer s.Close()

	r, err := s.Check(ctx)
	if err != nil {
		fmt.Fprintln(stderr, "sijill doctor:", err)
		return exitFailure
	}
	if *asJSON {
		enc := json.NewEncoder(stdout)
		enc.SetIndent("", "  ")
		if err := enc.Encode(struct {
			store.Report
			Healthy bool `json:"healthy"` // embedding promotes Report's fields into the same JSON object
		}{r, r.Healthy()}); err != nil {
			fmt.Fprintln(stderr, "sijill doctor:", err)
			return exitFailure
		}
	} else {
		printReport(stdout, r)
	}
	if !r.Healthy() {
		return exitFailure
	}
	return exitOK
}

func printReport(w io.Writer, r store.Report) {
	okText := func(b bool) string {
		if b {
			return "ok"
		}
		return "MISSING"
	}
	fmt.Fprintf(w, "store       %s\n", r.Path)
	fmt.Fprintf(w, "store id    %s\n", r.StoreID)
	fmt.Fprintf(w, "sqlite      %s (fts5 %s, json %s)\n", r.SQLiteVersion, okText(r.FTS5), okText(r.JSON))
	fmt.Fprintf(w, "schema      %s, migration %d of %d\n", r.SchemaVersion, r.Migration, r.KnownMigrations)
	fmt.Fprintf(w, "events      %d in %d sessions\n", r.Events, r.Sessions)
	fmt.Fprintf(w, "integrity   %s (fts %s)\n", r.Integrity, r.FTSIntegrity)
	for _, p := range r.Projections {
		fmt.Fprintf(w, "projection  %-21s v%s %s, generation %d, watermark %d, %d behind\n",
			p.Name, p.Version, p.Status, p.Generation, p.Watermark, p.Lag)
	}
	if r.Healthy() {
		fmt.Fprintln(w, "healthy")
		return
	}
	for _, p := range r.Problems {
		fmt.Fprintf(w, "PROBLEM     %s\n", p)
	}
}
