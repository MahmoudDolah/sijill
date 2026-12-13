// Package tools implements the four read-only memory tools of SPEC §6:
// input validation against tools.schema.json, execution, output shaping,
// SPEC §6.6 error results and per-turn budgets (§6.8). The proxy, the CLI and
// the conformance suite all go through Call, so they share one code path.
package tools

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/MahmoudDolah/sijill/internal/sqlguard"
	"github.com/MahmoudDolah/sijill/internal/store"
)

// Tool names (SPEC §6.0).
const (
	Describe = "memory_describe"
	Search   = "memory_search"
	Read     = "memory_read"
	Query    = "memory_query"
)

// Store is what the tools need from the event store.
type Store interface {
	Stats(ctx context.Context) (store.Stats, error)
	Facts(ctx context.Context, n int) ([]store.Fact, error)
	RecentSessions(ctx context.Context, n int) ([]store.SessionRef, error)
	GetSession(ctx context.Context, sessionID string) (store.SessionRef, error)
	Search(ctx context.Context, req store.SearchRequest) (store.SearchResult, error)
	GetEvents(ctx context.Context, ids []string) ([]store.Event, []string, error)
	ReadWindow(ctx context.Context, sessionID, aroundID string, before, after int) (store.Window, error)
	ReadRange(ctx context.Context, sessionID string, from, to int64) (store.Window, error)
	GetBlob(ctx context.Context, sha string) ([]byte, error)
}

// Querier runs guarded SQL (SPEC §5.1); *sqlguard.Guard implements it.
type Querier interface {
	Query(ctx context.Context, sql string, params []any, limit int) (sqlguard.Result, error)
}

// Options configures New.
type Options struct {
	Logger *slog.Logger // defaults to slog.Default()
}

// Tools runs memory tool calls. It is safe for concurrent use.
type Tools struct {
	store   Store
	query   Querier
	schemas *schemas
	log     *slog.Logger
}

// New returns Tools over a store and a guarded query runner.
func New(st Store, q Querier, opts Options) (*Tools, error) {
	sch, err := loadSchemas()
	if err != nil {
		return nil, err
	}
	if opts.Logger == nil {
		opts.Logger = slog.Default()
	}
	return &Tools{store: st, query: q, schemas: sch, log: opts.Logger}, nil
}

// Error codes (SPEC §6.6).
const (
	CodeInvalidArgument = "invalid_argument"
	CodeSyntaxError     = "syntax_error"
	CodeNotFound        = "not_found"
	CodeForbidden       = "forbidden"
	CodeTimeout         = "timeout"
	CodeBudgetExhausted = "budget_exhausted"
	CodeUnavailable     = "unavailable"
	CodeInternal        = "internal"
)

// Error is a tool error result. It is returned as the tool's output, not as
// a transport error, so the model can recover (SPEC §6.0).
type Error struct {
	Code    string `json:"code"`
	Message string `json:"message"`
	Hint    string `json:"hint,omitempty"`
}

func (e *Error) Error() string { return e.Code + ": " + e.Message }

func toolErr(code, msg, hint string) *Error { return &Error{Code: code, Message: msg, Hint: hint} }

// errorResult is the {"error": {...}} envelope.
type errorResult struct {
	Error *Error `json:"error"`
}

// Call runs one tool. input is the tool's JSON arguments. The result is
// always a JSON object: the tool's output or an error result. budget may be
// nil when no adapter loop is enforcing one.
func (t *Tools) Call(ctx context.Context, name string, input json.RawMessage, budget Budget) json.RawMessage {
	start := time.Now()
	if budget != nil {
		if err := budget.Begin(); err != nil {
			return encodeError(toolErr(CodeBudgetExhausted, err.Error(), "Answer with what you have."))
		}
	}
	out, err := t.call(ctx, name, input, budget)
	var raw json.RawMessage
	if err != nil {
		raw = encodeError(t.classify(ctx, name, err))
	} else if raw, err = json.Marshal(out); err != nil {
		raw = encodeError(toolErr(CodeInternal, "encode result: "+err.Error(), ""))
	}
	if budget != nil {
		// A result may not take the turn past its token budget (§6.8): it is
		// refused, so the model can ask for less, and the refusal is charged.
		if left := budget.Remaining().ResultTokensRemaining; err == nil && resultTokens(len(raw)) > left {
			raw = encodeError(toolErr(CodeInvalidArgument,
				fmt.Sprintf("the result is about %d tokens; this turn has %d result tokens left", resultTokens(len(raw)), left),
				"Ask for less: fewer event_ids, a smaller before/after or max_chars_per_event, a lower limit, "+
					"or fewer columns and rows."))
		}
		budget.End(len(raw), time.Since(start))
	}
	return raw
}

