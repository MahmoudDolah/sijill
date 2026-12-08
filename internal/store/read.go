package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
)

// eventColumns is the column list scanEvent expects, for queries on events e.
const eventColumns = `e.event_id, e.session_id, e.seq, e.ts, e.ingested_at, e.actor, e.kind, e.name,
	e.content, e.content_truncated, e.blob_sha256, e.payload, e.parent_id, e.source_adapter, e.source_client,
	e.source_model, e.source_ref, e.attrs, e.internal, e.redacted, e.schema_version`

// rowScanner is satisfied by *sql.Row and *sql.Rows.
type rowScanner interface{ Scan(dest ...any) error }

func scanEvent(r rowScanner) (Event, error) {
	var (
		ev                                   Event
		name, content, blob, payload, parent sql.NullString
		client, model, ref, attrs            sql.NullString
	)
	if err := r.Scan(
		&ev.EventID, &ev.SessionID, &ev.Seq, &ev.TS, &ev.IngestedAt, &ev.Actor, &ev.Kind, &name,
		&content, &ev.ContentTruncated, &blob, &payload, &parent, &ev.Source.Adapter, &client, &model,
		&ref, &attrs, &ev.Internal, &ev.Redacted, &ev.SchemaVersion); err != nil {
		return Event{}, err
	}
	ev.Name, ev.BlobSHA256, ev.ParentID = name.String, blob.String, parent.String
	ev.Source.Client, ev.Source.Model, ev.Source.Ref = client.String, model.String, ref.String
	if content.Valid {
		ev.Content = &content.String
	}
	if payload.Valid {
		ev.Payload = json.RawMessage(payload.String)
	}
	if attrs.Valid {
		if err := json.Unmarshal([]byte(attrs.String), &ev.Attrs); err != nil {
			return Event{}, fmt.Errorf("decode attrs of %s: %w", ev.EventID, err)
		}
	}
	return ev, nil
}

func (s *Store) queryEvents(ctx context.Context, query string, args ...any) ([]Event, error) {
	rows, err := s.reader.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	evs := []Event{}
	for rows.Next() {
		ev, err := scanEvent(rows)
		if err != nil {
			return nil, err
		}
		evs = append(evs, ev)
	}
	return evs, rows.Err()
}

// GetEvent returns one event by id, as stored (indexed content, not the blob).
func (s *Store) GetEvent(ctx context.Context, eventID string) (Event, error) {
	ev, err := scanEvent(s.reader.QueryRowContext(ctx, `SELECT `+eventColumns+` FROM events e WHERE e.event_id = ?`, eventID))
	if errors.Is(err, sql.ErrNoRows) {
		return Event{}, fmt.Errorf("event %s: %w", eventID, ErrNotFound)
	}
	if err != nil {
		return Event{}, fmt.Errorf("get event: %w", err)
	}
	return ev, nil
}

// GetBlob returns the full content stored under a SHA-256 key (SPEC §3.4).
func (s *Store) GetBlob(ctx context.Context, sha string) ([]byte, error) {
	var data []byte
	err := s.reader.QueryRowContext(ctx, `SELECT data FROM blobs WHERE sha256 = ?`, sha).Scan(&data)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, fmt.Errorf("blob %s: %w", sha, ErrNotFound)
	}
	if err != nil {
		return nil, fmt.Errorf("get blob: %w", err)
	}
	return data, nil
}

// GetEvents returns the events with the given ids in request order, internal
// ones included, with duplicates dropped. Ids that match nothing are
// returned in missing (SPEC §6.4).
func (s *Store) GetEvents(ctx context.Context, ids []string) (evs []Event, missing []string, err error) {
	if len(ids) == 0 {
		return []Event{}, nil, nil
	}
	found, err := s.queryEvents(ctx, `SELECT `+eventColumns+` FROM events e WHERE e.event_id IN (?`+
		strings.Repeat(",?", len(ids)-1)+`)`, anySlice(ids)...)
	if err != nil {
		return nil, nil, fmt.Errorf("get events: %w", err)
	}
	byID := make(map[string]Event, len(found))
	for _, ev := range found {
		byID[ev.EventID] = ev
	}
	seen := make(map[string]bool, len(ids))
	evs = []Event{}
	for _, id := range ids {
		if seen[id] {
			continue
		}
		seen[id] = true
		if ev, ok := byID[id]; ok {
			evs = append(evs, ev)
		} else {
			missing = append(missing, id)
		}
	}
	return evs, missing, nil
}

func anySlice[T any](xs []T) []any { // [T any] makes this generic: one function for any element type
	out := make([]any, len(xs))
	for i, x := range xs {
		out[i] = x
	}
	return out
}

// Window is a run of public events from one session.
type Window struct {
	Events     []Event
	MoreBefore bool
	MoreAfter  bool
}

