package payments

import (
	"context"
	"errors"
	"slices"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/domain"
	"github.com/mtjikuzu/civiclevy/internal/paymentcontract"
)

// Both routes lock claims in reference order before locking destinations.
// Read reservations in a separate statement after any wait for another
// transaction, since an operator reservation leaves the claim state unchanged.
func lockTouristClaims(ctx context.Context, tx pgx.Tx, refs []string) (map[string]storedTouristClaim, error) {
	rows, err := tx.Query(ctx, selectPrefix+touristClaimColumns+` FROM payments.tourist_claim
		WHERE reference=ANY($1) ORDER BY reference COLLATE "C" FOR UPDATE`, refs)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make(map[string]storedTouristClaim, len(refs))
	for rows.Next() {
		row, err := scanStoredTouristClaim(rows)
		if err != nil {
			return nil, err
		}
		out[row.Reference] = row
	}
	return out, rows.Err()
}

func touristClaimsReserved(ctx context.Context, tx pgx.Tx, refs []string, exceptReimbursement string) (bool, error) {
	var reserved bool
	err := tx.QueryRow(ctx, `SELECT
		EXISTS (SELECT 1 FROM payments.operator_reimbursement_claim
		        WHERE claim=ANY($1) AND NOT released AND reimbursement<>$2)
		OR EXISTS (SELECT 1 FROM payments.tourist_payout p WHERE p.claim=ANY($1)
		           AND (p.returned_at IS NULL OR (p.confirmed_at IS NOT NULL AND NOT EXISTS (
		               SELECT FROM payments.instruction a WHERE a.source=$4 AND a.message=$3 AND a.state='answered'
		                 AND a.reference=p.reversal_reference))))
		OR EXISTS (SELECT 1 FROM payments.payout_instruction
		           WHERE tourist_claim_reference=ANY($1) AND state IN ('queued','sent','settled'))`,
		refs, exceptReimbursement, paymentcontract.TouristReversalAction, Source).Scan(&reserved)
	return reserved, err
}

func touristPayoutConflict() error {
	return domain.NewConflict(domain.ReasonInvalidState, borderStatePointer,
		"The tourist claim has a conflicting payout. Reconcile the channel and bank records before proceeding.")
}

// A queued direct payout must be the sole reservation, including when a
// frozen batch from an earlier release is presented for signature or retry.
func queuedTouristPayout(ctx context.Context, tx pgx.Tx, pack *countrypack.Pack,
	row storedTouristClaim,
) (storedTouristPayout, error) {
	payout, err := lockTouristPayout(ctx, tx, row.Reference)
	if errors.Is(err, domain.ErrNotFound) {
		return storedTouristPayout{}, touristPayoutConflict()
	}
	if err != nil {
		return storedTouristPayout{}, err
	}
	claimed, err := directPayoutBlocked(ctx, tx, row)
	if err != nil {
		return storedTouristPayout{}, err
	}
	if claimed || payout.State != touristPayoutStateQueued || !touristPayoutReady(pack, row, payout) {
		return storedTouristPayout{}, touristPayoutConflict()
	}
	return payout, nil
}

// Earlier failures can have a queued payout with no recorded return. Do
// not let another batch reuse its bank ID while it awaits reconciliation.
func directPayoutBlocked(ctx context.Context, tx pgx.Tx, row storedTouristClaim) (bool, error) {
	ref := paymentcontract.TouristPaymentReference(row.Reference, row.PayoutAttempt)
	var blocked bool
	err := tx.QueryRow(ctx, `SELECT
		EXISTS (SELECT FROM payments.operator_reimbursement_claim WHERE claim=$1 AND NOT released)
		OR EXISTS (SELECT FROM payments.payout_instruction
		           WHERE tourist_claim_reference=$1 AND end_to_end_id=$2
		             AND state IN ('failed','recalled','unclaimed'))`,
		row.Reference, touristPayoutEndToEndID(ref)).Scan(&blocked)
	return blocked, err
}

func matchesTouristAttempt(row storedTouristClaim, payout storedTouristPayout, instruction storedPayoutInstruction) bool {
	ref := paymentcontract.TouristPaymentReference(row.Reference, row.PayoutAttempt)
	return payout.Attempt == row.PayoutAttempt && instruction.EndToEndID == touristPayoutEndToEndID(ref)
}

func directInstructionPayout(ctx context.Context, tx pgx.Tx, pack *countrypack.Pack,
	row storedTouristClaim, instruction storedPayoutInstruction,
) (storedTouristPayout, error) {
	payout, err := queuedTouristPayout(ctx, tx, pack, row)
	if err != nil {
		return storedTouristPayout{}, err
	}
	if payout.AmountMinor != instruction.AmountMinor || payout.PayoutAccountReference != instruction.PayoutAccountReference ||
		!matchesTouristAttempt(row, payout, instruction) {
		return storedTouristPayout{}, touristPayoutConflict()
	}
	return payout, nil
}

