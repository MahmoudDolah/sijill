package store

import (
	"bytes"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"strings"
)

// row is an event ready to insert: validated, normalized, scrubbed and
// truncated. Empty strings become SQL NULL through nullString.
type row struct {
	sessionID, ts, actor, kind, name string
	content                          *string
	truncated                        bool
	blobSHA                          string
	blob                             []byte
	payload                          *string
	parentID                         string
	adapter, client, model, ref      string
	attrs                            *string
	internal                         bool
}

// Append validates and writes a batch of events in one transaction (SPEC
// §7.1–7.3, §4.1 S3). The batch is all-or-nothing: if any event is invalid,
// nothing is written and the error is a *ValidationError. Events whose
// source.ref already exists, in the store or earlier in the batch, are not
// written again; their result carries the original ids and Duplicate=true.
func (s *Store) Append(ctx context.Context, events []Event) ([]AppendResult, error) {
	linked := make([]LinkedEvent, len(events))
	for i := range events {
		linked[i] = LinkedEvent{Event: events[i]}
	}
	return s.write(ctx, linked, nil)
}

// LinkedEvent is an event plus the tool_call_id of the call it answers.
// When ParentID is empty, the write resolves that id to the call's
// event_id, looking first at calls earlier in the same batch, then at the
// store (the latest tool_call of the session with that tool_call_id).
type LinkedEvent struct {
	Event
	ParentToolCallID string
}

// AppendLinked is Append for a batch whose tool results may answer calls
// in the same batch, which have no event id yet: their parents are
// resolved inside the transaction. Importers use it to write many records
// per transaction.
func (s *Store) AppendLinked(ctx context.Context, events []LinkedEvent) ([]AppendResult, error) {
	return s.write(ctx, events, nil)
}

// write is Append, AppendLinked and Record: it validates every event, then
// in one transaction resolves parents, skips source.ref duplicates, inserts
// the rest and applies the chain updates.
func (s *Store) write(ctx context.Context, events []LinkedEvent, chains []ChainUpdate) ([]AppendResult, error) {
	rows := make([]row, len(events))
	for i := range events {
		r, err := s.prepare(events[i].Event)
		if err != nil {
			return nil, &ValidationError{Index: i, Err: err}
		}
		rows[i] = r
	}
	if len(rows) == 0 && len(chains) == 0 {
		return nil, nil
	}

	tx, err := s.writer.BeginTx(ctx, nil)
	if err != nil {
		return nil, fmt.Errorf("append: begin: %w", err)
	}
	defer func() { _ = tx.Rollback() }() // no-op after Commit

	type call struct{ eventID, name string }
	calls := map[string]call{}            // session + "\x00" + tool_call_id -> a call earlier in this batch
	seen := make(map[string]AppendResult) // source.ref -> result, for duplicates inside the batch
	results := make([]AppendResult, len(rows))
	for i := range rows {
		r := &rows[i]
		if id := events[i].ParentToolCallID; id != "" && r.parentID == "" {
			c, ok := calls[r.sessionID+"\x00"+id]
			if !ok {
				if c.eventID, c.name, err = findToolCallTx(ctx, tx, r.sessionID, id); err != nil {
					return nil, err
				}
			}
			r.parentID = c.eventID // "" when the call was never written
			if r.name == "" {
				r.name = c.name
			}
		}
		res, err := s.writeRow(ctx, tx, r, seen)
		if err != nil {
			return nil, fmt.Errorf("append event %d: %w", i, err)
		}
		results[i] = res
		if r.kind == "tool_call" {
			if id := payloadToolCallID(events[i].Payload); id != "" {
				calls[r.sessionID+"\x00"+id] = call{res.EventID, r.name} // a duplicate maps to the original
			}
		}
	}
	for _, c := range chains {
		if err := saveChainTx(ctx, tx, c.SessionID, c.From, c.Hashes); err != nil {
			return nil, err
		}
	}
	if err := tx.Commit(); err != nil {
		return nil, fmt.Errorf("append: commit: %w", err)
	}
	return results, nil
}

// writeRow inserts one row unless its source.ref is already stored or
// earlier in the batch (seen), in which case it returns the original.
func (s *Store) writeRow(ctx context.Context, tx *sql.Tx, r *row, seen map[string]AppendResult) (AppendResult, error) {
	if r.ref != "" {
		if prev, ok := seen[r.ref]; ok {
			prev.Duplicate = true
			return prev, nil
		}
		prev, found, err := existingByRef(ctx, tx, r.ref)
		if err != nil {
			return AppendResult{}, err
		}
		if found {
			seen[r.ref] = prev
			return prev, nil
		}
	}
	res, err := s.insert(ctx, tx, r)
	if err != nil {
		return AppendResult{}, err
	}
	if r.ref != "" {
		seen[r.ref] = res
	}
	return res, nil
}

