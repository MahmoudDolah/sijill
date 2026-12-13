package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
)

// RecordEvent is an event the proxy records, plus the tool_call_id of the
// call it answers. Record resolves that id to the call's event_id, which
// becomes ParentID, looking first at calls earlier in the same batch.
type RecordEvent struct {
	Event
	ParentToolCallID string
}

// ChainUpdate replaces a session's hash chain from position From+1 onward
// with Hashes, as SaveChain does (SPEC §8.1.2).
type ChainUpdate struct {
	SessionID string
	From      int
	Hashes    []string
}

// Record writes one proxy turn in one transaction: its events in order and
// its session chain updates (SPEC §8.1.3, §4.1 S3). Either all of it is
// stored or none of it, so the chain never claims messages that were not
// written, and a crash never leaves events whose chain is missing (which
// would make the next request record them again). Unlike Append it does not
// deduplicate on source.ref: proxy events have none.
func (s *Store) Record(ctx context.Context, events []RecordEvent, chains []ChainUpdate) ([]AppendResult, error) {
	rows := make([]row, len(events))
	for i := range events {
		r, err := s.prepare(events[i].Event)
		if err != nil {
			return nil, &ValidationError{Index: i, Err: err}
		}
		rows[i] = r
	}
	tx, err := s.writer.BeginTx(ctx, nil)
	if err != nil {
		return nil, fmt.Errorf("record: begin: %w", err)
	}
	defer func() { _ = tx.Rollback() }() // no-op after Commit

	type call struct{ eventID, name string }
	calls := map[string]call{} // session + "\x00" + tool_call_id -> the call written earlier in this batch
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
			r.parentID = c.eventID // "" when the call was never recorded
			if r.name == "" {
				r.name = c.name
			}
		}
		res, err := s.insert(ctx, tx, r)
		if err != nil {
			return nil, fmt.Errorf("record event %d: %w", i, err)
		}
		results[i] = res
		if r.kind == "tool_call" {
			if id := payloadToolCallID(events[i].Payload); id != "" {
				calls[r.sessionID+"\x00"+id] = call{res.EventID, r.name}
			}
		}
	}
	for _, c := range chains {
		if err := saveChainTx(ctx, tx, c.SessionID, c.From, c.Hashes); err != nil {
			return nil, err
		}
	}
	if err := tx.Commit(); err != nil {
		return nil, fmt.Errorf("record: commit: %w", err)
	}
	return results, nil
}

// findToolCallTx is FindToolCall inside a write transaction, so it sees
// calls the same transaction wrote. A missing call is not an error.
func findToolCallTx(ctx context.Context, tx *sql.Tx, sessionID, toolCallID string) (eventID, name string, err error) {
	var n sql.NullString
	err = tx.QueryRowContext(ctx, `SELECT event_id, name FROM events
		WHERE session_id = ? AND json_extract(payload, '$.tool_call_id') = ? AND kind = 'tool_call'
		ORDER BY seq DESC LIMIT 1`, sessionID, toolCallID).Scan(&eventID, &n)
	if errors.Is(err, sql.ErrNoRows) {
		return "", "", nil
	}
	if err != nil {
		return "", "", fmt.Errorf("record: find tool call: %w", err)
	}
	return eventID, n.String, nil
}

func payloadToolCallID(raw json.RawMessage) string {
	var p struct {
		ToolCallID string `json:"tool_call_id"`
	}
	_ = json.Unmarshal(raw, &p)
	return p.ToolCallID
}
