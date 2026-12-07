// Package store is the reference SQLite event store (SPEC §3, §4, §7, §11.2).
package store

import (
	"encoding/json"
	"errors"
	"fmt"
)

// Event is one entry in the log, in its canonical JSON form
// (spec/schemas/event.schema.json). Fields marked store-assigned are ignored
// by Append and always set when an event is read back.
type Event struct {
	EventID          string          `json:"event_id,omitempty"` // store-assigned
	SessionID        string          `json:"session_id"`
	Seq              int64           `json:"seq,omitempty"` // store-assigned
	TS               string          `json:"ts"`
	IngestedAt       string          `json:"ingested_at,omitempty"` // store-assigned
	Actor            string          `json:"actor"`
	Kind             string          `json:"kind"`
	Name             string          `json:"name,omitempty"`
	Content          *string         `json:"content,omitempty"`           // nil is JSON null / absent
	ContentTruncated bool            `json:"content_truncated,omitempty"` // store-assigned
	BlobSHA256       string          `json:"blob_sha256,omitempty"`       // store-assigned
	Payload          json.RawMessage `json:"payload,omitempty"`           // kept as raw JSON so unknown fields and number precision survive
	ParentID         string          `json:"parent_id,omitempty"`
	Source           Source          `json:"source"`
	Attrs            map[string]any  `json:"attrs,omitempty"`
	Internal         bool            `json:"internal,omitempty"`
	Redacted         bool            `json:"redacted,omitempty"`       // store-assigned
	SchemaVersion    string          `json:"schema_version,omitempty"` // store-assigned
}

// Source says where an event came from. Ref is the idempotency key (§7.3).
type Source struct {
	Adapter string `json:"adapter"`
	Client  string `json:"client,omitempty"`
	Model   string `json:"model,omitempty"`
	Ref     string `json:"ref,omitempty"`
}

// AppendResult reports what Append did with one event, in input order.
type AppendResult struct {
	EventID   string `json:"event_id"`
	SessionID string `json:"session_id"`
	Seq       int64  `json:"seq"`
	Duplicate bool   `json:"duplicate"`
}

// Sentinel errors. Callers test them with errors.Is; the tool boundary maps
// them to SPEC §6.6 codes.
var (
	ErrInvalidArgument = errors.New("invalid argument")
	ErrNotFound        = errors.New("not found")
)

// ValidationError says which event in a batch was rejected and why.
type ValidationError struct {
	Index int // position in the batch
	Err   error
}

func (e *ValidationError) Error() string {
	return fmt.Sprintf("event %d: %v", e.Index, e.Err)
}

// Unwrap exposes the cause to errors.Is/As.
func (e *ValidationError) Unwrap() error { return e.Err }

// Is makes errors.Is(err, ErrInvalidArgument) true for every ValidationError
// without wrapping the cause in a second error.
func (e *ValidationError) Is(target error) bool { return target == ErrInvalidArgument }

const (
	// SchemaVersion is the event schema version this store writes (§3.1).
	SchemaVersion = "0.1"
	// AdminSession receives redaction events (§11.2).
	AdminSession = "sijill:admin"
)
