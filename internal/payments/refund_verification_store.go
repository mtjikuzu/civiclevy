package payments

import (
	"context"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/domain"
)

const verificationSelect = `SELECT reference,COALESCE(credit_reference,''),COALESCE(return_reference,''),
	COALESCE(version,0),COALESCE(flagged_amount,''),COALESCE(flag_event_id,''),
	COALESCE(claim_reference,''),COALESCE(refusal_event_id,''),state,revision,
	COALESCE(decision,''),COALESCE(evidence_sha256,''),COALESCE(maker,''),COALESCE(approved_by,''),
	opened_at,COALESCE(pause_id,0),
	(SELECT opened_at FROM payments.refund_clock_pause WHERE id=pause_id),
	(SELECT closed_at FROM payments.refund_clock_pause WHERE id=pause_id),
	released_at FROM payments.refund_verification `

func scanVerification(row pgx.Row) (refundVerification, error) {
	var v refundVerification
	err := row.Scan(&v.Reference, &v.CreditReference, &v.ReturnReference, &v.Version, &v.FlaggedAmount, &v.FlagEventID,
		&v.ClaimReference, &v.RefusalEventID, &v.State, &v.Revision, &v.Decision, &v.EvidenceSHA256, &v.Maker, &v.ApprovedBy,
		&v.OpenedAt, &v.PauseID, &v.PausedAt, &v.ResumedAt, &v.ReleasedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return refundVerification{}, domain.ErrNotFound
	}
	return v, err
}

func loadVerification(ctx context.Context, tx pgx.Tx, ref string) (refundVerification, error) {
	return scanVerification(tx.QueryRow(ctx, verificationSelect+`WHERE reference=$1 FOR UPDATE`, ref))
}

func nextUnposted(ctx context.Context, tx pgx.Tx, run JobRun) (refundVerification, error) {
	return scanVerification(tx.QueryRow(ctx, verificationSelect+`WHERE credit_reference IS NULL AND reference>$1
		AND opened_at <= $2 ORDER BY reference LIMIT 1 FOR UPDATE`, run.Checkpoint, run.Cutoff))
}

// Serialize a flag and a claim even when neither has created the row yet.
func lockReturnVersion(ctx context.Context, tx pgx.Tx, ref string, version int) error {
	_, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtextextended('payments.refund_verification:' || $1, $2))`, ref, version)
	return err
}

func findVerification(ctx context.Context, tx pgx.Tx, key refundVerification) (refundVerification, error) {
	v, err := scanVerification(tx.QueryRow(ctx, verificationSelect+`WHERE credit_reference=$1 OR flag_event_id=$2
		OR (credit_reference IS NULL AND return_reference=$3 AND version=$4)
		ORDER BY (flag_event_id=$2) DESC NULLS LAST LIMIT 1 FOR UPDATE`,
		key.CreditReference, key.FlagEventID, key.ReturnReference, key.Version))
	if errors.Is(err, domain.ErrNotFound) {
		return refundVerification{}, nil
	}
	return v, err
}

func findActiveVerification(ctx context.Context, tx pgx.Tx, key refundVerification) (refundVerification, error) {
	v, err := scanVerification(tx.QueryRow(ctx, verificationSelect+`WHERE state NOT IN ('released', 'declined')
		AND (credit_reference=$1 OR (credit_reference IS NULL AND return_reference=$2 AND version=$3))
		ORDER BY CASE WHEN credit_reference=$1 THEN 0 ELSE 1 END LIMIT 1 FOR UPDATE`,
		key.CreditReference, key.ReturnReference, key.Version))
	if errors.Is(err, domain.ErrNotFound) {
		return refundVerification{}, nil
	}
	return v, err
}

// releaseVerification closes an active review when the claim waiting on the
// credit is withdrawn or rejected.
func releaseVerification(ctx context.Context, tx pgx.Tx, credit string, at time.Time) error {
	v, err := findActiveVerification(ctx, tx, refundVerification{CreditReference: credit})
	if err != nil || v.Reference == "" {
		return err
	}
	if v.PauseID != 0 {
		if _, _, err := closeRefundClockPause(ctx, tx, v.PauseID, at); err != nil {
			return err
		}
	}
	releasedAt := at.UTC().Truncate(time.Microsecond)
	next := v
	next.State, next.ReleasedAt = verificationReleased, &releasedAt
	next.Revision++
	return updateVerification(ctx, tx, next)
}

func insertVerification(ctx context.Context, tx pgx.Tx, v *refundVerification) error {
	return tx.QueryRow(ctx, `INSERT INTO payments.refund_verification
		(credit_reference,return_reference,version,flagged_amount,flag_event_id,claim_reference,refusal_event_id,
		 state,opened_at,pause_id)
		VALUES (NULLIF($1,''),NULLIF($2,''),NULLIF($3,0),NULLIF($4,''),NULLIF($5,''),NULLIF($6,''),NULLIF($7,''),
		 $8,$9,NULLIF($10::bigint,0)) RETURNING reference`,
		v.CreditReference, v.ReturnReference, v.Version, v.FlaggedAmount, v.FlagEventID, v.ClaimReference, v.RefusalEventID,
		v.State, v.OpenedAt, v.PauseID).Scan(&v.Reference)
}

func updateVerification(ctx context.Context, tx pgx.Tx, v refundVerification) error {
	tag, err := tx.Exec(ctx, `UPDATE payments.refund_verification SET credit_reference=NULLIF($3,''),
		return_reference=NULLIF($4,''),version=NULLIF($5,0),flagged_amount=NULLIF($6,''),flag_event_id=NULLIF($7,''),
		claim_reference=NULLIF($8,''),refusal_event_id=NULLIF($9,''),state=$10,decision=NULLIF($11,''),
		evidence_sha256=NULLIF($12,''),maker=NULLIF($13,''),approved_by=NULLIF($14,''),
		pause_id=NULLIF($15::bigint,0),released_at=$16,revision=revision+1 WHERE reference=$1 AND revision=$2`,
		v.Reference, v.Revision-1, v.CreditReference, v.ReturnReference, v.Version, v.FlaggedAmount, v.FlagEventID,
		v.ClaimReference, v.RefusalEventID, v.State, v.Decision, v.EvidenceSHA256, v.Maker, v.ApprovedBy,
		v.PauseID, v.ReleasedAt)
	if err == nil && tag.RowsAffected() != 1 {
		return domain.ErrConflict
	}
	return err
}

// Accounting can already show the lot as free while its confirmation is in
// transit. Payments still owns an outstanding verification in that window.
func unconfirmedCredits(ctx context.Context, tx pgx.Tx, credits []ReservableCreditLot) ([]string, error) {
	var refs []string
	for _, lot := range credits {
		if !lot.Held {
			refs = append(refs, lot.CreditReference)
		}
	}
	if len(refs) == 0 {
		return nil, nil
	}
	rows, err := tx.Query(ctx, `SELECT credit_reference FROM payments.refund_verification
		WHERE credit_reference=ANY($1) AND state!='released'`, refs)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowTo[string])
}

// Hold the claim row through the approval write, including when a reservation
// refusal has put a previously submitted claim under verification.
func guardRefundDecision(ctx context.Context, tx pgx.Tx, kind, ref string) error {
	if kind != refundClaimKind && kind != refundApprovalKind {
		return nil
	}
	var claim RefundClaim
	err := tx.QueryRow(ctx, `SELECT state FROM payments.refund_claim WHERE reference=$1 FOR UPDATE`, ref).Scan(&claim.State)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	return claim.CheckDecision()
}
