package registration

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/store"
)

const riskDeliveryColumns = `event_reference, application, application_revision,
	subject, subject_revision, trader_id, recipient, purpose, review_reasons,
	assessment_time, pack_version, office, state, attempts, next_retry,
	withholding_reason, withheld_at, acknowledged_at, receipt_reference,
	created_at, updated_at`

func scanRiskDelivery(scanner rowScanner) (RiskDelivery, error) {
	var d RiskDelivery
	err := scanner.Scan(
		&d.EventReference, &d.Application, &d.ApplicationRevision,
		&d.Subject, &d.Revision, &d.TraderID, &d.Recipient, &d.Purpose,
		&d.Reasons, &d.AssessmentTime, &d.PackVersion, &d.Office, &d.State,
		&d.Attempts, &d.NextRetry, &d.WithholdingReason, &d.WithheldAt,
		&d.AcknowledgedAt, &d.ReceiptReference, &d.CreatedAt, &d.UpdatedAt,
	)
	if d.Reasons == nil {
		d.Reasons = []string{}
	}
	return d, err
}

func insertReviewDelivery(ctx context.Context, db store.DBTX, d RiskDelivery) (bool, error) {
	if d.Reasons == nil {
		d.Reasons = []string{}
	}
	tag, err := db.Exec(ctx,
		`INSERT INTO review_delivery
		 (event_reference, application, application_revision, subject, subject_revision,
		  trader_id, recipient, purpose, review_reasons, assessment_time, pack_version,
		  office, state, attempts, next_retry, created_at, updated_at)
		 VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13, $14, $15, $16, $17)
		 ON CONFLICT (subject, subject_revision) DO NOTHING`,
		d.EventReference, d.Application, d.ApplicationRevision, d.Subject, d.Revision,
		d.TraderID, d.Recipient, d.Purpose, d.Reasons, d.AssessmentTime, d.PackVersion,
		d.Office, d.State, d.Attempts, d.NextRetry, d.CreatedAt, d.UpdatedAt,
	)
	if err != nil {
		return false, fmt.Errorf("insert review delivery: %w", err)
	}
	return tag.RowsAffected() == 1, nil
}

func loadRiskDelivery(ctx context.Context, db store.DBTX, eventReference string, forUpdate bool) (RiskDelivery, bool, error) {
	query := `SELECT ` + riskDeliveryColumns + ` FROM review_delivery WHERE event_reference = $1`
	if forUpdate {
		query += forUpdateClause
	}
	d, err := scanRiskDelivery(db.QueryRow(ctx, query, eventReference))
	if errors.Is(err, pgx.ErrNoRows) {
		return RiskDelivery{}, false, nil
	}
	if err != nil {
		return RiskDelivery{}, false, fmt.Errorf("load review delivery: %w", err)
	}
	return d, true, nil
}

func loadRiskDeliveryBySubject(ctx context.Context, db store.DBTX, subject string, revision int) (RiskDelivery, bool, error) {
	d, err := scanRiskDelivery(db.QueryRow(ctx,
		`SELECT `+riskDeliveryColumns+` FROM review_delivery
		 WHERE subject = $1 AND subject_revision = $2`, subject, revision))
	if errors.Is(err, pgx.ErrNoRows) {
		return RiskDelivery{}, false, nil
	}
	if err != nil {
		return RiskDelivery{}, false, fmt.Errorf("load review delivery by subject: %w", err)
	}
	return d, true, nil
}

func loadDueRiskDeliveryRefs(ctx context.Context, db store.DBTX, now time.Time) ([]string, error) {
	rows, err := db.Query(ctx,
		`SELECT event_reference FROM review_delivery
		 WHERE state IN ('pending', 'withheld') AND next_retry <= $1
		 ORDER BY assessment_time, event_reference`, now)
	if err != nil {
		return nil, fmt.Errorf("list due review deliveries: %w", err)
	}
	defer rows.Close()
	out := make([]string, 0)
	for rows.Next() {
		var eventReference string
		if err := rows.Scan(&eventReference); err != nil {
			return nil, fmt.Errorf("scan due review delivery: %w", err)
		}
		out = append(out, eventReference)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate due review deliveries: %w", err)
	}
	return out, nil
}

