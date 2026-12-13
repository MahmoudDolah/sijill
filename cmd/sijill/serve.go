package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"sync"
	"time"

	"github.com/MahmoudDolah/sijill/internal/config"
	"github.com/MahmoudDolah/sijill/internal/projector"
	"github.com/MahmoudDolah/sijill/internal/proxy"
	"github.com/MahmoudDolah/sijill/internal/scrub"
	"github.com/MahmoudDolah/sijill/internal/sqlguard"
	"github.com/MahmoudDolah/sijill/internal/store"
	"github.com/MahmoudDolah/sijill/internal/tools"
)

// shutdownGrace bounds how long serve waits for in-flight requests and the
// recording queue on shutdown.
const shutdownGrace = 30 * time.Second

func serveCmd(ctx context.Context, args []string, _, stderr io.Writer) int {
	fs := flag.NewFlagSet("serve", flag.ContinueOnError)
	fs.SetOutput(stderr)
	configPath := fs.String("config", "", "config file (default $SIJILL_CONFIG or ~/.config/sijill/sijill.yaml; optional unless named)")
	debug := fs.Bool("debug", false, "log at debug level")
	if err := fs.Parse(args); err != nil {
		return exitUsage
	}
	if fs.NArg() > 0 {
		fmt.Fprintf(stderr, "sijill serve: unexpected arguments %q\n", fs.Args())
		return exitUsage
	}
	cfg, err := loadConfig(*configPath)
	if err != nil {
		fmt.Fprintf(stderr, "sijill serve: config: %v\n", err)
		return exitUsage
	}
	level := slog.LevelInfo
	if *debug {
		level = slog.LevelDebug
	}
	log := slog.New(slog.NewTextHandler(stderr, &slog.HandlerOptions{Level: level}))
	for _, name := range config.UnknownEnv(os.Environ()) {
		log.Warn("environment variable names no config key and is ignored; see `sijill config check`", "name", name)
	}
	if err := serve(ctx, cfg, log, nil); err != nil {
		log.Error("serve failed", "err", err)
		return exitFailure
	}
	return exitOK
}

// loadConfig loads the named config file, else $SIJILL_CONFIG, else the
// optional ~/.config/sijill/sijill.yaml (SPEC §12).
func loadConfig(named string) (config.Config, error) {
	return loadConfigEnv(named, os.Getenv)
}

// loadConfigEnv is loadConfig with the environment passed in, for tests.
func loadConfigEnv(named string, getenv func(string) string) (config.Config, error) {
	path, required, home, err := configPath(named, getenv)
	if err != nil {
		return config.Config{}, err
	}
	return config.Load(path, required, home, getenv)
}

// configPath resolves which config file to read: the named one, else
// $SIJILL_CONFIG (both required to exist), else the optional
// ~/.config/sijill/sijill.yaml. It also returns the home directory.
func configPath(named string, getenv func(string) string) (path string, required bool, home string, err error) {
	home = getenv("HOME")
	if home == "" {
		if home, err = os.UserHomeDir(); err != nil {
			return "", false, "", err
		}
	}
	path, required = named, named != ""
	if !required {
		if path = getenv("SIJILL_CONFIG"); path != "" {
			required = true
		} else {
			path = filepath.Join(home, ".config", "sijill", "sijill.yaml")
		}
	}
	return path, required, home, nil
}

