package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"os"
	"strings"

	"github.com/MahmoudDolah/sijill/internal/sqlguard"
	"github.com/MahmoudDolah/sijill/internal/store"
	"github.com/MahmoudDolah/sijill/internal/tools"
)

// toolFlags are the flags every tool subcommand shares. The tool's own flags
// build its JSON input; --input replaces them with a raw input object, so
// shell agents can pass exactly what a model would.
type toolFlags struct {
	db     *string
	asJSON *bool
	input  *string
}

func newToolFlagSet(name string, stderr io.Writer) (*flag.FlagSet, toolFlags) {
	fs := flag.NewFlagSet(name, flag.ContinueOnError)
	fs.SetOutput(stderr)
	return fs, toolFlags{
		db:     fs.String("db", "", "store path (default $SIJILL_STORE_PATH or ~/.local/share/sijill/sijill.db)"),
		asJSON: fs.Bool("json", false, "print the tool result as JSON"),
		input:  fs.String("input", "", "raw tool input as a JSON object, or - to read it from stdin; replaces the other flags"),
	}
}

// listFlag collects a repeatable flag; each use may hold comma-separated values.
type listFlag []string

func (l *listFlag) String() string { return strings.Join(*l, ",") }

func (l *listFlag) Set(v string) error {
	for _, part := range strings.Split(v, ",") {
		if part = strings.TrimSpace(part); part != "" {
			*l = append(*l, part)
		}
	}
	return nil
}

// setFlags reports which flags were given on the command line, so the input
// object only carries fields the user set.
func setFlags(fs *flag.FlagSet) map[string]bool {
	set := map[string]bool{}
	fs.Visit(func(f *flag.Flag) { set[f.Name] = true }) // Visit walks only the flags that were set
	return set
}

// toolCommand wires one tool subcommand: parse flags, build the input,
// open the store, call the tool, print the result.
type toolCommand struct {
	name    string // CLI name, for messages
	tool    string // memory_* tool name
	usage   string
	define  func(fs *flag.FlagSet) func(set map[string]bool, args []string) (map[string]any, error)
	display func(w io.Writer, result json.RawMessage) error
}

func (c toolCommand) run(ctx context.Context, args []string, stdout, stderr io.Writer, stdin io.Reader) int {
	fs, common := newToolFlagSet(c.name, stderr)
	fs.Usage = func() {
		fmt.Fprintf(stderr, "usage: sijill %s %s\n\nflags:\n", c.name, c.usage)
		fs.PrintDefaults()
	}
	build := c.define(fs)
	if err := fs.Parse(args); err != nil {
		return exitUsage
	}

	var input json.RawMessage
	if *common.input != "" {
		set := setFlags(fs)
		delete(set, "db")
		delete(set, "json")
		delete(set, "input")
		if len(set) > 0 || fs.NArg() > 0 {
			fmt.Fprintf(stderr, "sijill %s: --input cannot be combined with other tool flags or arguments\n", c.name)
			return exitUsage
		}
		raw := []byte(*common.input)
		if *common.input == "-" {
			var err error
			if raw, err = io.ReadAll(stdin); err != nil {
				fmt.Fprintf(stderr, "sijill %s: read stdin: %v\n", c.name, err)
				return exitFailure
			}
		}
		input = raw
	} else {
		obj, err := build(setFlags(fs), fs.Args())
		if err != nil {
			fmt.Fprintf(stderr, "sijill %s: %v\n", c.name, err)
			fs.Usage()
			return exitUsage
		}
		if input, err = json.Marshal(obj); err != nil {
			fmt.Fprintf(stderr, "sijill %s: %v\n", c.name, err)
			return exitFailure
		}
	}

	tl, closeFn, err := openTools(ctx, *common.db, stderr)
	if err != nil {
		fmt.Fprintf(stderr, "sijill %s: %v\n", c.name, err)
		return exitFailure
	}
	defer closeFn()

	result := tl.Call(ctx, c.tool, input, nil)
	var envelope struct {
		Error *tools.Error `json:"error"`
	}
	_ = json.Unmarshal(result, &envelope) // the result is always a JSON object
	if *common.asJSON {
		var buf bytes.Buffer
		if err := json.Indent(&buf, result, "", "  "); err != nil {
			buf.Reset()
			buf.Write(result)
		}
		buf.WriteByte('\n')
		_, _ = stdout.Write(buf.Bytes())
	} else if envelope.Error == nil {
		if err := c.display(stdout, result); err != nil {
			fmt.Fprintf(stderr, "sijill %s: %v\n", c.name, err)
			return exitFailure
		}
	}
	if envelope.Error != nil {
		if !*common.asJSON {
			fmt.Fprintf(stderr, "sijill %s: %s: %s\n", c.name, envelope.Error.Code, envelope.Error.Message)
			if envelope.Error.Hint != "" {
				fmt.Fprintf(stderr, "hint: %s\n", envelope.Error.Hint)
			}
		}
		return exitFailure
	}
	return exitOK
}

// openTools opens an existing store, its guarded query pool and the tools.
func openTools(ctx context.Context, path string, stderr io.Writer) (*tools.Tools, func(), error) {
	if path == "" {
		var err error
		if path, err = defaultStorePath(os.Getenv); err != nil {
			return nil, nil, err
		}
	}
	logger := slog.New(slog.NewTextHandler(stderr, &slog.HandlerOptions{Level: slog.LevelWarn}))
	st, err := store.Open(ctx, path, store.Options{MustExist: true, Logger: logger})
	if err != nil {
		return nil, nil, fmt.Errorf("cannot open store %s: %w", path, err)
	}
	g, err := sqlguard.Open(ctx, st.Path(), sqlguard.Options{})
	if err != nil {
		_ = st.Close()
		return nil, nil, err
	}
	tl, err := tools.New(st, g, tools.Options{Logger: logger})
	if err != nil {
		_ = errors.Join(g.Close(), st.Close())
		return nil, nil, err
	}
	return tl, func() { _ = errors.Join(g.Close(), st.Close()) }, nil
}

