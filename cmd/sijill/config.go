package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"os"

	"github.com/MahmoudDolah/sijill/internal/config"
)

// configCmd implements `sijill config check` (SPEC §12): the effective
// value and source of every key, invalid values, and SIJILL_* variables
// that name no key. It exits 1 when anything is wrong.
func configCmd(_ context.Context, args []string, stdout, stderr io.Writer) int {
	return configCheck(args, stdout, stderr, os.Getenv, os.Environ())
}

func configCheck(args []string, stdout, stderr io.Writer, getenv func(string) string, environ []string) int {
	if len(args) == 0 || args[0] != "check" {
		fmt.Fprintln(stderr, "usage: sijill config check [--config path] [--json]")
		return exitUsage
	}
	fs := flag.NewFlagSet("config check", flag.ContinueOnError)
	fs.SetOutput(stderr)
	named := fs.String("config", "", "config file (default $SIJILL_CONFIG or ~/.config/sijill/sijill.yaml)")
	asJSON := fs.Bool("json", false, "print the report as JSON")
	if err := fs.Parse(args[1:]); err != nil {
		return exitUsage
	}
	if fs.NArg() > 0 {
		fmt.Fprintf(stderr, "sijill config check: unexpected arguments %q\n", fs.Args())
		return exitUsage
	}
	path, required, home, err := configPath(*named, getenv)
	if err != nil {
		fmt.Fprintln(stderr, "sijill config check:", err)
		return exitFailure
	}
	rep, err := config.Explain(path, required, home, getenv)
	if err != nil { // unreadable file, bad YAML, an unknown key or a bad SIJILL_* value
		fmt.Fprintln(stderr, "sijill config check:", err)
		return exitFailure
	}
	unknown := config.UnknownEnv(environ)

	if *asJSON {
		enc := json.NewEncoder(stdout)
		enc.SetIndent("", "  ")
		out := struct {
			config.Report
			UnknownEnv []string `json:"unknown_env"`
			OK         bool     `json:"ok"`
		}{rep, append([]string{}, unknown...), len(rep.Errors) == 0 && len(unknown) == 0}
		if err := enc.Encode(out); err != nil {
			fmt.Fprintln(stderr, "sijill config check:", err)
			return exitFailure
		}
	} else {
		if rep.File != "" {
			fmt.Fprintf(stdout, "config file: %s\n\n", rep.File)
		} else {
			fmt.Fprintf(stdout, "config file: none (%s not found); defaults and environment only\n\n", rep.Searched)
		}
		for _, s := range rep.Settings {
			fmt.Fprintf(stdout, "  %-36s %-40s %s\n", s.Key, display(s.Value), s.Source)
		}
		for _, n := range rep.Notes {
			fmt.Fprintf(stdout, "\nnote: %s", n)
		}
		for _, name := range unknown {
			fmt.Fprintf(stdout, "\nunknown: %s names no config key and is ignored", name)
		}
		for _, e := range rep.Errors {
			fmt.Fprintf(stdout, "\ninvalid: %s", e)
		}
		if len(rep.Notes)+len(unknown)+len(rep.Errors) > 0 {
			fmt.Fprintln(stdout)
		}
	}
	if len(rep.Errors) > 0 || len(unknown) > 0 {
		if !*asJSON {
			fmt.Fprintf(stdout, "\nconfig check: %d problem(s)\n", len(rep.Errors)+len(unknown))
		}
		return exitFailure
	}
	if !*asJSON {
		fmt.Fprintln(stdout, "\nconfig check: ok")
	}
	return exitOK
}

// display shows a value compactly: lists as JSON, empty strings as "".
func display(v any) string {
	switch x := v.(type) {
	case string:
		if x == "" {
			return `""`
		}
		return x
	case []string:
		b, _ := json.Marshal(x)
		if x == nil {
			return "[]"
		}
		return string(b)
	}
	return fmt.Sprint(v)
}