// serve runs the proxy and admin listeners until ctx is done, then drains
// them. ready, when set, gets the bound addresses (tests listen on :0).
func serve(ctx context.Context, cfg config.Config, log *slog.Logger, ready func(proxyAddr, adminAddr string)) error {
	// Memory is optional: if the store cannot open, the proxy still forwards (I4).
	var (
		st      *store.Store
		tl      *tools.Tools
		closers []func() error
	)
	warnUnsupported(cfg, log)
	sc, err := scrubber(cfg)
	if err != nil {
		return err
	}
	if s, t, cl, err := openMemory(ctx, cfg.Store.Path, sc, log); err != nil {
		log.Error("memory unavailable; running as a plain pass-through proxy", "store", cfg.Store.Path, "err", err)
	} else {
		st, tl, closers = s, t, cl
		log.Info("store open", "path", cfg.Store.Path)
	}
	defer func() {
		for i := len(closers) - 1; i >= 0; i-- {
			_ = closers[i]()
		}
	}()

	p := cfg.Proxy
	opts := proxy.Options{
		Upstream: p.Upstream, InjectTools: p.InjectTools, InjectL0: p.InjectL0, L0MaxTokens: p.L0MaxTokens,
		Budget: tools.Limits{
			Calls: p.Budget.MaxCalls, ResultTokens: p.Budget.MaxResultTokens,
			Wall: time.Duration(p.Budget.MaxSeconds * float64(time.Second)),
		},
		QueueSize: p.QueueSize, Logger: log,
	}
	// A nil *store.Store inside a non-nil interface would look like a store,
	// so the interfaces stay nil unless memory opened.
	var (
		ps    proxy.Store
		ptl   proxy.Tools
		admin proxy.Ingester
	)
	if st != nil {
		ps, ptl, admin = st, tl, st
	}
	px, err := proxy.New(ctx, ps, ptl, opts)
	if err != nil {
		return err
	}

	proxyLn, err := listen(ctx, cfg.Proxy.Listen, "proxy", log)
	if err != nil {
		return err
	}
	adminLn, err := listen(ctx, cfg.Admin.Listen, "admin", log)
	if err != nil {
		_ = proxyLn.Close()
		return err
	}
	// Both listeners refuse browsers and unknown Host names (§8.1.8); the
	// admin API, which writes to the log, also wants JSON and, when set, a token.
	proxyHandler := proxy.Guard(px.Handler(), proxy.GuardOptions{AllowedHosts: cfg.Proxy.AllowedHosts, Logger: log})
	adminHandler := proxy.Guard(proxy.AdminHandler(admin, px), proxy.GuardOptions{
		AllowedHosts: cfg.Admin.AllowedHosts, Token: cfg.Admin.Token, RequireJSON: true, Logger: log,
	})
	servers := []*http.Server{
		{Handler: proxyHandler, ReadHeaderTimeout: 10 * time.Second, ErrorLog: slog.NewLogLogger(log.Handler(), slog.LevelError)},
		{Handler: adminHandler, ReadHeaderTimeout: 10 * time.Second, ErrorLog: slog.NewLogLogger(log.Handler(), slog.LevelError)},
	}
	errc := make(chan error, 2)
	for i, ln := range []net.Listener{proxyLn, adminLn} {
		go func() { errc <- servers[i].Serve(ln) }() // since Go 1.22 each iteration has its own i and ln
	}
	log.Info("listening", "proxy", proxyLn.Addr().String(), "admin", adminLn.Addr().String(), "upstream", p.Upstream)
	if ready != nil {
		ready(proxyLn.Addr().String(), adminLn.Addr().String())
	}

	// The projector keeps L0 and L1 current in the background (SPEC §9.6).
	// Summaries run in their own loop: a model call can take a while, and the
	// deterministic projections should not wait for it.
	pctx, stopProjector := context.WithCancel(ctx)
	var projectors sync.WaitGroup
	if st != nil && cfg.Projector.Enabled {
		projectors.Go(func() { // WaitGroup.Go (Go 1.25) does the Add and Done
			runProjector(pctx, projector.New(st, projector.Options{Logger: log}), projectorInterval, log)
		})
		if sm := newSummarizer(st, cfg, log); sm != nil {
			projectors.Go(func() { runSummarizer(pctx, sm, summaryInterval, log) })
		}
	}

	var serveErr error
	select {
	case <-ctx.Done():
		log.Info("shutting down")
	case serveErr = <-errc:
	}
	// The parent ctx is already done, so shutdown gets a fresh deadline.
	sctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), shutdownGrace)
	defer cancel()
	var errs []error
	for _, s := range servers {
		errs = append(errs, s.Shutdown(sctx))
	}
	if err := px.Close(sctx); err != nil {
		errs = append(errs, fmt.Errorf("draining the recording queue: %w", err))
	}
	stopProjector()
	projectors.Wait() // before the deferred closers close the store
	if st := px.Stats(); st.DroppedWrites+st.FailedWrites > 0 {
		log.Warn("some recording was lost", "dropped_writes", st.DroppedWrites, "failed_writes", st.FailedWrites)
	}
	if errors.Is(serveErr, http.ErrServerClosed) {
		serveErr = nil
	}
	return errors.Join(append([]error{serveErr}, errs...)...)
}

// warnUnsupported logs config keys this build accepts but cannot act on
// yet, so setting one is not silently ignored.
func warnUnsupported(cfg config.Config, log *slog.Logger) {
	if cfg.Telemetry.OTLPEndpoint != "" {
		log.Warn("telemetry export is not implemented in this version; telemetry.otlp_endpoint is ignored",
			"otlp_endpoint", cfg.Telemetry.OTLPEndpoint)
	}
}

// openMemory opens the store (creating it), the guarded query pool and the
// tools. The closers run in reverse order.
func openMemory(ctx context.Context, path string, sc *scrub.Scrubber, log *slog.Logger) (*store.Store, *tools.Tools, []func() error, error) {
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return nil, nil, nil, err
	}
	st, err := store.Open(ctx, path, store.Options{Scrubber: sc, Logger: log})
	if err != nil {
		return nil, nil, nil, err
	}
	g, err := sqlguard.Open(ctx, st.Path(), sqlguard.Options{})
	if err != nil {
		_ = st.Close()
		return nil, nil, nil, err
	}
	tl, err := tools.New(st, g, tools.Options{Logger: log})
	if err != nil {
		_ = errors.Join(g.Close(), st.Close())
		return nil, nil, nil, err
	}
	return st, tl, []func() error{st.Close, g.Close}, nil
}

// listen binds addr and warns when it is not a loopback address (§8.1.8).
func listen(ctx context.Context, addr, name string, log *slog.Logger) (net.Listener, error) {
	var lc net.ListenConfig
	ln, err := lc.Listen(ctx, "tcp", addr)
	if err != nil {
		return nil, fmt.Errorf("%s listener: %w", name, err)
	}
	if ta, ok := ln.Addr().(*net.TCPAddr); ok && !ta.IP.IsLoopback() {
		log.Warn("listening beyond loopback; anyone who can reach this address can use it", "listener", name, "addr", ln.Addr().String())
	}
	return ln, nil
}