// toolCommands returns the four tool subcommands (SPEC §8.3).
func toolCommands() map[string]toolCommand {
	return map[string]toolCommand{
		"describe": {name: "describe", tool: tools.Describe, usage: "[--include store,facts,sessions,views,help]",
			define: defineDescribe, display: displayDescribe},
		"search": {name: "search", tool: tools.Search, usage: "[flags] <query words...>",
			define: defineSearch, display: displaySearch},
		"read": {name: "read", tool: tools.Read,
			usage:  "<event-id...> | --session ID [--around ID] [--before N] [--after N] | --session ID --from N --to N",
			define: defineRead, display: displayRead},
		"query": {name: "query", tool: tools.Query, usage: "[--param value]... [--limit N] <sql>",
			define: defineQuery, display: displayQuery},
	}
}

func defineDescribe(fs *flag.FlagSet) func(map[string]bool, []string) (map[string]any, error) {
	var include listFlag
	fs.Var(&include, "include", "sections to show: store, facts, sessions, views, help (repeatable or comma-separated)")
	return func(set map[string]bool, args []string) (map[string]any, error) {
		if len(args) > 0 {
			return nil, fmt.Errorf("unexpected arguments %q", args)
		}
		in := map[string]any{}
		if set["include"] {
			in["include"] = []string(include)
		}
		return in, nil
	}
}

func defineSearch(fs *flag.FlagSet) func(map[string]bool, []string) (map[string]any, error) {
	var actors, kinds listFlag
	session := fs.String("session", "", "only this session")
	fs.Var(&actors, "actor", "only these actors (user, assistant, tool, system, harness)")
	fs.Var(&kinds, "kind", "only these kinds (message, tool_call, tool_result, ...)")
	since := fs.String("since", "", "RFC 3339 timestamp, inclusive")
	until := fs.String("until", "", "RFC 3339 timestamp, exclusive")
	internal := fs.Bool("internal", false, "include Sijill's own memory-tool traffic")
	limit := fs.Int("limit", 10, "hits per page (max 50)")
	offset := fs.Int("offset", 0, "hits to skip")
	return func(set map[string]bool, args []string) (map[string]any, error) {
		if len(args) == 0 {
			return nil, errors.New("missing query")
		}
		in := map[string]any{"query": strings.Join(args, " ")}
		if set["session"] {
			in["session_id"] = *session
		}
		if set["actor"] {
			in["actor"] = []string(actors)
		}
		if set["kind"] {
			in["kind"] = []string(kinds)
		}
		if set["since"] {
			in["since"] = *since
		}
		if set["until"] {
			in["until"] = *until
		}
		if set["internal"] {
			in["include_internal"] = *internal
		}
		if set["limit"] {
			in["limit"] = *limit
		}
		if set["offset"] {
			in["offset"] = *offset
		}
		return in, nil
	}
}

func defineRead(fs *flag.FlagSet) func(map[string]bool, []string) (map[string]any, error) {
	var events listFlag
	fs.Var(&events, "event", "event id (repeatable); ids may also be given as arguments")
	session := fs.String("session", "", "session for window or range mode")
	around := fs.String("around", "", "center the window on this event")
	before := fs.Int("before", 5, "events before the center (max 25)")
	after := fs.Int("after", 5, "events after the center (max 25)")
	from := fs.Int64("from", 0, "first seq of a range")
	to := fs.Int64("to", 0, "last seq of a range, inclusive")
	maxChars := fs.Int("max-chars", 4000, "characters per event (200 to 32768)")
	full := fs.Bool("full", false, "return the full stored text of truncated events")
	return func(set map[string]bool, args []string) (map[string]any, error) {
		in := map[string]any{}
		if ids := append([]string(events), args...); len(ids) > 0 {
			in["event_ids"] = ids
		}
		if set["session"] {
			in["session_id"] = *session
		}
		if set["around"] {
			in["around_event_id"] = *around
		}
		if set["before"] {
			in["before"] = *before
		}
		if set["after"] {
			in["after"] = *after
		}
		if set["from"] {
			in["from_seq"] = *from
		}
		if set["to"] {
			in["to_seq"] = *to
		}
		if set["max-chars"] {
			in["max_chars_per_event"] = *maxChars
		}
		if set["full"] {
			in["full_content"] = *full
		}
		return in, nil
	}
}

func defineQuery(fs *flag.FlagSet) func(map[string]bool, []string) (map[string]any, error) {
	var params []any
	fs.Func("param", "value for the next ? placeholder (repeatable); JSON scalars like 5, true or null keep their type, anything else is a string",
		func(v string) error {
			var x any
			if err := json.Unmarshal([]byte(v), &x); err == nil {
				switch x.(type) {
				case string, float64, bool, nil:
					params = append(params, json.RawMessage(v))
					return nil
				}
			}
			params = append(params, v)
			return nil
		})
	limit := fs.Int("limit", 100, "maximum rows (max 500)")
	return func(set map[string]bool, args []string) (map[string]any, error) {
		if len(args) == 0 {
			return nil, errors.New("missing SQL")
		}
		in := map[string]any{"sql": strings.Join(args, " ")}
		if len(params) > 0 {
			in["params"] = params
		}
		if set["limit"] {
			in["limit"] = *limit
		}
		return in, nil
	}
}
