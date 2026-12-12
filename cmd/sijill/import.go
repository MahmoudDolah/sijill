package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"maps"
	"os"
	"path/filepath"
	"slices"

	"github.com/MahmoudDolah/sijill/internal/importers/claudecode"
	"github.com/MahmoudDolah/sijill/internal/store"
)

// importCmd implements `sijill import claude-code [flags] [path...]`.
func importCmd(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	if len(args) == 0 || args[0] != "claude-code" {
		fmt.Fprintln(stderr, "usage: sijill import claude-code [--db path] [--dry-run] [--json] [path...]")
		fmt.Fprintln(stderr, "\nsources: claude-code")
		return exitUsage
	}
	fs := flag.NewFlagSet("import claude-code", flag.ContinueOnError)
	fs.SetOutput(stderr)
	db := fs.String("db", "", "store path (default: store.path from the config, see docs/local-llm.md); created if missing")
	dry := fs.Bool("dry-run", false, "map everything and report counts without writing")
	asJSON := fs.Bool("json", false, "print the report as JSON")
	fs.Usage = func() {
		fmt.Fprintln(stderr, "usage: sijill import claude-code [flags] [path...]")
		fmt.Fprintln(stderr, "\nImports Claude Code transcripts (.jsonl files, or directories searched recursively;")
		fmt.Fprintln(stderr, "default ~/.claude/projects). Source files are only read.\n\nflags:")
		fs.PrintDefaults()
	}
	if err := fs.Parse(args[1:]); err != nil {
		return exitUsage
	}

	paths := fs.Args()
	if len(paths) == 0 {
		home, err := os.UserHomeDir()
		if err != nil {
			fmt.Fprintln(stderr, "sijill import:", err)
			return exitFailure
		}
		paths = []string{filepath.Join(home, ".claude", "projects")}
	}
	files, err := claudecode.Files(paths)
	if err != nil {
		fmt.Fprintln(stderr, "sijill import:", err)
		return exitFailure
	}

	logger := slog.New(slog.NewTextHandler(stderr, &slog.HandlerOptions{Level: slog.LevelError})) // warnings go in the report
	var st claudecode.Appender
	if !*dry {
		cfg, err := loadConfig("")
		if err != nil {
			fmt.Fprintln(stderr, "sijill import: config:", err)
			return exitUsage
		}
		sc, err := scrubber(cfg)
		if err != nil {
			fmt.Fprintln(stderr, "sijill import:", err)
			return exitUsage
		}
		path := *db
		if path == "" {
			path = cfg.Store.Path
		}
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			fmt.Fprintln(stderr, "sijill import:", err)
			return exitFailure
		}
		s, err := store.Open(ctx, path, store.Options{Scrubber: sc, Logger: logger})
		if err != nil {
			fmt.Fprintf(stderr, "sijill import: cannot open store %s: %v\n", path, err)
			return exitFailure
		}
		defer s.Close()
		st = s
	}

	rep, err := claudecode.New(st, claudecode.Options{DryRun: *dry, Logger: logger}).ImportFiles(ctx, files)
	if *asJSON {
		enc := json.NewEncoder(stdout)
		enc.SetIndent("", "  ")
		_ = enc.Encode(rep)
	} else {
		printImportReport(stdout, rep)
	}
	if err != nil {
		fmt.Fprintln(stderr, "sijill import:", err)
		return exitFailure
	}
	return exitOK
}

func printImportReport(w io.Writer, r claudecode.Report) {
	if r.DryRun {
		fmt.Fprintln(w, "dry run: nothing written")
	}
	fmt.Fprintf(w, "files       %d\n", r.Files)
	fmt.Fprintf(w, "records     %d (%d malformed, %d rejected by the store)\n", r.Records, r.Malformed, r.Invalid)
	fmt.Fprintf(w, "sessions    %d\n", r.Sessions)
	total := 0
	for _, n := range r.Events {
		total += n
	}
	if r.DryRun {
		fmt.Fprintf(w, "events      %d\n", total)
	} else {
		fmt.Fprintf(w, "events      %d (%d new, %d already stored)\n", total, r.Written, r.Duplicates)
	}
	for _, k := range slices.Sorted(maps.Keys(r.Events)) {
		fmt.Fprintf(w, "  %-18s %d\n", k, r.Events[k])
	}
	if len(r.Skipped) > 0 {
		fmt.Fprintln(w, "skipped")
		for _, k := range slices.Sorted(maps.Keys(r.Skipped)) {
			fmt.Fprintf(w, "  %-36s %d\n", k, r.Skipped[k])
		}
	}
	if r.WarningCount > 0 {
		fmt.Fprintf(w, "warnings    %d", r.WarningCount)
		if r.WarningCount > len(r.Warnings) {
			fmt.Fprintf(w, " (first %d shown)", len(r.Warnings))
		}
		fmt.Fprintln(w)
		for _, msg := range r.Warnings {
			fmt.Fprintf(w, "  %s\n", msg)
		}
	}
}
