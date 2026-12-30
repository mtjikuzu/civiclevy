package payments

import (
	"context"
	"errors"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/domain"
)

// Both reservation requests and reductions receive refund_reserved. The
// amount distinguishes a delayed confirmation from the pending reduction.
func refundReservationKey(ctx context.Context, tx pgx.Tx, a InstructionAnswer) (string, string, error) {
	if a.Message == reservationRequested && a.Outcome == InstructionStateRefused {
		key, err := reservationInstructionKey(ctx, tx, a)
		return a.Message, key, err
	}
	var key string
	var current int64
	var digits int
	err := tx.QueryRow(ctx, `SELECT i.reference,c.amount_minor,c.fractional_digits
		FROM payments.refund_claim c
		JOIN payments.refund_claim_decision d ON d.claim_reference=c.reference
		JOIN payments.instruction i ON i.id=d.instruction_id
		WHERE c.reference=$1 AND c.state='reducing' AND i.state='sent'
		AND NOT EXISTS (SELECT FROM payments.refund_approval_refusal WHERE event_id=$2)`,
		a.Reference, a.EventID).Scan(&key, &current, &digits)
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return "", "", err
	}
	if err == nil && !earlierReservation(a, current, digits) {
		return reservationReduced, key, nil
	}
	if a.Message == reservationReduced {
		return a.Message, a.Reference, nil
	}
	key, err = reservationInstructionKey(ctx, tx, a)
	return a.Message, key, err
}

func earlierReservation(a InstructionAnswer, current int64, digits int) bool {
	if a.Message != reservationRequested {
		return false
	}
	_, minor, err := domain.ParseMoneyInput(a.Amount, digits)
	return err == nil && minor >= current
}

type refundReduction struct {
	reviewID  int64
	minor     int64
	rationale string
}

func loadReduction(ctx context.Context, tx pgx.Tx, a InstructionAnswer) (refundReduction, error) {
	var r refundReduction
	err := tx.QueryRow(ctx, `SELECT approval_id,amount_minor,rationale FROM payments.refund_claim_decision
		WHERE claim_reference=$1 AND instruction_id=$2`, a.Reference, a.instructionID).
		Scan(&r.reviewID, &r.minor, &r.rationale)
	return r, err
}
