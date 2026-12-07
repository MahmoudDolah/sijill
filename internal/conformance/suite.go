// Package conformance is the Sijill store conformance suite (SPEC §13). Run
// it from a test with a Backend constructor; sqlite_test.go runs it against
// the reference store. M1 covers event schema, immutability, ordering,
// idempotency, truncation and redaction.
package conformance

import (
	"context"
	"database/sql"
	"testing"

	"github.com/MahmoudDolah/sijill/internal/store"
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
}

// Run runs every M1 conformance area. newBackend must return a fresh, empty
// store for each call.
func Run(t *testing.T, newBackend func(t *testing.T) Backend) {
	t.Run("event_schema", func(t *testing.T) { testEventSchema(t, newBackend) })
	t.Run("immutability", func(t *testing.T) { testImmutability(t, newBackend(t)) })
	t.Run("ordering", func(t *testing.T) { testOrdering(t, newBackend) })
	t.Run("idempotency", func(t *testing.T) { testIdempotency(t, newBackend(t)) })
	t.Run("truncation", func(t *testing.T) { testTruncation(t, newBackend(t)) })
	t.Run("redaction", func(t *testing.T) { testRedaction(t, newBackend) })
}
