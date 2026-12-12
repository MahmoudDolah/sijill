package main

import "fmt"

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