func (t *Tools) call(ctx context.Context, name string, input json.RawMessage, budget Budget) (any, error) {
	if len(bytes.TrimSpace(input)) == 0 {
		input = json.RawMessage(`{}`)
	}
	if err := t.schemas.validate(name, input); err != nil {
		return nil, err
	}
	switch name {
	case Describe:
		var in DescribeInput
		if err := decode(input, &in); err != nil {
			return nil, err
		}
		return t.Describe(ctx, in, budget)
	case Search:
		var in SearchInput
		if err := decode(input, &in); err != nil {
			return nil, err
		}
		return t.Search(ctx, in)
	case Read:
		var in ReadInput
		if err := decode(input, &in); err != nil {
			return nil, err
		}
		return t.Read(ctx, in)
	case Query:
		var in QueryInput
		if err := decode(input, &in); err != nil {
			return nil, err
		}
		return t.Query(ctx, in)
	}
	return nil, toolErr(CodeInvalidArgument, fmt.Sprintf("unknown tool %q", name),
		"The tools are memory_describe, memory_search, memory_read and memory_query.")
}

// decode unmarshals validated input. UseNumber keeps query params exact, so
// an integer binds as an integer.
func decode(input json.RawMessage, v any) error {
	d := json.NewDecoder(bytes.NewReader(input))
	d.UseNumber()
	if err := d.Decode(v); err != nil {
		return toolErr(CodeInvalidArgument, err.Error(), "")
	}
	return nil
}

// classify maps an error to a SPEC §6.6 result. Errors are mapped here
// only, at the tool boundary (CLAUDE.md).
func (t *Tools) classify(ctx context.Context, name string, err error) *Error {
	var te *Error
	switch {
	case errors.As(err, &te):
		return te
	case store.Unavailable(err):
		return toolErr(CodeUnavailable, "memory store unavailable", "Continue without memory.")
	case errors.Is(err, store.ErrNotFound):
		return toolErr(CodeNotFound, err.Error(), "Use ids from memory_search or memory_describe results.")
	case errors.Is(err, store.ErrInvalidArgument):
		return toolErr(CodeInvalidArgument, err.Error(), "")
	case errors.Is(err, store.ErrSearchSyntax):
		return toolErr(CodeSyntaxError, "search query could not be parsed", searchSyntaxHint)
	case errors.Is(err, sqlguard.ErrForbidden):
		return toolErr(CodeForbidden, err.Error(), "Use one SELECT over the v_* views that memory_describe lists.")
	case errors.Is(err, sqlguard.ErrSyntax):
		return toolErr(CodeSyntaxError, err.Error(), "Check the view and column names in memory_describe.")
	case errors.Is(err, sqlguard.ErrTimeout):
		return toolErr(CodeTimeout, err.Error(), "Narrow the query with WHERE filters or a smaller LIMIT.")
	case errors.Is(err, sqlguard.ErrTooLarge):
		return toolErr(CodeInvalidArgument, err.Error(), "Select smaller values, or aggregate fewer rows.")
	}
	t.log.ErrorContext(ctx, "memory tool failed", "tool", name, "err", err)
	return toolErr(CodeInternal, "internal error", "")
}

func encodeError(e *Error) json.RawMessage {
	raw, err := json.Marshal(errorResult{Error: e})
	if err != nil { // cannot happen for three strings, but never return invalid JSON
		return json.RawMessage(`{"error":{"code":"internal","message":"encode error"}}`)
	}
	return raw
}
