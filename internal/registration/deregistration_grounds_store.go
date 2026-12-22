package registration

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/store"
)

const groundVerificationSelect = `SELECT reference, case_reference, taxpayer, tin,
	       ground, source, outcome, evidence_items, evidence_references,
	       missing_proofs, register_reference, register_confirmed,
	       COALESCE(to_char(event_date, 'YYYY-MM-DD'), ''),
	       executor_reference, adapter_status, confirmation_issuer, confirmation_reference,
	       COALESCE(to_char(confirmation_date, 'YYYY-MM-DD'), ''), terminal_outcome,
	       reason, verified_by, created_at, updated_at, COALESCE(surviving_tin, ''), decision_reference
	FROM deregistration_ground_verification`

func normalizeVerificationSlice(values []string) []string {
	if values == nil {
		return []string{}
	}
	return values
}

func scanGroundVerification(scanner rowScanner) (DeregistrationGroundVerification, error) {
	var v DeregistrationGroundVerification
	if err := scanner.Scan(
		&v.Reference, &v.CaseReference, &v.Taxpayer, &v.TIN,
		&v.Ground, &v.Source, &v.Outcome, &v.EvidenceItems, &v.EvidenceReferences,
		&v.MissingProofs, &v.RegisterReference, &v.RegisterConfirmed, &v.EventDate,
		&v.ExecutorReference, &v.AdapterStatus, &v.ConfirmationIssuer,
		&v.ConfirmationReference, &v.ConfirmationDate, &v.TerminalOutcome,
		&v.Reason, &v.VerifiedBy, &v.CreatedAt, &v.UpdatedAt, &v.SurvivingTIN, &v.DecisionReference,
	); err != nil {
		return DeregistrationGroundVerification{}, err
	}
	v.EvidenceItems = normalizeVerificationSlice(v.EvidenceItems)
	v.EvidenceReferences = normalizeVerificationSlice(v.EvidenceReferences)
	v.MissingProofs = normalizeVerificationSlice(v.MissingProofs)
	v.MissingProofDetails = missingProofDetails(v.MissingProofs)
	return v, nil
}

func verificationDates(v DeregistrationGroundVerification) (eventDate, confirmationDate any, err error) {
	if v.EventDate != "" {
		parsed, parseErr := parseDay(v.EventDate)
		if parseErr != nil {
			return nil, nil, parseErr
		}
		eventDate = parsed
	}
	if v.ConfirmationDate != "" {
		parsed, parseErr := parseDay(v.ConfirmationDate)
		if parseErr != nil {
			return nil, nil, parseErr
		}
		confirmationDate = parsed
	}
	return eventDate, confirmationDate, nil
}

func insertGroundVerification(ctx context.Context, db store.DBTX, v DeregistrationGroundVerification) error {
	eventDate, confirmationDate, err := verificationDates(v)
	if err != nil {
		return err
	}
	_, err = db.Exec(ctx,
		`INSERT INTO deregistration_ground_verification
		 (reference, case_reference, taxpayer, tin, ground, source, outcome,
		  evidence_items, evidence_references, missing_proofs, register_reference,
		  register_confirmed, event_date, executor_reference, adapter_status,
		  confirmation_issuer, confirmation_reference, confirmation_date,
		  terminal_outcome, reason, verified_by, created_at, updated_at, surviving_tin, decision_reference)
		 VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13, $14, $15,
		         $16, $17, $18, $19, $20, $21, $22, $23, NULLIF($24, ''), $25)`,
		v.Reference, v.CaseReference, v.Taxpayer, v.TIN, v.Ground, v.Source, v.Outcome,
		normalizeVerificationSlice(v.EvidenceItems), normalizeVerificationSlice(v.EvidenceReferences),
		normalizeVerificationSlice(v.MissingProofs), v.RegisterReference, v.RegisterConfirmed,
		eventDate, v.ExecutorReference, v.AdapterStatus, v.ConfirmationIssuer,
		v.ConfirmationReference, confirmationDate, v.TerminalOutcome, v.Reason,
		v.VerifiedBy, v.CreatedAt, v.UpdatedAt, v.SurvivingTIN, v.DecisionReference,
	)
	if err != nil {
		return fmt.Errorf("insert deregistration ground verification: %w", err)
	}
	return nil
}