type lockedReimbursementLine struct {
	claim       storedTouristClaim
	amountMinor int64
}

// Operator batches contain one instruction. Lock all its lines before
// checking the owner, mode and state, even if the channel already has the file.
func lockReimbursementLines(ctx context.Context, tx pgx.Tx, row storedOperatorReimbursement,
) ([]lockedReimbursementLine, error) {
	lines, err := lockReimbursementMembers(ctx, tx, row)
	if err != nil {
		return nil, err
	}
	want := TouristClaimStateExitValidated
	if row.State == OperatorReimbursementStateConfirmed {
		want = TouristClaimStatePaid
	}
	refs := make([]string, len(lines))
	for i, line := range lines {
		if line.claim.PayoutMode != countrypack.TouristRefundPayoutOperator || line.claim.State != want {
			return nil, touristPayoutConflict()
		}
		refs[i] = line.claim.Reference
	}
	reserved, err := touristClaimsReserved(ctx, tx, refs, row.Reference)
	if err != nil {
		return nil, err
	}
	if reserved {
		return nil, touristPayoutConflict()
	}
	return lines, nil
}

// Cancellation also locks the members in claim order and verifies the
// frozen amounts. It must be able to remove an unsigned reservation even
// when another route owns a claim.
func lockReimbursementMembers(ctx context.Context, tx pgx.Tx, row storedOperatorReimbursement,
) ([]lockedReimbursementLine, error) {
	lines, err := loadOperatorReimbursementClaims(ctx, tx, row.Reference)
	if err != nil {
		return nil, err
	}
	refs := make([]string, len(lines))
	for i, line := range lines {
		refs[i] = line.Claim
	}
	claims, err := lockTouristClaims(ctx, tx, refs)
	if err != nil {
		return nil, err
	}
	total, err := operatorReimbursementTotal(lines)
	if err != nil || total != row.TotalMinor {
		return nil, touristPayoutConflict()
	}
	locked := make([]lockedReimbursementLine, len(lines))
	for i, line := range lines {
		claim := claims[line.Claim]
		if claim.OperatorPrincipal != row.SubmittedBy ||
			claim.Currency != row.Currency || claim.FractionalDigits != row.FractionalDigits {
			return nil, touristPayoutConflict()
		}
		locked[i] = lockedReimbursementLine{claim: claim, amountMinor: line.AmountMinor}
	}
	return locked, nil
}

func lockDirectClaims(ctx context.Context, tx pgx.Tx,
	instructions []storedPayoutInstruction,
) (map[string]storedTouristClaim, error) {
	var refs []string
	for _, instruction := range instructions {
		if instruction.TouristClaimReference != "" {
			refs = append(refs, instruction.TouristClaimReference)
		}
	}
	if len(refs) == 0 {
		return nil, nil
	}
	return lockTouristClaims(ctx, tx, refs)
}

func guardTouristSend(ctx context.Context, tx pgx.Tx, pack *countrypack.Pack,
	instructions []storedPayoutInstruction,
) error {
	claims, err := lockDirectClaims(ctx, tx, instructions)
	if err != nil {
		return err
	}
	var accounts []string
	for _, instruction := range instructions {
		switch {
		case instruction.OperatorReimbursementReference != "":
			err = guardOperatorSend(ctx, tx, instruction)
		case instruction.TouristClaimReference != "":
			_, err = directInstructionPayout(ctx, tx, pack, claims[instruction.TouristClaimReference], instruction)
		case instruction.VerificationDepositReference != "":
			continue
		}
		if err != nil {
			return err
		}
		accounts = append(accounts, instruction.PayoutAccountReference)
	}
	slices.Sort(accounts)
	for _, account := range slices.Compact(accounts) {
		if _, err := lockTouristPayoutDestinationAccount(ctx, tx, account); err != nil {
			return err
		}
	}
	return nil
}

func guardOperatorSend(ctx context.Context, tx pgx.Tx, instruction storedPayoutInstruction) error {
	row, err := loadOperatorReimbursement(ctx, tx, instruction.OperatorReimbursementReference, true)
	if err != nil {
		return err
	}
	if row.State != OperatorReimbursementStatePending || row.TotalMinor != instruction.AmountMinor ||
		row.PayoutAccountReference != instruction.PayoutAccountReference ||
		instruction.EndToEndID != operatorReimbursementEndToEndID(row.Reference) {
		return touristPayoutConflict()
	}
	_, err = lockReimbursementLines(ctx, tx, row)
	return err
}
