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
	rows, _ := s.store.Query(ctx, `SELECT c.reference FROM payments.refund_claim c
		JOIN payments.payout_account a ON a.reference = c.payout_account_reference
		WHERE c.reference = ANY($1) AND a.state = $2 ORDER BY c.reference`,
		refs, PayoutAccountStateCoolingOff)
	claims, err := pgx.CollectRows(rows, pgx.RowTo[string])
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

type closedCoolingPause struct {
	Claim    string
	Reason   string
	OpenedAt time.Time
	ClosedAt time.Time
}

// closeCoolingPauses ends the cooling pauses of the claims bound to an account
// that has just been activated, so their clocks run again from that day.
func (s *PayoutAccountService) closeCoolingPauses(ctx context.Context, tx pgx.Tx,
	account string, run JobRun, at time.Time,
) error {
	rows, _ := tx.Query(ctx, `UPDATE `+refundClockPauseTable+` p SET closed_at = $3
		FROM payments.refund_claim c
		WHERE c.reference = p.claim_reference AND c.payout_account_reference = $1
		  AND p.reason = $2 AND p.closed_at IS NULL
		RETURNING p.claim_reference, p.reason, p.opened_at, p.closed_at`,
		account, payoutCoolingPauseReason, at.UTC().Truncate(time.Microsecond))
	closed, err := pgx.CollectRows(rows, pgx.RowToStructByPos[closedCoolingPause])
	if err != nil {
		return err
	}
	jobRun := strconv.FormatInt(run.ID, 10)
	for _, row := range closed {
		opened, closedAt := row.OpenedAt.UTC(), row.ClosedAt.UTC()
		before := RefundClockPause{Reason: row.Reason, OpenedAt: opened}
		if err := writeRefundClockPauseHistory(ctx, tx, refundClockHistoryChange{
			claim: row.Claim, action: refundClockPauseClosedAction,
			pause:    RefundClockPause{Reason: row.Reason, OpenedAt: opened, ClosedAt: &closedAt},
			previous: &before, pack: s.pack.Edition, at: at, jobRun: jobRun,
			correlation: "payments-job-" + jobRun,
		}); err != nil {
			return err
		}
	}
	return nil
}
