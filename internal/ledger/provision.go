// SPDX-License-Identifier: GPL-3.0-or-later

package ledger

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
)

// ValidDigest reports whether s is a 64-character lowercase hexadecimal digest.
func ValidDigest(s string) bool {
	return isLowerHexDigest(s)
}

// RegisterWorker idempotently registers the fixed synthetic worker using only
// its token digest. Folders remain unregistered until a real heartbeat.
func RegisterWorker(ctx context.Context, store *Store, tokenHash string) error {
	if store == nil || store.DB == nil {
		return errors.New("ledger: store is required")
	}
	if !isLowerHexDigest(tokenHash) {
		return errors.New("ledger: worker token hash must be 64 lowercase hex")
	}
	if ctx == nil {
		ctx = context.Background()
	}
	ctx, cancel := context.WithTimeout(ctx, operationTimeout)
	defer cancel()

	tx, err := store.DB.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("ledger: begin worker registration: %w", err)
	}
	defer func() { _ = tx.Rollback() }()

	if _, err := tx.ExecContext(ctx, `select pg_advisory_xact_lock($1)`, migrationLockKey); err != nil {
		return fmt.Errorf("ledger: lock worker registration: %w", err)
	}

	var id, environment, recordedHash string
	err = tx.QueryRowContext(ctx, `
		select id, environment, token_hash
		from worker
		where id = $1 or token_hash = $2
		for update`,
		campaignWorkerID, tokenHash,
	).Scan(&id, &environment, &recordedHash)
	switch {
	case err == nil:
		if id != campaignWorkerID || environment != store.Environment || recordedHash != tokenHash {
			return errors.New("ledger: worker registration conflicts with existing verifier or environment")
		}
	case errors.Is(err, sql.ErrNoRows):
		if _, err := tx.ExecContext(ctx, `
			insert into worker (id, environment, token_hash, last_seen)
			values ($1, $2, $3, '-infinity'::timestamptz)`,
			campaignWorkerID, store.Environment, tokenHash,
		); err != nil {
			return fmt.Errorf("ledger: insert worker: %w", err)
		}
	default:
		return fmt.Errorf("ledger: read worker registration: %w", err)
	}

	if err := tx.Commit(); err != nil {
		return fmt.Errorf("ledger: commit worker registration: %w", err)
	}
	return nil
}
