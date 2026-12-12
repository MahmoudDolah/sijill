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

	"github.com/MahmoudDolah/sijill/internal/config"
	"github.com/MahmoudDolah/sijill/internal/llm"
	"github.com/MahmoudDolah/sijill/internal/projector"
	"github.com/MahmoudDolah/sijill/internal/store"
)

func projectCmd(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("project", flag.ContinueOnError)
	fs.SetOutput(stderr)
	db := fs.String("db", "", "store path (default $SIJILL_STORE_PATH or ~/.local/share/sijill/sijill.db)")
	configPath := fs.String("config", "", "config file (default $SIJILL_CONFIG or ~/.config/sijill/sijill.yaml; optional unless named)")
	rebuild := fs.Bool("rebuild", false, "rebuild into a new generation even if the version is unchanged")
	var only listFlag
	fs.Var(&only, "projection", "with --rebuild, only these projections (repeatable or comma-separated)")
	asJSON := fs.Bool("json", false, "print the results as JSON")
	fs.Usage = func() {
		fmt.Fprintln(stderr, "usage: sijill project [--config file] [--db path] [--rebuild [--projection name]...] [--json]")
		fmt.Fprintln(stderr, "\nRuns the projector until it has caught up with the log. Projections whose")
		fmt.Fprintln(stderr, "version changed are rebuilt into a new generation first. Session summaries")
		fmt.Fprintln(stderr, "run too when projector.summaries is enabled in the config.\n\nflags:")
		fs.PrintDefaults()
	}
	if err := fs.Parse(args); err != nil {
		return exitUsage
	}
	if fs.NArg() > 0 || (len(only) > 0 && !*rebuild) {
		fs.Usage()
		return exitUsage
	}

	cfg, err := loadConfig(*configPath)
	if err != nil {
		fmt.Fprintln(stderr, "sijill project: config:", err)
		return exitUsage
	}
	path := *db
	if path == "" {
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
	sm := newSummarizer(st, cfg, logger)
	known := p.Names()
	if sm != nil {
		known = append(known, sm.Name())
	}
	var names []string
	if *rebuild {
		names = known
		if len(only) > 0 {
			for _, n := range only {
				if !slices.Contains(known, n) {
					fmt.Fprintf(stderr, "sijill project: unknown projection %q (have %v)\n", n, known)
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
	var sres *projector.SummaryResult
	if sm != nil {
		r, err := sm.Run(ctx, slices.Contains(names, sm.Name()))
		if err != nil {
			fmt.Fprintln(stderr, "sijill project:", err)
			return exitFailure
		}
		sres = &r
	}
	if *asJSON {
		enc := json.NewEncoder(stdout)
		enc.SetIndent("", "  ")
		_ = enc.Encode(struct {
			Projections []projector.Result       `json:"projections"`
			Summaries   *projector.SummaryResult `json:"summaries,omitempty"`
		}{res, sres})
		return exitOK
	}
	for _, r := range res {
		fmt.Fprintf(stdout, "%-20s v%s  generation %d  watermark %d  %d events read  %s\n",
			r.Name, r.Version, r.Generation, r.Watermark, r.Processed, rebuiltWord(r.Rebuilt))
	}
	if sres != nil {
		fmt.Fprintf(stdout, "%-20s v%s  generation %d  watermark %d  %d summarized, %d model calls, %d failed  %s\n",
			sres.Name, sres.Version, sres.Generation, sres.Watermark, sres.Summarized, sres.ModelCalls, sres.Failed,
			rebuiltWord(sres.Rebuilt))
	}
	fmt.Fprintf(stdout, "done in %s\n", time.Since(started).Round(time.Millisecond))
	if sres != nil && sres.Failed > 0 {
		return exitFailure
	}
	return exitOK
}

func rebuiltWord(rebuilt bool) string {
	if rebuilt {
		return "rebuilt"
	}
	return "caught up"
}

// summaryInterval is how often serve looks for sessions to summarize.
const summaryInterval = 10 * time.Second

// newSummarizer returns the configured session summarizer (SPEC §9.4), or
// nil when summaries are off.
func newSummarizer(st *store.Store, cfg config.Config, log *slog.Logger) *projector.Summarizer {
	sm := cfg.Projector.Summaries
	if !cfg.Projector.Enabled || !sm.Enabled {
		return nil
	}
	return projector.NewSummarizer(st, llm.New(sm.Endpoint, nil), projector.SummaryOptions{
		Model: sm.Model, Idle: time.Duration(sm.IdleMinutes) * time.Minute, Logger: log,
	})
}

// runSummarizer runs s every interval until ctx is done, logging a failure
// once until it succeeds again.
func runSummarizer(ctx context.Context, s *projector.Summarizer, interval time.Duration, log *slog.Logger) {
	t := time.NewTicker(interval)
	defer t.Stop()
	failing := false
	for {
		if _, err := s.Run(ctx, false); err != nil && ctx.Err() == nil {
			if !failing {
				log.Error("summarizer run failed; retrying", "err", err)
			}
			failing = true
		} else if failing {
			log.Info("summarizer recovered")
			failing = false
		}
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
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
