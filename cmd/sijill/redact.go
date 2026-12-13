package main

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"os"
	"strings"

	"github.com/MahmoudDolah/sijill/internal/store"
)

// redactCmd implements `sijill redact` (SPEC §8.3, §11.2). It always looks
// up the targets first, prints what it would redact, and asks before
// writing unless --yes is given. --dry-run stops after the lookup.
func redactCmd(ctx context.Context, args []string, stdout, stderr io.Writer, stdin io.Reader) int {
	fs := flag.NewFlagSet("redact", flag.ContinueOnError)
	fs.SetOutput(stderr)
	db := fs.String("db", "", "store path (default: store.path from the config, see docs/local-llm.md)")
	var events listFlag
	fs.Var(&events, "event", "event id to redact; repeatable or comma-separated")
	session := fs.String("session", "", "redact every event of this session")
	before := fs.String("before", "", "redact events with ts before this RFC 3339 time")
	after := fs.String("after", "", "redact events with ts at or after this RFC 3339 time")
	reason := fs.String("reason", "", "why, recorded in the redaction event (scrubbed like any write)")
	dry := fs.Bool("dry-run", false, "list what would be redacted and change nothing")
	yes := fs.Bool("yes", false, "do not ask for confirmation")
	vacuum := fs.Bool("vacuum", false, "run VACUUM afterwards, so freed pages leave the file and it shrinks")
	asJSON := fs.Bool("json", false, "print the result as JSON")
	fs.Usage = func() {
		fmt.Fprintln(stderr, "usage: sijill redact (--event id ... | --session id | --before ts | --after ts) [flags]")
		fmt.Fprintln(stderr, "       sijill redact --vacuum")
		fmt.Fprintln(stderr, "\nClears the content of the selected events (SPEC §11.2). Selectors combine with AND.")
		fmt.Fprintln(stderr, "Event ids, sessions and timestamps stay, so the log keeps its shape. This cannot be undone.\n\nflags:")
		fs.PrintDefaults()
	}
	if err := fs.Parse(args); err != nil {
		return exitUsage
	}
	if fs.NArg() > 0 {
		fmt.Fprintf(stderr, "sijill redact: unexpected argument %q\n", fs.Arg(0))
		fs.Usage()
		return exitUsage
	}
	target := store.RedactTarget{EventIDs: events, SessionID: *session, Before: *before, After: *after}
	noTarget := len(target.EventIDs) == 0 && target.SessionID == "" && target.Before == "" && target.After == ""
	if noTarget && !*vacuum {
		fmt.Fprintln(stderr, "sijill redact: give at least one of --event, --session, --before, --after (or only --vacuum)")
		fs.Usage()
		return exitUsage
	}

	st, err := openForRedact(ctx, *db, stderr)
	if err != nil {
		fmt.Fprintln(stderr, "sijill redact:", err)
		return exitFailure
	}
	defer func() { _ = st.Close() }()
	if noTarget { // --vacuum alone: compact after earlier redactions
		if err := st.Vacuum(ctx); err != nil {
			fmt.Fprintln(stderr, "sijill redact:", err)
			return exitFailure
		}
		return exitOK
	}

	req := store.RedactRequest{Target: target, Reason: *reason, Adapter: "cli", DryRun: true}
	plan, err := st.Redact(ctx, req)
	if err != nil {
		return redactError(stderr, err)
	}
	if len(plan.EventIDs) == 0 || *dry {
		return printRedact(stdout, stderr, plan, *asJSON)
	}
	if !*yes {
		fmt.Fprintf(stderr, "Redact %d events in %d sessions? Their content is cleared for good. [y/N] ",
			len(plan.EventIDs), len(plan.SessionIDs))
		if !confirmed(stdin) {
			fmt.Fprintln(stderr, "sijill redact: aborted; nothing changed")
			return exitFailure
		}
	}

	req.DryRun = false
	res, err := st.Redact(ctx, req)
	if err != nil {
		return redactError(stderr, err)
	}
	if code := printRedact(stdout, stderr, res, *asJSON); code != exitOK {
		return code
	}
	if *vacuum {
		if err := st.Vacuum(ctx); err != nil {
			fmt.Fprintln(stderr, "sijill redact: redaction done, but", err)
			return exitFailure
		}
	} else if !*asJSON {
		fmt.Fprintln(stderr, "After a large redaction, run `sijill redact --vacuum` to shrink the store file.")
	}
	if !*asJSON {
		fmt.Fprintln(stderr, "Copies and backups of the store file still hold the old content (SPEC §11.3).")
	}
	return exitOK
}

// openForRedact opens an existing store with the configured scrubber, so
// the reason is scrubbed with the same patterns as everything else.
func openForRedact(ctx context.Context, path string, stderr io.Writer) (*store.Store, error) {
	cfg, err := loadConfig("")
	if err != nil {
		return nil, fmt.Errorf("config: %w", err)
	}
	sc, err := scrubber(cfg)
	if err != nil {
		return nil, err
	}
	if path == "" {
		path = cfg.Store.Path
	}
	logger := slog.New(slog.NewTextHandler(stderr, &slog.HandlerOptions{Level: slog.LevelWarn}))
	st, err := store.Open(ctx, path, store.Options{MustExist: true, Scrubber: sc, Logger: logger})
	if err != nil {
		return nil, fmt.Errorf("cannot open store %s: %w", path, err)
	}
	return st, nil
}

// confirmed reads one line and reports whether it is y or yes. End of
// input (a script without --yes) is a no.
func confirmed(stdin io.Reader) bool {
	line, err := bufio.NewReader(stdin).ReadString('\n')
	if err != nil && !errors.Is(err, io.EOF) {
		return false
	}
	switch strings.ToLower(strings.TrimSpace(line)) {
	case "y", "yes":
		return true
	}
	return false
}

func redactError(stderr io.Writer, err error) int {
	fmt.Fprintln(stderr, "sijill redact:", err)
	if errors.Is(err, store.ErrInvalidArgument) {
		return exitUsage
	}
	return exitFailure
}

func printRedact(stdout, stderr io.Writer, r store.RedactResult, asJSON bool) int {
	if asJSON {
		enc := json.NewEncoder(stdout)
		enc.SetIndent("", "  ")
		if err := enc.Encode(r); err != nil {
			fmt.Fprintln(stderr, "sijill redact:", err)
			return exitFailure
		}
		return exitOK
	}
	switch {
	case len(r.EventIDs) == 0:
		fmt.Fprintln(stdout, "nothing to redact")
		return exitOK
	case r.DryRun:
		fmt.Fprintf(stdout, "would redact %d events in %d sessions:\n", len(r.EventIDs), len(r.SessionIDs))
	default:
		fmt.Fprintf(stdout, "redacted %d events in %d sessions (redaction event %s):\n",
			len(r.EventIDs), len(r.SessionIDs), r.RedactionEventID)
	}
	for _, s := range r.SessionIDs {
		fmt.Fprintln(stdout, "  session", s)
	}
	if r.DryRun {
		for _, id := range r.EventIDs {
			fmt.Fprintln(stdout, "  event  ", id)
		}
	}
	return exitOK
}

// stdinCommand adapts a command that reads stdin to the command table.
func stdinCommand(f func(context.Context, []string, io.Writer, io.Writer, io.Reader) int) func(context.Context, []string, io.Writer, io.Writer) int {
	return func(ctx context.Context, args []string, stdout, stderr io.Writer) int {
		return f(ctx, args, stdout, stderr, os.Stdin)
	}
}
