package main

import (
	"fmt"

	"github.com/MahmoudDolah/sijill/internal/config"
	"github.com/MahmoudDolah/sijill/internal/scrub"
)

// defaultStorePath is the store a command opens when --db is not given: the
// config's store.path (SPEC §12), resolved exactly as serve resolves it, so
// the CLI and the proxy always agree. getenv is a parameter so tests need not
// touch the real environment.
func defaultStorePath(getenv func(string) string) (string, error) {
	cfg, err := loadConfigEnv("", getenv)
	if err != nil {
		return "", fmt.Errorf("config: %w", err)
	}
	return cfg.Store.Path, nil
}

// scrubber returns the default secret patterns plus the config's
// scrub.extra_patterns (SPEC §11.1), each named custom_<n> in what it
// replaces: [REDACTED:custom_1].
func scrubber(cfg config.Config) (*scrub.Scrubber, error) {
	extra := make([]scrub.Pattern, 0, len(cfg.Scrub.ExtraPatterns))
	for i, expr := range cfg.Scrub.ExtraPatterns {
		p, err := scrub.NewPattern(fmt.Sprintf("custom_%d", i+1), expr)
		if err != nil {
			return nil, err
		}
		extra = append(extra, p)
	}
	return scrub.New(extra...), nil
}
