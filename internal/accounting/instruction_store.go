package accounting

import (
	"context"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"
)

const (
	handoffSource  = "urn:civiclevy:filing"
	handoffMessage = "liability_handoff_requested"
)

type instructionKey struct {
	source, message, reference string
}

type appliedInstruction struct {
	digest    string
	journalID int64
	appliedAt time.Time
}

// Lock even an absent key before invoking the handler. A separate read sees
// a concurrent winner's commit after waiting for its transaction lock.
func (k instructionKey) lookup(ctx context.Context, tx pgx.Tx) (appliedInstruction, error) {
	var found appliedInstruction
	_, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtextextended(
		'accounting.instruction:' || $1::text || ':' || $2::text || ':' || $3::text, 0))`,
		k.source, k.message, k.reference)
	if err != nil {
		return found, err
	}
	err = tx.QueryRow(ctx, `SELECT content_sha256, journal_id, applied_at FROM instruction
		WHERE source=$1 AND message=$2 AND reference=$3`, k.source, k.message, k.reference).
		Scan(&found.digest, &found.journalID, &found.appliedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return found, nil
	}
	return found, err
}

func (k instructionKey) recordRefusal(ctx context.Context, tx pgx.Tx, reason string, at time.Time) error {
	_, err := tx.Exec(ctx, `INSERT INTO instruction_refusal (source,message,reference,reason,refused_at)
			VALUES ($1,$2,$3,$4,$5)`, k.source, k.message, k.reference, reason, at)
	return err
}

func (k instructionKey) recordApplied(ctx context.Context, tx pgx.Tx, digest string, journalID int64, at time.Time) error {
	_, err := tx.Exec(ctx, `INSERT INTO instruction (source,message,reference,content_sha256,journal_id,applied_at)
		VALUES ($1,$2,$3,$4,$5,$6)`, k.source, k.message, k.reference, digest, journalID, at)
	return err
}

func (r HandoffResult) key() instructionKey {
	return instructionKey{handoffSource, handoffMessage, r.Request.HandoffReference}
}

func (r HandoffResult) recordRefusal(ctx context.Context, tx pgx.Tx, at time.Time) error {
	return r.key().recordRefusal(ctx, tx, r.Refusal, at)
}
