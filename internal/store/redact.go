package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
)

// RedactTarget selects events to redact (SPEC §11.2). Set fields combine
// with AND; at least one is required. Before and After are RFC 3339 times
// compared with ts (when the event happened): ts < Before, ts >= After.
type RedactTarget struct {
	EventIDs  []string `json:"event_ids,omitempty"`
	SessionID string   `json:"session_id,omitempty"`
	Before    string   `json:"before,omitempty"`
	After     string   `json:"after,omitempty"`
}

// RedactRequest is a redaction with its audit details.
type RedactRequest struct {
	Target RedactTarget
	Reason string
	// Adapter is recorded as the redaction event's source.adapter, e.g. "cli"
	// or "admin-api". Defaults to "admin".
	Adapter string
}

// RedactResult reports a redaction. RedactionEventID is empty when nothing
// matched, in which case nothing was written.
type RedactResult struct {
	RedactionEventID string   `json:"redaction_event_id,omitempty"`
	EventIDs         []string `json:"event_ids"`
}

// Redact clears the content of the target events in one transaction: it
// appends a redaction event to the admin session, sets redacted=1 and clears
// content, payload, attrs and blob_sha256 (the one UPDATE the triggers
// allow), removes FTS entries (by trigger) and orphaned blobs, deletes cached
// model outputs that used the events, and invalidates derived rows.
// Redaction events and already-redacted events are never targets. Unknown
// event ids or an unknown session return ErrNotFound and change nothing.
func (s *Store) Redact(ctx context.Context, req RedactRequest) (RedactResult, error) {
	t := req.Target
	if len(t.EventIDs) == 0 && t.SessionID == "" && t.Before == "" && t.After == "" {
		return RedactResult{}, fmt.Errorf("redact: no target given: %w", ErrInvalidArgument)
	}
	var err error
	if t.Before != "" {
		if t.Before, err = normalizeTS(t.Before); err != nil {
			return RedactResult{}, fmt.Errorf("redact before: %w", err)
		}
	}
	if t.After != "" {
		if t.After, err = normalizeTS(t.After); err != nil {
			return RedactResult{}, fmt.Errorf("redact after: %w", err)
		}
	}
	if t.Before != "" && t.After != "" && t.After >= t.Before {
		return RedactResult{}, fmt.Errorf("redact: after must be earlier than before: %w", ErrInvalidArgument)
	}
	if req.Adapter == "" {
		req.Adapter = "admin"
	}

	tx, err := s.writer.BeginTx(ctx, nil)
	if err != nil {
		return RedactResult{}, fmt.Errorf("redact: begin: %w", err)
	}
	defer func() { _ = tx.Rollback() }()

	if err := checkTargetsExist(ctx, tx, t); err != nil {
		return RedactResult{}, err
	}
	targets, err := selectTargets(ctx, tx, t)
	if err != nil {
		return RedactResult{}, err
	}
	res := RedactResult{EventIDs: make([]string, 0, len(targets))}
	if len(targets) == 0 {
		return res, nil
	}

	redaction, err := s.redactionRow(t, req, len(targets))
	if err != nil {
		return RedactResult{}, err
	}
	ar, err := s.insert(ctx, tx, &redaction)
	if err != nil {
		return RedactResult{}, fmt.Errorf("redact: append redaction event: %w", err)
	}
	res.RedactionEventID = ar.EventID

	for _, tg := range targets {
		if err := clearEvent(ctx, tx, tg); err != nil {
			return RedactResult{}, err
		}
		res.EventIDs = append(res.EventIDs, tg.eventID)
	}
	if err := tx.Commit(); err != nil {
		return RedactResult{}, fmt.Errorf("redact: commit: %w", err)
	}
	s.log.InfoContext(ctx, "redacted events", "count", len(res.EventIDs), "redaction_event_id", res.RedactionEventID)
	return res, nil
}

type target struct {
	id      int64
	eventID string
	blobSHA sql.NullString
}

func checkTargetsExist(ctx context.Context, tx *sql.Tx, t RedactTarget) error {
	for _, id := range t.EventIDs {
		var one int
		if err := tx.QueryRowContext(ctx, `SELECT 1 FROM events WHERE event_id = ?`, id).Scan(&one); err != nil {
			if errors.Is(err, sql.ErrNoRows) {
				return fmt.Errorf("event %s: %w", id, ErrNotFound)
			}
			return fmt.Errorf("redact: %w", err)
		}
	}
	if t.SessionID != "" {
		var one int
		if err := tx.QueryRowContext(ctx, `SELECT 1 FROM sessions WHERE session_id = ?`, t.SessionID).Scan(&one); err != nil {
			if errors.Is(err, sql.ErrNoRows) {
				return fmt.Errorf("session %s: %w", t.SessionID, ErrNotFound)
			}
			return fmt.Errorf("redact: %w", err)
		}
	}
	return nil
}