func updateGroundVerification(ctx context.Context, db store.DBTX, v DeregistrationGroundVerification) error {
	eventDate, confirmationDate, err := verificationDates(v)
	if err != nil {
		return err
	}
	tag, err := db.Exec(ctx,
		`UPDATE deregistration_ground_verification
		 SET ground = $2, source = $3, outcome = $4, evidence_items = $5,
		     evidence_references = $6, missing_proofs = $7, register_reference = $8,
		     register_confirmed = $9, event_date = $10, executor_reference = $11,
		     adapter_status = $12, confirmation_issuer = $13,
		     confirmation_reference = $14, confirmation_date = $15,
		     terminal_outcome = $16, reason = $17, verified_by = $18, updated_at = $19,
		     surviving_tin = NULLIF($20, ''), decision_reference = $21
		 WHERE reference = $1`,
		v.Reference, v.Ground, v.Source, v.Outcome, normalizeVerificationSlice(v.EvidenceItems),
		normalizeVerificationSlice(v.EvidenceReferences), normalizeVerificationSlice(v.MissingProofs),
		v.RegisterReference, v.RegisterConfirmed, eventDate, v.ExecutorReference,
		v.AdapterStatus, v.ConfirmationIssuer, v.ConfirmationReference, confirmationDate,
		v.TerminalOutcome, v.Reason, v.VerifiedBy, v.UpdatedAt, v.SurvivingTIN, v.DecisionReference,
	)
	if err != nil {
		return fmt.Errorf("update deregistration ground verification: %w", err)
	}
	if tag.RowsAffected() != 1 {
		return fmt.Errorf("update deregistration ground verification: unexpected row count")
	}
	return nil
}

func loadGroundVerificationByCase(ctx context.Context, db store.DBTX, caseReference string) (DeregistrationGroundVerification, bool, error) {
	v, err := scanGroundVerification(db.QueryRow(ctx,
		groundVerificationSelect+` WHERE case_reference = $1`, caseReference))
	if errors.Is(err, pgx.ErrNoRows) {
		return DeregistrationGroundVerification{}, false, nil
	}
	if err != nil {
		return DeregistrationGroundVerification{}, false, fmt.Errorf("load deregistration ground verification: %w", err)
	}
	return v, true, nil
}

func listGroundVerificationsByTaxpayer(ctx context.Context, db store.DBTX, taxpayer string) ([]DeregistrationGroundVerification, error) {
	rows, err := db.Query(ctx,
		groundVerificationSelect+` WHERE taxpayer = $1 ORDER BY created_at, reference`, taxpayer)
	if err != nil {
		return nil, fmt.Errorf("list deregistration ground verifications: %w", err)
	}
	defer rows.Close()
	out := make([]DeregistrationGroundVerification, 0)
	for rows.Next() {
		v, scanErr := scanGroundVerification(rows)
		if scanErr != nil {
			return nil, fmt.Errorf("scan deregistration ground verification: %w", scanErr)
		}
		out = append(out, v)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate deregistration ground verifications: %w", err)
	}
	return out, nil
}

func updateTaxpayerStatusRequestVerification(ctx context.Context, db store.DBTX, reference, state string,
	missingProofs []string, now time.Time) error {
	return updateTaxpayerStatusRequestVerificationOutcome(ctx, db, reference, state, missingProofs, "", now)
}

func updateTaxpayerStatusRequestVerificationOutcome(ctx context.Context, db store.DBTX, reference, state string,
	missingProofs []string, terminalOutcome string, now time.Time) error {
	tag, err := db.Exec(ctx,
		`UPDATE taxpayer_status_request
		 SET verification_state = $2, missing_proofs = $3, updated_at = $4,
		     terminal_outcome = CASE WHEN $5 <> '' THEN $5 ELSE terminal_outcome END
		 WHERE reference = $1`,
		reference, state, normalizeVerificationSlice(missingProofs), now, terminalOutcome,
	)
	if err != nil {
		return fmt.Errorf("update taxpayer status request verification: %w", err)
	}
	if tag.RowsAffected() != 1 {
		return fmt.Errorf("update taxpayer status request verification: unexpected row count")
	}
	return nil
}

func saveGroundVerification(ctx context.Context, db store.DBTX, v DeregistrationGroundVerification,
	existing *DeregistrationGroundVerification, now time.Time) (DeregistrationGroundVerification, error) {
	if err := updateTaxpayerStatusRequestVerificationOutcome(ctx, db, v.CaseReference,
		v.Outcome, v.MissingProofs, v.TerminalOutcome, now); err != nil {
		return DeregistrationGroundVerification{}, err
	}
	if existing != nil {
		if err := updateGroundVerification(ctx, db, v); err != nil {
			return DeregistrationGroundVerification{}, err
		}
		return v, nil
	}
	if err := insertGroundVerification(ctx, db, v); err != nil {
		return DeregistrationGroundVerification{}, err
	}
	return v, nil
}

func updateClosureReview(ctx context.Context, tx pgx.Tx, req TaxpayerStatusRequest, next ClosureReview, actor string, now time.Time) error {
	tag, err := tx.Exec(ctx, `UPDATE taxpayer_status_request
		 SET review_state = $3, review_reason = $4, reviewed_by = $5,
		     review_revision = review_revision + 1, updated_at = $6
		 WHERE reference = $1 AND review_revision = $2`, req.Reference, req.ReviewRevision, next.ReviewState, next.ReviewReason, actor, now)
	if err != nil {
		return err
	}
	if tag.RowsAffected() != 1 {
		return ErrStaleRevision
	}
	return nil
}
