package payments

import (
	"context"
	"errors"
	"strconv"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/domain"
)

// payoutCoolingPauseReason is the refund clock pause reason for a claim whose
// destination account is still cooling off.
const payoutCoolingPauseReason = string(domain.ReasonPayoutAccountCoolingOff)

// pauseOnCoolingRefusal stops the clock of every listed claim whose
// destination is still cooling after a batch was refused for that reason. The
// refusal itself is left unchanged. The pause is recorded after the refused
// transaction rolled back, so the refusal still stores no batch.
func (s *PayoutBatchService) pauseOnCoolingRefusal(ctx context.Context, refs []string, cause error) error {
	refusal, ok := errors.AsType[*domain.Error](cause)
	if !ok || refusal.Reason() != domain.ReasonPayoutAccountCoolingOff {
		return cause
	}
	claims, err := s.claimsCoolingOff(ctx, refs)
	if err != nil {
		return err
	}
	clocks := NewRefundClockService(RefundClockDeps{Store: s.store, Pack: s.pack, Clock: s.clock})
	for _, claim := range claims {
		if _, err := clocks.OpenPause(ctx, OpenRefundClockPause{
			ClaimReference: claim, Reason: payoutCoolingPauseReason,
		}); err != nil {
			return err
		}
	}
	return cause
}

func (s *PayoutBatchService) claimsCoolingOff(ctx context.Context, refs []string) ([]string, error) {
	rows, err := s.store.Query(ctx, `SELECT c.reference FROM payments.refund_claim c
		JOIN payments.payout_account a ON a.reference = c.payout_account_reference
		WHERE c.reference = ANY($1) AND a.state = $2 ORDER BY c.reference`,
		refs, PayoutAccountStateCoolingOff)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var claims []string
	for rows.Next() {
		var claim string
		if err := rows.Scan(&claim); err != nil {
			return nil, err
		}
		claims = append(claims, claim)
	}
	return claims, rows.Err()
}

// closeCoolingPauses ends the cooling pauses of the claims bound to an account
// that has just been activated, so their clocks run again from that day.
func (s *PayoutAccountService) closeCoolingPauses(ctx context.Context, tx pgx.Tx,
	account string, run JobRun, at time.Time,
) error {
	open, err := lockCoolingPauses(ctx, tx, account)
	if err != nil {
		return err
	}
	jobRun := strconv.FormatInt(run.ID, 10)
	for _, row := range open {
		updated, closed, err := closeRefundClockPause(ctx, tx, row.ID, at)
		if err != nil {
			return err
		}
		if !closed {
			continue
		}
		before := RefundClockPause{Reason: row.Reason, OpenedAt: row.OpenedAt}
		if err := writeRefundClockPauseHistory(ctx, tx, refundClockHistoryChange{
			claim: row.ClaimReference, action: refundClockPauseClosedAction, pause: updated,
			previous: &before, pack: s.pack.Edition, at: at, jobRun: jobRun,
			correlation: "payments-job-" + jobRun,
		}); err != nil {
			return err
		}
	}
	return nil
}

func lockCoolingPauses(ctx context.Context, tx pgx.Tx, account string) ([]openPauseRow, error) {
	rows, err := tx.Query(ctx, `SELECT p.id, p.claim_reference, p.reason, p.opened_at
		FROM `+refundClockPauseTable+` p
		JOIN payments.refund_claim c ON c.reference = p.claim_reference
		WHERE c.payout_account_reference = $1 AND p.reason = $2 AND p.closed_at IS NULL
		ORDER BY p.id FOR UPDATE OF p`, account, payoutCoolingPauseReason)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var open []openPauseRow
	for rows.Next() {
		var row openPauseRow
		if err := rows.Scan(&row.ID, &row.ClaimReference, &row.Reason, &row.OpenedAt); err != nil {
			return nil, err
		}
		row.OpenedAt = row.OpenedAt.UTC()
		open = append(open, row)
	}
	return open, rows.Err()
}
