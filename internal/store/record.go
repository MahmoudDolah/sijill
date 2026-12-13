package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
)

// ChainUpdate replaces a session's hash chain from position From+1 onward
// with Hashes, as SaveChain does (SPEC §8.1.2).
type ChainUpdate struct {
	SessionID string
	From      int
	Hashes    []string
}

// Record writes one proxy turn in one transaction: its events in order,
// with parents resolved as AppendLinked does, and its session chain
// updates (SPEC §8.1.3, §4.1 S3). Either all of it is stored or none of
// it, so the chain never claims messages that were not written, and a
// crash never leaves events whose chain is missing (which would make the
// next request record them again).
func (s *Store) Record(ctx context.Context, events []LinkedEvent, chains []ChainUpdate) ([]AppendResult, error) {
	return s.write(ctx, events, chains)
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
