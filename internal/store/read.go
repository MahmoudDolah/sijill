package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
)

// GetEvent returns one event by id, as stored (indexed content, not the blob).
func (s *Store) GetEvent(ctx context.Context, eventID string) (Event, error) {
	var (
		ev                                   Event
		name, content, blob, payload, parent sql.NullString
		client, model, ref, attrs            sql.NullString
	)
	err := s.reader.QueryRowContext(ctx, `SELECT event_id, session_id, seq, ts, ingested_at, actor, kind, name,
		content, content_truncated, blob_sha256, payload, parent_id, source_adapter, source_client, source_model,
		source_ref, attrs, internal, redacted, schema_version
		FROM events WHERE event_id = ?`, eventID).Scan(
		&ev.EventID, &ev.SessionID, &ev.Seq, &ev.TS, &ev.IngestedAt, &ev.Actor, &ev.Kind, &name,
		&content, &ev.ContentTruncated, &blob, &payload, &parent, &ev.Source.Adapter, &client, &model,
		&ref, &attrs, &ev.Internal, &ev.Redacted, &ev.SchemaVersion)
	if errors.Is(err, sql.ErrNoRows) {
		return Event{}, fmt.Errorf("event %s: %w", eventID, ErrNotFound)
	}
	if err != nil {
		return Event{}, fmt.Errorf("get event: %w", err)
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
			return Event{}, fmt.Errorf("decode attrs of %s: %w", eventID, err)
		}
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
