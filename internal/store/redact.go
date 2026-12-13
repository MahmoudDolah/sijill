package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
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
	// DryRun selects the targets and reports them without changing anything.
	DryRun bool
}

// RedactResult reports a redaction. RedactionEventID is empty when nothing
// matched or on a dry run, in which case nothing was written.
type RedactResult struct {
	RedactionEventID string   `json:"redaction_event_id,omitempty"`
	EventIDs         []string `json:"event_ids"`
	SessionIDs       []string `json:"session_ids"` // the distinct sessions of EventIDs, sorted
	DryRun           bool     `json:"dry_run,omitempty"`
}

// Redact clears the content of the target events in one transaction: it
// appends a redaction event to the admin session, sets redacted=1 and clears
// content, payload, attrs and blob_sha256 (the one UPDATE the triggers
// allow), removes FTS entries (by trigger; FTS5 secure-delete drops the
// tokens at once) and orphaned blobs, deletes cached model outputs that used
// the events, recomputes sessions.project where a session_start was
// redacted, and invalidates derived rows. After the commit it checkpoints
// the WAL, so the old pages leave the WAL file too.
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
	res := RedactResult{EventIDs: make([]string, 0, len(targets)), SessionIDs: []string{}, DryRun: req.DryRun}
	sessions := map[string]bool{}
	for _, tg := range targets {
		res.EventIDs = append(res.EventIDs, tg.eventID)
		sessions[tg.sessionID] = true
	}
	res.SessionIDs = slices.Sorted(maps.Keys(sessions)) // maps.Keys yields an iterator; Sorted collects it
	if len(targets) == 0 || req.DryRun {
		return res, nil // the deferred Rollback ends the transaction without writing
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

	projects := map[string]bool{} // sessions whose project came from a redacted session_start
	for _, tg := range targets {
		if err := clearEvent(ctx, tx, tg); err != nil {
			return RedactResult{}, err
		}
		if tg.kind == "session_start" {
			projects[tg.sessionID] = true
		}
	}
	for session := range projects {
		if err := recomputeProject(ctx, tx, session); err != nil {
			return RedactResult{}, err
		}
	}
	if err := tx.Commit(); err != nil {
		return RedactResult{}, fmt.Errorf("redact: commit: %w", err)
	}
	s.log.InfoContext(ctx, "redacted events", "count", len(res.EventIDs), "redaction_event_id", res.RedactionEventID)
	s.checkpoint(ctx)
	return res, nil
}

// recomputeProject sets a session's project as the sessions_ai trigger
// would from its remaining events: the first unredacted session_start that
// names one, or NULL. sessions.project is copied from a payload that
// redaction clears, so it must not outlive it (§11.2).
func recomputeProject(ctx context.Context, tx *sql.Tx, session string) error {
	_, err := tx.ExecContext(ctx, `UPDATE sessions SET project = (
			SELECT json_extract(payload, '$.project') FROM events
			WHERE session_id = ?1 AND kind = 'session_start' AND redacted = 0
			  AND json_extract(payload, '$.project') IS NOT NULL
			ORDER BY id LIMIT 1)
		WHERE session_id = ?1`, session)
	if err != nil {
		return fmt.Errorf("redact: recompute project of %s: %w", session, err)
	}
	return nil
}

// checkpoint copies the WAL into the database and truncates it, so pages
// holding redacted content do not linger in the WAL file. It is best effort:
// a reader holding an old snapshot keeps the WAL from being truncated, and
// the next checkpoint finishes the job.
func (s *Store) checkpoint(ctx context.Context) {
	var busy, logFrames, done int
	err := s.writer.QueryRowContext(ctx, `PRAGMA wal_checkpoint(TRUNCATE)`).Scan(&busy, &logFrames, &done)
	switch {
	case err != nil:
		s.log.WarnContext(ctx, "checkpoint after redaction failed", "err", err)
	case busy != 0:
		s.log.WarnContext(ctx, "checkpoint after redaction was blocked by a reader; the WAL is truncated at a later checkpoint")
	}
}

// Vacuum rebuilds the database file, so pages freed by redaction leave it
// and the file shrinks (§11.2: SHOULD after large redactions). It needs
// free disk space about the size of the store and blocks writers while it
// runs.
func (s *Store) Vacuum(ctx context.Context) error {
	if _, err := s.writer.ExecContext(ctx, `VACUUM`); err != nil {
		return fmt.Errorf("vacuum: %w", err)
	}
	return nil
}

type target struct {
	id                       int64
	eventID, sessionID, kind string
	blobSHA                  sql.NullString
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
		`SELECT id, event_id, session_id, kind, blob_sha256 FROM events WHERE `+strings.Join(where, " AND ")+` ORDER BY id`, args...)
	if err != nil {
		return nil, fmt.Errorf("redact: select targets: %w", err)
	}
	defer rows.Close()
	var out []target
	for rows.Next() {
		var tg target
		if err := rows.Scan(&tg.id, &tg.eventID, &tg.sessionID, &tg.kind, &tg.blobSHA); err != nil {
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
	// The reason is the operator's free text: scrub it like any write (§11.1).
	p, err := s.scrubJSON(b)
	if err != nil {
		return row{}, err
	}
	ts, err := formatTS(s.now())
	if err != nil {
		return row{}, err
	}
	return row{sessionID: AdminSession, ts: ts, actor: "harness", kind: "redaction", payload: p, adapter: req.Adapter}, nil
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