func updateRiskDeliveryAcknowledged(ctx context.Context, tx pgx.Tx, eventReference string,
	attempt int, now time.Time, receipt, basis string) error {
	tag, err := tx.Exec(ctx,
		`UPDATE review_delivery
		 SET state = 'acknowledged', attempts = $2, next_retry = NULL,
		     withholding_reason = '', withheld_at = NULL, acknowledged_at = $3,
		     receipt_reference = $4, updated_at = $3
		 WHERE event_reference = $1 AND state <> 'acknowledged'`,
		eventReference, attempt, now, receipt,
	)
	if err != nil {
		return fmt.Errorf("acknowledge review delivery: %w", err)
	}
	if tag.RowsAffected() != 1 {
		return fmt.Errorf("acknowledge review delivery: row missing or already acknowledged")
	}
	if err := insertRiskDeliveryAttempt(ctx, tx, riskDeliveryAttemptInput{
		eventReference: eventReference, attempt: attempt, outcome: "acknowledged",
		basis: basis, receipt: receipt, attemptedAt: now,
	}); err != nil {
		return err
	}
	_, err = tx.Exec(ctx,
		`INSERT INTO review_delivery_receipt (event_reference, receipt_reference, acknowledged_at)
		 VALUES ($1, $2, $3) ON CONFLICT (event_reference) DO NOTHING`,
		eventReference, receipt, now,
	)
	if err != nil {
		return fmt.Errorf("record review delivery receipt: %w", err)
	}
	return nil
}

type riskDeliveryAttemptInput struct {
	eventReference string
	attempt        int
	outcome        string
	reason         string
	basis          string
	receipt        string
	attemptedAt    time.Time
	nextRetry      *time.Time
}

func updateRiskDeliveryScheduled(ctx context.Context, tx pgx.Tx, in riskDeliveryAttemptInput) error {
	eventReference, attempt, outcome, reason := in.eventReference, in.attempt, in.outcome, in.reason
	now, nextRetry := in.attemptedAt, in.nextRetry
	withheld := outcome == riskDeliveryWithheld
	state := riskDeliveryPending
	if withheld {
		state = riskDeliveryWithheld
	}
	var withheldAt any
	if withheld {
		withheldAt = now
	}
	withholdingReason := ""
	if withheld {
		withholdingReason = reason
	}
	tag, err := tx.Exec(ctx,
		`UPDATE review_delivery
		 SET state = $2, attempts = $3, next_retry = $4, withholding_reason = $5,
		     withheld_at = $6, acknowledged_at = NULL, receipt_reference = '', updated_at = $7
		 WHERE event_reference = $1 AND state <> 'acknowledged'`,
		eventReference, state, attempt, nextRetry, withholdingReason, withheldAt, now,
	)
	if err != nil {
		return fmt.Errorf("schedule review delivery retry: %w", err)
	}
	if tag.RowsAffected() != 1 {
		return fmt.Errorf("schedule review delivery retry: row missing or already acknowledged")
	}
	attemptOutcome := riskDeliveryFailed
	if withheld {
		attemptOutcome = riskDeliveryWithheld
	}
	in.outcome = attemptOutcome
	in.receipt = ""
	return insertRiskDeliveryAttempt(ctx, tx, in)
}

func insertRiskDeliveryAttempt(ctx context.Context, tx pgx.Tx, in riskDeliveryAttemptInput) error {
	eventReference, attempt, outcome, reason := in.eventReference, in.attempt, in.outcome, in.reason
	basis, receipt, attemptedAt, nextRetry := in.basis, in.receipt, in.attemptedAt, in.nextRetry
	_, err := tx.Exec(ctx,
		`INSERT INTO review_delivery_attempt
		 (event_reference, attempt_number, outcome, reason, basis_reference,
		  receipt_reference, attempted_at, next_retry)
		 VALUES ($1, $2, $3, $4, $5, $6, $7, $8)`,
		eventReference, attempt, outcome, reason, basis, receipt, attemptedAt, nextRetry,
	)
	if err != nil {
		return fmt.Errorf("insert review delivery attempt: %w", err)
	}
	return nil
}
