package store

import (
	"context"
	"database/sql"
	"fmt"
)

// Chain is one session's proxy hash chain (SPEC §8.1.2): Hashes[k] covers
// the first k+1 messages. LastEventAt orders sessions that share a prefix.
type Chain struct {
	SessionID   string
	Hashes      []string
	LastEventAt string
}

// LoadChains returns every persisted chain, so the proxy can rebuild its
// in-memory index on start.
func (s *Store) LoadChains(ctx context.Context) ([]Chain, error) {
	rows, err := s.reader.QueryContext(ctx, `SELECT c.session_id, c.pos, c.hash, coalesce(s.last_event_at, '')
		FROM proxy_chains c LEFT JOIN sessions s USING (session_id)
		ORDER BY c.session_id, c.pos`)
	if err != nil {
		return nil, fmt.Errorf("load chains: %w", err)
	}
	defer func() { _ = rows.Close() }()
	var out []Chain
	for rows.Next() {
		var (
			sid, hash, last string
			pos             int
		)
		if err := rows.Scan(&sid, &pos, &hash, &last); err != nil {
			return nil, fmt.Errorf("load chains: %w", err)
		}
		if len(out) == 0 || out[len(out)-1].SessionID != sid {
			out = append(out, Chain{SessionID: sid, LastEventAt: last})
		}
		c := &out[len(out)-1]
		if pos != len(c.Hashes)+1 { // a gap would make later hashes meaningless; keep the contiguous prefix
			continue
		}
		c.Hashes = append(c.Hashes, hash)
	}
	return out, rows.Err()
}

// SaveChain replaces a session's chain from position from+1 onward with
// hashes, so hashes[0] is stored at pos from+1. Chains are derived state:
// unlike events, they are rewritten when a client's history diverges.
func (s *Store) SaveChain(ctx context.Context, sessionID string, from int, hashes []string) error {
	tx, err := s.writer.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("save chain: %w", err)
	}
	defer func() { _ = tx.Rollback() }() // no-op after Commit
	if err := saveChainTx(ctx, tx, sessionID, from, hashes); err != nil {
		return err
	}
	return tx.Commit()
}

func saveChainTx(ctx context.Context, tx *sql.Tx, sessionID string, from int, hashes []string) error {
	if _, err := tx.ExecContext(ctx, `DELETE FROM proxy_chains WHERE session_id = ? AND pos > ?`, sessionID, from); err != nil {
		return fmt.Errorf("save chain: %w", err)
	}
	for i, h := range hashes {
		if _, err := tx.ExecContext(ctx, `INSERT INTO proxy_chains (session_id, pos, hash) VALUES (?, ?, ?)`,
			sessionID, from+i+1, h); err != nil {
			return fmt.Errorf("save chain: %w", err)
		}
	}
	return nil
}
