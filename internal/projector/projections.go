package projector

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
)

// Projection names and versions. Bump a version when its rules change: the
// projector then rebuilds that projection into a new generation (§9.3).
const (
	entitiesName    = "l1_entities"
	entitiesVersion = "1"
	titlesName      = "l1_session_titles"
	titlesVersion   = "1"
	factsName       = "l0_facts"
	factsVersion    = "1"
)

// ---- l1_entities (§9.1.1) --------------------------------------------------

type entities struct{}

func (entities) name() string     { return entitiesName }
func (entities) version() string  { return entitiesVersion }
func (entities) tables() []string { return []string{"l1_entities"} }

func (entities) apply(ctx context.Context, w *txn, gen int64, evs []event) error {
	for _, e := range evs {
		if !e.public() {
			continue
		}
		switch e.kind {
		case "message", "note", "tool_call", "tool_result":
		default:
			continue
		}
		src := Source{Kind: e.kind, Name: e.name.String, Content: e.content.String}
		if e.kind == "tool_call" {
			src.Args = argsOf(e.payload)
		}
		for _, en := range Extract(src) {
			if err := w.exec(ctx, `INSERT OR IGNORE INTO l1_entities (generation, entity_type, value, event_id, session_id, ts)
				VALUES (?, ?, ?, ?, ?, ?)`, gen, en.Type, en.Value, e.eventID, e.sessionID, e.ts); err != nil {
				return err
			}
			if err := w.exec(ctx, `INSERT OR IGNORE INTO provenance (projection, generation, derived_key, event_id)
				VALUES (?, ?, ?, ?)`, entitiesName, gen, en.Type+":"+en.Value, e.eventID); err != nil {
				return err
			}
		}
	}
	return nil
}

// Redaction deletes entity rows outright, so there is nothing to repair.
func (entities) repair(context.Context, *txn, int64, int64) error { return nil }

// ---- l1_session_titles (§9.1.3) --------------------------------------------

type titles struct{}

func (titles) name() string     { return titlesName }
func (titles) version() string  { return titlesVersion }
func (titles) tables() []string { return []string{"l1_session_titles"} }

func (titles) apply(ctx context.Context, w *txn, gen int64, evs []event) error {
	done := map[string]bool{} // sessions known to have a title, within this batch
	for _, e := range evs {
		if !e.public() || e.kind != "message" || e.actor != "user" || done[e.sessionID] {
			continue
		}
		var exists int
		err := w.tx.QueryRowContext(ctx, `SELECT 1 FROM l1_session_titles WHERE generation = ? AND session_id = ?`,
			gen, e.sessionID).Scan(&exists)
		if err == nil {
			done[e.sessionID] = true
			continue
		}
		if !errors.Is(err, sql.ErrNoRows) {
			return err
		}
		title := cleanTitle(e.content.String)
		if title == "" {
			continue // try the session's next user message
		}
		if err := setTitle(ctx, w, gen, e.sessionID, title, e.eventID); err != nil {
			return err
		}
		done[e.sessionID] = true
	}
	return nil
}

func setTitle(ctx context.Context, w *txn, gen int64, session, title, source string) error {
	if err := w.exec(ctx, `INSERT INTO l1_session_titles (generation, session_id, title, source_event_id, stale, updated_at)
		VALUES (?, ?, ?, ?, 0, ?)
		ON CONFLICT (generation, session_id) DO UPDATE SET title = excluded.title,
			source_event_id = excluded.source_event_id, stale = 0, updated_at = excluded.updated_at`,
		gen, session, title, source, w.now); err != nil {
		return err
	}
	return setProvenance(ctx, w, titlesName, gen, session, source)
}

// repair recomputes titles a redaction cleared: the next qualifying user
// message, or no title at all.
func (titles) repair(ctx context.Context, w *txn, gen, watermark int64) error {
	sessions, err := strings1(ctx, w.tx, `SELECT session_id FROM l1_session_titles WHERE generation = ? AND stale = 1`, gen)
	if err != nil {
		return err
	}
	for _, session := range sessions {
		source, title, err := firstTitle(ctx, w.tx, session, watermark)
		if err != nil {
			return err
		}
		if title != "" {
			err = setTitle(ctx, w, gen, session, title, source)
		} else {
			err = deleteDerived(ctx, w, titlesName, gen, session,
				`DELETE FROM l1_session_titles WHERE generation = ? AND session_id = ?`)
		}
		if err != nil {
			return err
		}
	}
	return nil
}

// firstTitle finds a session's earliest user message that makes a title.
func firstTitle(ctx context.Context, tx *sql.Tx, session string, watermark int64) (source, title string, err error) {
	rows, err := tx.QueryContext(ctx, `SELECT event_id, content FROM events
		WHERE session_id = ? AND kind = 'message' AND actor = 'user' AND internal = 0 AND redacted = 0 AND id <= ?
		ORDER BY seq`, session, watermark)
	if err != nil {
		return "", "", err
	}
	defer func() { _ = rows.Close() }()
	for rows.Next() {
		var id string
		var content sql.NullString
		if err := rows.Scan(&id, &content); err != nil {
			return "", "", err
		}
		if t := cleanTitle(content.String); t != "" {
			return id, t, nil
		}
	}
	return "", "", rows.Err()
}