// ReadWindow returns up to before public events, the center and up to after
// public events of a session. Without aroundID, it returns the session's
// last before+1+after public events. Internal events are skipped (SPEC §6.4).
func (s *Store) ReadWindow(ctx context.Context, sessionID, aroundID string, before, after int) (Window, error) {
	if err := s.sessionExists(ctx, sessionID); err != nil {
		return Window{}, err
	}
	if aroundID == "" {
		n := before + 1 + after
		evs, err := s.queryEvents(ctx, `SELECT `+eventColumns+` FROM events e
			WHERE e.session_id = ? AND e.internal = 0 ORDER BY e.seq DESC LIMIT ?`, sessionID, n+1)
		if err != nil {
			return Window{}, fmt.Errorf("read window: %w", err)
		}
		w := Window{MoreBefore: len(evs) > n}
		if w.MoreBefore {
			evs = evs[:n]
		}
		reverse(evs)
		w.Events = evs
		return w, nil
	}

	var center int64
	err := s.reader.QueryRowContext(ctx, `SELECT seq FROM events WHERE event_id = ? AND session_id = ?`,
		aroundID, sessionID).Scan(&center)
	if errors.Is(err, sql.ErrNoRows) {
		return Window{}, fmt.Errorf("event %s in session %s: %w", aroundID, sessionID, ErrNotFound)
	}
	if err != nil {
		return Window{}, fmt.Errorf("read window: %w", err)
	}
	prev, err := s.queryEvents(ctx, `SELECT `+eventColumns+` FROM events e
		WHERE e.session_id = ? AND e.internal = 0 AND e.seq < ? ORDER BY e.seq DESC LIMIT ?`, sessionID, center, before+1)
	if err != nil {
		return Window{}, fmt.Errorf("read window: %w", err)
	}
	next, err := s.queryEvents(ctx, `SELECT `+eventColumns+` FROM events e
		WHERE e.session_id = ? AND e.internal = 0 AND e.seq >= ? ORDER BY e.seq LIMIT ?`, sessionID, center, after+2)
	if err != nil {
		return Window{}, fmt.Errorf("read window: %w", err)
	}
	w := Window{MoreBefore: len(prev) > before}
	if w.MoreBefore {
		prev = prev[:before]
	}
	reverse(prev)
	// next starts with the center when it is public; the center does not
	// count toward after.
	limit := after
	if len(next) > 0 && next[0].Seq == center {
		limit++
	}
	if len(next) > limit {
		w.MoreAfter, next = true, next[:limit]
	}
	w.Events = append(prev, next...) //nolint:gocritic // prev is not used again
	return w, nil
}

// ReadRange returns the public events with from <= seq <= to.
func (s *Store) ReadRange(ctx context.Context, sessionID string, from, to int64) (Window, error) {
	if err := s.sessionExists(ctx, sessionID); err != nil {
		return Window{}, err
	}
	evs, err := s.queryEvents(ctx, `SELECT `+eventColumns+` FROM events e
		WHERE e.session_id = ? AND e.internal = 0 AND e.seq BETWEEN ? AND ? ORDER BY e.seq`, sessionID, from, to)
	if err != nil {
		return Window{}, fmt.Errorf("read range: %w", err)
	}
	w := Window{Events: evs}
	err = s.reader.QueryRowContext(ctx, `SELECT
		EXISTS (SELECT 1 FROM events WHERE session_id = ?1 AND internal = 0 AND seq < ?2),
		EXISTS (SELECT 1 FROM events WHERE session_id = ?1 AND internal = 0 AND seq > ?3)`,
		sessionID, from, to).Scan(&w.MoreBefore, &w.MoreAfter)
	if err != nil {
		return Window{}, fmt.Errorf("read range: %w", err)
	}
	return w, nil
}

func reverse[T any](xs []T) {
	for i, j := 0, len(xs)-1; i < j; i, j = i+1, j-1 {
		xs[i], xs[j] = xs[j], xs[i]
	}
}

func (s *Store) sessionExists(ctx context.Context, sessionID string) error {
	var one int
	err := s.reader.QueryRowContext(ctx, `SELECT 1 FROM sessions WHERE session_id = ?`, sessionID).Scan(&one)
	if errors.Is(err, sql.ErrNoRows) {
		return fmt.Errorf("session %s: %w", sessionID, ErrNotFound)
	}
	if err != nil {
		return fmt.Errorf("look up session: %w", err)
	}
	return nil
}

// SessionRef is a session summary as tools show it (v_sessions).
type SessionRef struct {
	SessionID   string  `json:"session_id"`
	Title       *string `json:"title"`
	TitleStale  *bool   `json:"title_stale"`
	StartedAt   string  `json:"started_at"`
	LastEventAt string  `json:"last_event_at"`
	EventCount  int64   `json:"event_count"`
	Project     *string `json:"project"`
	// Summary is the model-derived summary (§9.4), omitted when there is none.
	Summary *string `json:"summary,omitempty"`
}

