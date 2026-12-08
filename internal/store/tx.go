package store

import (
	"context"
	"database/sql"
)

// WriteTx runs fn in one write transaction on the store's single writer
// connection, so it is serialized with appends and redactions. It is for
// the projector, which writes derived tables (SPEC §9); nothing reachable
// by a model calls it (I2).
func (s *Store) WriteTx(ctx context.Context, fn func(ctx context.Context, tx *sql.Tx) error) error {
	tx, err := s.writer.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }() // no-op after Commit
	if err := fn(ctx, tx); err != nil {
		return err
	}
	return tx.Commit()
}
