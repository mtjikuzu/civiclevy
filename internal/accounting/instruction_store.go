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

// Lock even an absent key before invoking the handler. A separate read sees
// a concurrent winner's commit after waiting for its transaction lock.
func (r *HandoffResult) lookup(ctx context.Context, tx pgx.Tx) (string, error) {
	ref := r.Request.HandoffReference
	_, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtextextended(
		'accounting.instruction:' || $1::text || ':' || $2::text || ':' || $3::text, 0))`,
		handoffSource, handoffMessage, ref)
	if err != nil {
		return "", err
	}
	var digest string
	err = tx.QueryRow(ctx, `SELECT content_sha256, journal_id, applied_at FROM instruction
		WHERE source=$1 AND message=$2 AND reference=$3`, handoffSource, handoffMessage, ref).
		Scan(&digest, &r.JournalID, &r.AppliedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", nil
	}
	return digest, err
}

func (r HandoffResult) recordRefusal(ctx context.Context, tx pgx.Tx, at time.Time) error {
	_, err := tx.Exec(ctx, `INSERT INTO instruction_refusal (source,message,reference,reason,refused_at)
			VALUES ($1,$2,$3,$4,$5)`, handoffSource, handoffMessage, r.Request.HandoffReference, r.Refusal, at)
	return err
}

func (r HandoffResult) recordApplied(ctx context.Context, tx pgx.Tx, digest string) error {
	_, err := tx.Exec(ctx, `INSERT INTO instruction (source,message,reference,content_sha256,journal_id,applied_at)
		VALUES ($1,$2,$3,$4,$5,$6)`, handoffSource, handoffMessage, r.Request.HandoffReference, digest, r.JournalID, r.AppliedAt)
	return err
}