const sessionColumns = `session_id, title, title_stale, started_at, last_event_at, event_count, project, summary`

func scanSession(r rowScanner) (SessionRef, error) {
	var (
		ref                     SessionRef
		title, project, summary sql.NullString
		stale                   sql.NullBool
	)
	if err := r.Scan(&ref.SessionID, &title, &stale, &ref.StartedAt, &ref.LastEventAt, &ref.EventCount, &project, &summary); err != nil {
		return SessionRef{}, err
	}
	if title.Valid {
		ref.Title = &title.String
	}
	if stale.Valid {
		ref.TitleStale = &stale.Bool
	}
	if project.Valid {
		ref.Project = &project.String
	}
	if summary.Valid {
		ref.Summary = &summary.String
	}
	return ref, nil
}

// GetSession returns one session from v_sessions.
func (s *Store) GetSession(ctx context.Context, sessionID string) (SessionRef, error) {
	ref, err := scanSession(s.reader.QueryRowContext(ctx, `SELECT `+sessionColumns+` FROM v_sessions WHERE session_id = ?`, sessionID))
	if errors.Is(err, sql.ErrNoRows) {
		return SessionRef{}, fmt.Errorf("session %s: %w", sessionID, ErrNotFound)
	}
	if err != nil {
		return SessionRef{}, fmt.Errorf("get session: %w", err)
	}
	return ref, nil
}

// RecentSessions returns the n sessions with the latest activity.
func (s *Store) RecentSessions(ctx context.Context, n int) ([]SessionRef, error) {
	rows, err := s.reader.QueryContext(ctx, `SELECT `+sessionColumns+` FROM v_sessions
		ORDER BY last_event_at DESC, session_id LIMIT ?`, n)
	if err != nil {
		return nil, fmt.Errorf("recent sessions: %w", err)
	}
	defer func() { _ = rows.Close() }()
	out := []SessionRef{}
	for rows.Next() {
		ref, err := scanSession(rows)
		if err != nil {
			return nil, fmt.Errorf("recent sessions: %w", err)
		}
		out = append(out, ref)
	}
	return out, rows.Err()
}

// Fact is an L0 fact from v_facts.
type Fact struct {
	Key         string `json:"key"`
	Value       string `json:"value"`
	AsOfEventID string `json:"as_of_event_id"`
	Stale       bool   `json:"stale"`
}

// Facts returns up to n facts from the active generation, current ones
// first (SPEC §8.1.5), then by key.
func (s *Store) Facts(ctx context.Context, n int) ([]Fact, error) {
	rows, err := s.reader.QueryContext(ctx, `SELECT key, value, as_of_event_id, stale FROM v_facts ORDER BY stale, key LIMIT ?`, n)
	if err != nil {
		return nil, fmt.Errorf("facts: %w", err)
	}
	defer func() { _ = rows.Close() }()
	out := []Fact{}
	for rows.Next() {
		var f Fact
		if err := rows.Scan(&f.Key, &f.Value, &f.AsOfEventID, &f.Stale); err != nil {
			return nil, fmt.Errorf("facts: %w", err)
		}
		out = append(out, f)
	}
	return out, rows.Err()
}

// Stats are the store figures memory_describe reports. Counts cover public
// events (v_events) and all sessions.
type Stats struct {
	EventCount   int64
	SessionCount int64
	FirstTS      *string
	LastTS       *string
}

// Stats counts public events and sessions.
func (s *Store) Stats(ctx context.Context) (Stats, error) {
	var (
		st          Stats
		first, last sql.NullString
	)
	err := s.reader.QueryRowContext(ctx, `SELECT count(*), min(ts), max(ts), (SELECT count(*) FROM sessions) FROM v_events`).
		Scan(&st.EventCount, &first, &last, &st.SessionCount)
	if err != nil {
		return Stats{}, fmt.Errorf("stats: %w", err)
	}
	if first.Valid {
		st.FirstTS, st.LastTS = &first.String, &last.String
	}
	return st, nil
}

// FindToolCall returns the latest tool_call event in a session with the
// given payload tool_call_id, internal ones included. The proxy uses it to
// set parent_id on tool results (SPEC §3.3).
func (s *Store) FindToolCall(ctx context.Context, sessionID, toolCallID string) (string, error) {
	var id string
	err := s.reader.QueryRowContext(ctx, `SELECT event_id FROM events
		WHERE session_id = ? AND json_extract(payload, '$.tool_call_id') = ? AND kind = 'tool_call'
		ORDER BY seq DESC LIMIT 1`, sessionID, toolCallID).Scan(&id)
	if errors.Is(err, sql.ErrNoRows) {
		return "", fmt.Errorf("tool call %s in session %s: %w", toolCallID, sessionID, ErrNotFound)
	}
	if err != nil {
		return "", fmt.Errorf("find tool call: %w", err)
	}
	return id, nil
}
