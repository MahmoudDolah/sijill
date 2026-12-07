package main

import (
	"errors"
	"os"
	"path/filepath"
)

// defaultStorePath resolves the store location: $SIJILL_STORE_PATH (the env
// override of store.path, SPEC §12), else $XDG_DATA_HOME/sijill/sijill.db,
// else ~/.local/share/sijill/sijill.db. getenv is a parameter so tests need
// not touch the real environment.
func defaultStorePath(getenv func(string) string) (string, error) {
	if p := getenv("SIJILL_STORE_PATH"); p != "" {
		return p, nil
	}
	if d := getenv("XDG_DATA_HOME"); d != "" {
		return filepath.Join(d, "sijill", "sijill.db"), nil
	}
	home := getenv("HOME")
	if home == "" {
		var err error
		if home, err = os.UserHomeDir(); err != nil {
			return "", errors.New("cannot find the store: set SIJILL_STORE_PATH or pass --db")
		}
	}
	return filepath.Join(home, ".local", "share", "sijill", "sijill.db"), nil
}
