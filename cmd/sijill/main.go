// Command sijill is the Sijill memory layer: proxy, CLI tools, importers and
// maintenance commands (SPEC §8.3).
package main

import (
	"context"
	"fmt"
	"io"
	"os"
	"os/signal"
	"sort"
	"syscall"
)

// Exit codes.
const (
	exitOK             = 0
	exitFailure        = 1
	exitUsage          = 2
	exitNotImplemented = 3
)

type command struct {
	summary string
	run     func(ctx context.Context, args []string, stdout, stderr io.Writer) int
}

// commands returns the subcommand table. It is built by a function rather
// than held in a package-level var, per the "no package-level mutable state"
// convention.
func commands() map[string]command {
	tc := toolCommands()
	tool := func(name string) func(context.Context, []string, io.Writer, io.Writer) int {
		return func(ctx context.Context, args []string, stdout, stderr io.Writer) int {
			return tc[name].run(ctx, args, stdout, stderr, os.Stdin)
		}
	}
	return map[string]command{
		"serve":    {"Run the OpenAI-compatible proxy and admin API", serveCmd},
		"describe": {"Overview of the memory store (memory_describe)", tool("describe")},
		"search":   {"Full-text search over events (memory_search)", tool("search")},
		"read":     {"Read events by id, window or range (memory_read)", tool("read")},
		"query":    {"Run one read-only SQL SELECT against the views (memory_query)", tool("query")},
		"import":   {"Import transcripts (claude-code)", importCmd},
		"redact":   {"Redact events by id, session or time range", notImplemented("redact")},
		"project":  {"Run the projector once, or rebuild a projection", notImplemented("project")},
		"doctor":   {"Check SQLite capabilities, schema version and integrity", doctor},
	}
}

// notImplemented returns a closure that remembers name; each stub reports
// which subcommand was called.
func notImplemented(name string) func(context.Context, []string, io.Writer, io.Writer) int {
	return func(_ context.Context, _ []string, _, stderr io.Writer) int {
		fmt.Fprintf(stderr, "sijill %s: not implemented\n", name)
		return exitNotImplemented
	}
}

// run is main without the process-global side effects (os.Args, os.Exit),
// so tests can call it directly.
func run(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	cmds := commands()
	if len(args) == 0 {
		usage(stderr, cmds)
		return exitUsage
	}
	switch args[0] {
	case "-h", "--help", "help":
		usage(stdout, cmds)
		return exitOK
	}
	c, ok := cmds[args[0]]
	if !ok {
		fmt.Fprintf(stderr, "sijill: unknown command %q\n\n", args[0])
		usage(stderr, cmds)
		return exitUsage
	}
	return c.run(ctx, args[1:], stdout, stderr)
}

func usage(w io.Writer, cmds map[string]command) {
	names := make([]string, 0, len(cmds))
	for n := range cmds {
		names = append(names, n)
	}
	sort.Strings(names) // map iteration order is random in Go; sort for stable output.
	fmt.Fprintln(w, "usage: sijill <command> [arguments]")
	fmt.Fprintln(w)
	fmt.Fprintln(w, "commands:")
	for _, n := range names {
		fmt.Fprintf(w, "  %-9s %s\n", n, cmds[n].summary)
	}
}

func main() {
	// Cancel the context on Ctrl-C or SIGTERM so long-running commands can stop cleanly.
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	code := run(ctx, os.Args[1:], os.Stdout, os.Stderr)
	stop()
	os.Exit(code) // os.Exit skips deferred calls, so stop() runs explicitly first
}
