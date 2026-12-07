// Package conformance is the Sijill store conformance suite (SPEC §13). Run
// it from a test with a Backend constructor; sqlite_test.go runs it against
// the reference store. M1 covers event schema, immutability, ordering,
// idempotency, truncation and redaction; M2 adds search, read, query safety,
// views and errors, exercised through the tool layer. M6 adds staleness.
package conformance

import (
	"context"
	"database/sql"
	"encoding/json"
	"testing"

	"github.com/MahmoudDolah/sijill/internal/store"
	"github.com/MahmoudDolah/sijill/internal/tools"
)

// Store is the store interface the suite exercises.
type Store interface {
	Append(ctx context.Context, events []store.Event) ([]store.AppendResult, error)
	Redact(ctx context.Context, req store.RedactRequest) (store.RedactResult, error)
	GetEvent(ctx context.Context, eventID string) (store.Event, error)
	GetBlob(ctx context.Context, sha string) ([]byte, error)
	ParseEvents(data []byte) ([]store.Event, error)
}

// Backend is a store under test plus a raw read-write handle to its
// database. The handle is for checks that are about storage itself: that
// the triggers reject UPDATE and DELETE, that FTS rows disappear, and to seed
// derived rows the projector (M6) will write later.
type Backend struct {
	Store Store
	DB    *sql.DB
	// Tools runs the four memory tools over Store (SPEC §6).
	Tools Caller
	// Close shuts the store down, so the errors area can check `unavailable`.
	Close func() error
	// Project runs the deterministic projector once, until it has caught up
	// with the log (SPEC §9). The staleness area needs it.
	Project func(ctx context.Context) error
}

// Caller runs one memory tool call and returns its JSON result;
// *tools.Tools implements it.
type Caller interface {
	Call(ctx context.Context, name string, input json.RawMessage, budget tools.Budget) json.RawMessage
}

// Run runs every conformance area implemented so far. newBackend must return a fresh, empty
// store for each call.
func Run(t *testing.T, newBackend func(t *testing.T) Backend) {
	t.Run("event_schema", func(t *testing.T) { testEventSchema(t, newBackend) })
	t.Run("immutability", func(t *testing.T) { testImmutability(t, newBackend(t)) })
	t.Run("ordering", func(t *testing.T) { testOrdering(t, newBackend) })
	t.Run("idempotency", func(t *testing.T) { testIdempotency(t, newBackend(t)) })
	t.Run("truncation", func(t *testing.T) { testTruncation(t, newBackend(t)) })
	t.Run("redaction", func(t *testing.T) { testRedaction(t, newBackend) })
	t.Run("search", func(t *testing.T) { testSearch(t, newBackend(t)) })
	t.Run("read", func(t *testing.T) { testRead(t, newBackend(t)) })
	t.Run("query_safety", func(t *testing.T) { testQuerySafety(t, newBackend(t)) })
	t.Run("views", func(t *testing.T) { testViews(t, newBackend(t)) })
	t.Run("errors", func(t *testing.T) { testErrors(t, newBackend) })
	t.Run("staleness", func(t *testing.T) { testStaleness(t, newBackend) })
}