// ---- l0_facts (§9.1.2) -----------------------------------------------------

type facts struct{}

const projectKey = "project.current"

func (facts) name() string     { return factsName }
func (facts) version() string  { return factsVersion }
func (facts) tables() []string { return []string{"l0_facts"} }

func (facts) apply(ctx context.Context, w *txn, gen int64, evs []event) error {
	for _, e := range evs {
		if !e.public() {
			continue
		}
		switch e.kind {
		case "note":
			if v := shorten(e.content.String, noteLen); v != "" {
				if err := setFact(ctx, w, gen, "note:"+e.eventID, v, e.eventID); err != nil {
					return err
				}
			}
		case "session_start":
			project := projectOf(e.payload)
			if project == "" {
				continue
			}
			// The latest ts wins, ties by log position, whatever order events arrived in.
			var curTS string
			var curID int64
			err := w.tx.QueryRowContext(ctx, `SELECT ev.ts, ev.id FROM l0_facts f JOIN events ev ON ev.event_id = f.as_of_event_id
				WHERE f.generation = ? AND f.key = ? AND f.stale = 0`, gen, projectKey).Scan(&curTS, &curID)
			if err != nil && !errors.Is(err, sql.ErrNoRows) {
				return err
			}
			if err == nil && (curTS > e.ts || (curTS == e.ts && curID > e.id)) {
				continue
			}
			if err := setFact(ctx, w, gen, projectKey, project, e.eventID); err != nil {
				return err
			}
		}
	}
	return nil
}

func projectOf(payload sql.NullString) string {
	var p struct {
		Project string `json:"project"`
	}
	if !payload.Valid || json.Unmarshal([]byte(payload.String), &p) != nil {
		return ""
	}
	return p.Project
}

func setFact(ctx context.Context, w *txn, gen int64, key, value, source string) error {
	src, _ := json.Marshal([]string{source})
	if err := w.exec(ctx, `INSERT INTO l0_facts (generation, key, value, source_event_ids, as_of_event_id, stale, updated_at)
		VALUES (?, ?, ?, ?, ?, 0, ?)
		ON CONFLICT (generation, key) DO UPDATE SET value = excluded.value, source_event_ids = excluded.source_event_ids,
			as_of_event_id = excluded.as_of_event_id, stale = 0, updated_at = excluded.updated_at`,
		gen, key, value, string(src), source, w.now); err != nil {
		return err
	}
	return setProvenance(ctx, w, factsName, gen, key, source)
}

// repair deletes facts of redacted notes and recomputes project.current.
func (facts) repair(ctx context.Context, w *txn, gen, watermark int64) error {
	keys, err := strings1(ctx, w.tx, `SELECT key FROM l0_facts WHERE generation = ? AND stale = 1`, gen)
	if err != nil {
		return err
	}
	for _, key := range keys {
		if key != projectKey {
			if err := deleteDerived(ctx, w, factsName, gen, key, `DELETE FROM l0_facts WHERE generation = ? AND key = ?`); err != nil {
				return err
			}
			continue
		}
		var id, project string
		err := w.tx.QueryRowContext(ctx, `SELECT event_id, json_extract(payload, '$.project') FROM events
			WHERE kind = 'session_start' AND internal = 0 AND redacted = 0 AND id <= ?
			  AND coalesce(json_extract(payload, '$.project'), '') <> ''
			ORDER BY ts DESC, id DESC LIMIT 1`, watermark).Scan(&id, &project)
		switch {
		case errors.Is(err, sql.ErrNoRows):
			err = deleteDerived(ctx, w, factsName, gen, key, `DELETE FROM l0_facts WHERE generation = ? AND key = ?`)
		case err == nil:
			err = setFact(ctx, w, gen, projectKey, project, id)
		}
		if err != nil {
			return err
		}
	}
	return nil
}

// ---- shared ------------------------------------------------------------------

// setProvenance makes source the only recorded source of a derived row.
func setProvenance(ctx context.Context, w *txn, projection string, gen int64, key, source string) error {
	if err := w.exec(ctx, `DELETE FROM provenance WHERE projection = ? AND generation = ? AND derived_key = ?`,
		projection, gen, key); err != nil {
		return err
	}
	return w.exec(ctx, `INSERT INTO provenance (projection, generation, derived_key, event_id) VALUES (?, ?, ?, ?)`,
		projection, gen, key, source)
}

// deleteDerived deletes one derived row (del takes generation and key) and its provenance.
func deleteDerived(ctx context.Context, w *txn, projection string, gen int64, key, del string) error {
	if err := w.exec(ctx, del, gen, key); err != nil {
		return err
	}
	return w.exec(ctx, `DELETE FROM provenance WHERE projection = ? AND generation = ? AND derived_key = ?`, projection, gen, key)
}

// strings1 runs a query returning one string column.
func strings1(ctx context.Context, tx *sql.Tx, q string, args ...any) ([]string, error) {
	rows, err := tx.QueryContext(ctx, q, args...)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var out []string
	for rows.Next() {
		var s string
		if err := rows.Scan(&s); err != nil {
			return nil, err
		}
		out = append(out, s)
	}
	return out, rows.Err()
}