func selectTargets(ctx context.Context, tx *sql.Tx, t RedactTarget) ([]target, error) {
	where := []string{"redacted = 0", "kind <> 'redaction'"}
	var args []any
	if len(t.EventIDs) > 0 {
		// One "?" per id: database/sql has no array binding.
		where = append(where, "event_id IN (?"+strings.Repeat(", ?", len(t.EventIDs)-1)+")")
		for _, id := range t.EventIDs {
			args = append(args, id)
		}
	}
	if t.SessionID != "" {
		where = append(where, "session_id = ?")
		args = append(args, t.SessionID)
	}
	if t.Before != "" {
		where = append(where, "ts < ?")
		args = append(args, t.Before)
	}
	if t.After != "" {
		where = append(where, "ts >= ?")
		args = append(args, t.After)
	}
	rows, err := tx.QueryContext(ctx,
		`SELECT id, event_id, blob_sha256 FROM events WHERE `+strings.Join(where, " AND ")+` ORDER BY id`, args...)
	if err != nil {
		return nil, fmt.Errorf("redact: select targets: %w", err)
	}
	defer rows.Close()
	var out []target
	for rows.Next() {
		var tg target
		if err := rows.Scan(&tg.id, &tg.eventID, &tg.blobSHA); err != nil {
			return nil, err
		}
		out = append(out, tg)
	}
	return out, rows.Err()
}

// redactionRow builds the redaction event. It records the selector and the
// reason, never any redacted content (§11.2).
func (s *Store) redactionRow(t RedactTarget, req RedactRequest, count int) (row, error) {
	payload := map[string]any{"target": t, "redacted_count": count}
	if req.Reason != "" {
		payload["reason"] = req.Reason
	}
	b, err := json.Marshal(payload)
	if err != nil {
		return row{}, err
	}
	ts, err := formatTS(s.now())
	if err != nil {
		return row{}, err
	}
	p := string(b)
	return row{sessionID: AdminSession, ts: ts, actor: "harness", kind: "redaction", payload: &p, adapter: req.Adapter}, nil
}

// clearEvent redacts one event and everything derived from it.
func clearEvent(ctx context.Context, tx *sql.Tx, tg target) error {
	steps := []struct {
		what string
		sql  string
		args []any
	}{
		{"clear event", `UPDATE events SET redacted = 1, content = NULL, payload = NULL, attrs = NULL, blob_sha256 = NULL
			WHERE id = ?`, []any{tg.id}},
		{"delete orphaned blob", `DELETE FROM blobs WHERE sha256 = ? AND NOT EXISTS (SELECT 1 FROM events WHERE blob_sha256 = ?)`,
			[]any{tg.blobSHA, tg.blobSHA}},
		// ON DELETE CASCADE removes the matching llm_cache_sources rows.
		{"delete cached model outputs", `DELETE FROM llm_cache WHERE input_hash IN
			(SELECT input_hash FROM llm_cache_sources WHERE event_id = ?)`, []any{tg.eventID}},
		{"invalidate facts", `UPDATE l0_facts SET stale = 1, value = '' WHERE (generation, key) IN
			(SELECT generation, derived_key FROM provenance WHERE projection = 'l0_facts' AND event_id = ?)`, []any{tg.eventID}},
		{"invalidate summaries", `UPDATE l1_session_summaries SET stale = 1, title = NULL, summary = NULL, topics = NULL
			WHERE (generation, session_id) IN
			(SELECT generation, derived_key FROM provenance WHERE projection = 'l1_session_summaries' AND event_id = ?)`,
			[]any{tg.eventID}},
		{"invalidate titles", `UPDATE l1_session_titles SET stale = 1, title = NULL
			WHERE (generation, session_id) IN
			(SELECT generation, derived_key FROM provenance WHERE projection = 'l1_session_titles' AND event_id = ?)`,
			[]any{tg.eventID}},
		{"delete entities", `DELETE FROM l1_entities WHERE event_id = ?`, []any{tg.eventID}},
		{"delete entity provenance", `DELETE FROM provenance WHERE projection = 'l1_entities' AND event_id = ?`, []any{tg.eventID}},
	}
	for _, st := range steps {
		if st.what == "delete orphaned blob" && !tg.blobSHA.Valid {
			continue
		}
		if _, err := tx.ExecContext(ctx, st.sql, st.args...); err != nil {
			return fmt.Errorf("redact %s: %s: %w", tg.eventID, st.what, err)
		}
	}
	return nil
}