// prepare turns an ingested event into a row. ev is a copy (passed by value),
// so clearing its store-assigned fields does not touch the caller's event.
func (s *Store) prepare(ev Event) (row, error) {
	ev.EventID, ev.Seq, ev.IngestedAt = "", 0, ""
	ev.ContentTruncated, ev.BlobSHA256, ev.Redacted, ev.SchemaVersion = false, "", false, ""

	if ev.Kind == "redaction" {
		return row{}, fmt.Errorf("kind redaction is written only by the redaction operation (SPEC §7.2): %w", ErrInvalidArgument)
	}
	if err := s.validator.validateEvent(&ev); err != nil {
		return row{}, err
	}
	ts, err := normalizeTS(ev.TS)
	if err != nil {
		return row{}, err
	}

	r := row{
		sessionID: ev.SessionID, ts: ts, actor: ev.Actor, kind: ev.Kind, name: ev.Name,
		parentID: ev.ParentID, internal: ev.Internal,
		adapter: ev.Source.Adapter, client: ev.Source.Client, model: ev.Source.Model, ref: ev.Source.Ref,
	}

	if ev.Content != nil {
		c, _ := s.scrubber.String(strings.ToValidUTF8(*ev.Content, "�"))
		indexed, cut := truncateContent(c)
		if cut {
			sum := sha256.Sum256([]byte(c))
			r.blobSHA, r.blob, r.truncated = hex.EncodeToString(sum[:]), []byte(c), true
		}
		r.content = &indexed
	}
	if r.payload, err = s.scrubJSON(ev.Payload); err != nil {
		return row{}, err
	}
	if ev.Attrs != nil {
		// Scrub a copy, so the caller's map stays as it was, and as a whole,
		// so each value is scrubbed with its key.
		attrs, _ := s.scrubber.Value(maps.Clone(ev.Attrs))
		b, err := json.Marshal(attrs)
		if err != nil {
			return row{}, fmt.Errorf("attrs: %w", ErrInvalidArgument)
		}
		a := string(b)
		r.attrs = &a
	}
	return r, nil
}

// scrubJSON scrubs every string in a raw JSON value. It returns nil for an
// absent or null value.
func (s *Store) scrubJSON(raw json.RawMessage) (*string, error) {
	if len(raw) == 0 || bytes.Equal(bytes.TrimSpace(raw), []byte("null")) {
		return nil, nil
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber() // keep numbers as their original text instead of float64
	var v any
	if err := dec.Decode(&v); err != nil {
		return nil, fmt.Errorf("payload: %w", ErrInvalidArgument)
	}
	v, n := s.scrubber.Value(v)
	var out []byte
	if n == 0 {
		var buf bytes.Buffer
		if err := json.Compact(&buf, raw); err != nil {
			return nil, fmt.Errorf("payload: %w", ErrInvalidArgument)
		}
		out = buf.Bytes()
	} else {
		var err error
		if out, err = json.Marshal(v); err != nil {
			return nil, fmt.Errorf("payload: %w", ErrInvalidArgument)
		}
	}
	str := string(out)
	return &str, nil
}

func existingByRef(ctx context.Context, tx *sql.Tx, ref string) (AppendResult, bool, error) {
	var res AppendResult
	err := tx.QueryRowContext(ctx, `SELECT event_id, session_id, seq FROM events WHERE source_ref = ?`, ref).
		Scan(&res.EventID, &res.SessionID, &res.Seq)
	if errors.Is(err, sql.ErrNoRows) {
		return AppendResult{}, false, nil
	}
	if err != nil {
		return AppendResult{}, false, fmt.Errorf("look up source.ref: %w", err)
	}
	res.Duplicate = true
	return res, true, nil
}

// insert assigns event_id, seq and ingested_at and writes the row, its blob
// and (through triggers) its FTS row and sessions projection. It must run in
// the caller's write transaction so seq = max(seq)+1 is race-free (§3.3).
func (s *Store) insert(ctx context.Context, tx *sql.Tx, r *row) (AppendResult, error) {
	id, err := s.ids.next()
	if err != nil {
		return AppendResult{}, err
	}
	ingested, err := formatTS(s.now())
	if err != nil {
		return AppendResult{}, err
	}
	var seq int64
	if err := tx.QueryRowContext(ctx,
		`SELECT coalesce(max(seq), 0) + 1 FROM events WHERE session_id = ?`, r.sessionID).Scan(&seq); err != nil {
		return AppendResult{}, fmt.Errorf("assign seq: %w", err)
	}
	if r.blob != nil {
		if _, err := tx.ExecContext(ctx,
			`INSERT INTO blobs (sha256, bytes, data) VALUES (?, ?, ?) ON CONFLICT (sha256) DO NOTHING`,
			r.blobSHA, len(r.blob), r.blob); err != nil {
			return AppendResult{}, fmt.Errorf("write blob: %w", err)
		}
	}
	_, err = tx.ExecContext(ctx, `INSERT INTO events (
		event_id, session_id, seq, ts, ingested_at, actor, kind, name, content, content_truncated,
		blob_sha256, payload, parent_id, source_adapter, source_client, source_model, source_ref,
		attrs, internal, schema_version)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		id, r.sessionID, seq, r.ts, ingested, r.actor, r.kind, nullString(r.name), r.content, r.truncated,
		nullString(r.blobSHA), r.payload, nullString(r.parentID), r.adapter, nullString(r.client),
		nullString(r.model), nullString(r.ref), r.attrs, r.internal, SchemaVersion)
	if err != nil {
		return AppendResult{}, fmt.Errorf("insert: %w", err)
	}
	return AppendResult{EventID: id, SessionID: r.sessionID, Seq: seq}, nil
}

// nullString maps "" to SQL NULL.
func nullString(s string) sql.NullString {
	return sql.NullString{String: s, Valid: s != ""}
}
