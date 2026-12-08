package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"os"
	"slices"
	"time"

	"github.com/MahmoudDolah/sijill/internal/projector"
	"github.com/MahmoudDolah/sijill/internal/store"
)

func projectCmd(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("project", flag.ContinueOnError)
	fs.SetOutput(stderr)
	db := fs.String("db", "", "store path (default $SIJILL_STORE_PATH or ~/.local/share/sijill/sijill.db)")
	rebuild := fs.Bool("rebuild", false, "rebuild into a new generation even if the version is unchanged")
	var only listFlag
	fs.Var(&only, "projection", "with --rebuild, only these projections (repeatable or comma-separated)")
	asJSON := fs.Bool("json", false, "print the results as JSON")
	fs.Usage = func() {
		fmt.Fprintln(stderr, "usage: sijill project [--db path] [--rebuild [--projection name]...] [--json]")
		fmt.Fprintln(stderr, "\nRuns the projector until it has caught up with the log. Projections whose")
		fmt.Fprintln(stderr, "version changed are rebuilt into a new generation first.\n\nflags:")
		fs.PrintDefaults()
	}
	if err := fs.Parse(args); err != nil {
		return exitUsage
	}
	if fs.NArg() > 0 || (len(only) > 0 && !*rebuild) {
		fs.Usage()
		return exitUsage
	}

	path := *db
	if path == "" {
		var err error
		if path, err = defaultStorePath(os.Getenv); err != nil {
			fmt.Fprintln(stderr, "sijill project:", err)
			return exitFailure
		}
	}
	logger := slog.New(slog.NewTextHandler(stderr, &slog.HandlerOptions{Level: slog.LevelWarn}))
	st, err := store.Open(ctx, path, store.Options{MustExist: true, Logger: logger})
	if err != nil {
		fmt.Fprintf(stderr, "sijill project: cannot open store %s: %v\n", path, err)
		return exitFailure
	}
	defer func() { _ = st.Close() }()

	p := projector.New(st, projector.Options{Logger: logger})
	var names []string
	if *rebuild {
		names = p.Names()
		if len(only) > 0 {
			for _, n := range only {
				if !slices.Contains(names, n) {
					fmt.Fprintf(stderr, "sijill project: unknown projection %q (have %v)\n", n, names)
					return exitUsage
				}
			}
			names = only
		}
	}
	started := time.Now()
	res, err := p.Run(ctx, names...)
	if err != nil {
		fmt.Fprintln(stderr, "sijill project:", err)
		return exitFailure
	}
	if *asJSON {
		enc := json.NewEncoder(stdout)
		enc.SetIndent("", "  ")
		_ = enc.Encode(res)
		return exitOK
	}
	for _, r := range res {
		what := "caught up"
		if r.Rebuilt {
			what = "rebuilt"
		}
		fmt.Fprintf(stdout, "%-18s v%s  generation %d  watermark %d  %d events read  %s\n",
			r.Name, r.Version, r.Generation, r.Watermark, r.Processed, what)
	}
	fmt.Fprintf(stdout, "done in %s\n", time.Since(started).Round(time.Millisecond))
	return exitOK
}

// projectorInterval is how often serve runs the projector (SPEC §9.2 reference).
const projectorInterval = 2 * time.Second

// runProjector runs p every interval until ctx is done. It logs a failure
// once until the projector succeeds again, so a broken store does not
// flood the log.
func runProjector(ctx context.Context, p *projector.Projector, interval time.Duration, log *slog.Logger) {
	t := time.NewTicker(interval)
	defer t.Stop()
	failing := false
	for {
		if _, err := p.Run(ctx); err != nil && ctx.Err() == nil {
			if !failing {
				log.Error("projector run failed; retrying", "err", err)
			}
			failing = true
		} else if failing {
			log.Info("projector recovered")
			failing = false
		}
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}
