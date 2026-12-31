package payments

import (
	"context"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/audit"
	"github.com/mtjikuzu/civiclevy/internal/clock"
	"github.com/mtjikuzu/civiclevy/internal/delivery"
	"github.com/mtjikuzu/civiclevy/internal/domain"
)

const refundClaimPaidAction = "refund_claim_paid"

// RefundSettlementConsumer marks a queued refund claim paid once Accounting
// confirms the refund payable settled.
type RefundSettlementConsumer struct {
	db        *Store
	clock     clock.Clock
	writer    *audit.Writer
	confirmer RefundSettlementConfirmer
}

// NewRefundSettlementConsumer builds the refund settlement consumer.
func NewRefundSettlementConsumer(db *Store, c clock.Clock,
	confirmer ...RefundSettlementConfirmer,
) *RefundSettlementConsumer {
	if c == nil {
		c = clock.RealClock{}
	}
	var settlementConfirmer RefundSettlementConfirmer
	if len(confirmer) > 0 {
		settlementConfirmer = confirmer[0]
	}
	return &RefundSettlementConsumer{db: db, clock: c, writer: audit.NewWriter(c),
		confirmer: settlementConfirmer}
}

func (c *RefundSettlementConsumer) ready() error {
	if c == nil || c.db == nil || c.clock == nil || c.writer == nil {
		return domain.ErrUnavailable
	}
	return nil
}

// Consume handles one Accounting refund_settled event. A missing or already
// paid claim is acknowledged without a change.
func (c *RefundSettlementConsumer) Consume(ctx context.Context, event delivery.Event) error {
	if err := c.ready(); err != nil {
		return err
	}
	reference, err := decodeRefundSettledEvent(event)
	if err != nil {
		return err
	}
	return c.db.WithTx(ctx, func(ctx context.Context, tx pgx.Tx) error {
		return c.apply(ctx, tx, reference, event.ID)
	})
}

func (c *RefundSettlementConsumer) apply(ctx context.Context, tx pgx.Tx,
	reference, eventID string,
) error {
	before, err := lockRefundClaim(ctx, tx, reference)
	if errors.Is(err, domain.ErrNotFound) {
		return nil
	}
	if err != nil {
		return err
	}
	if before.State != RefundClaimStateQueued {
		return confirmClosureRefund(ctx, c.confirmer, before)
	}
	after := before
	after.State = RefundClaimStatePaid
	after.Revision++
	if err := updateRefundClaim(ctx, tx, after); err != nil {
		return err
	}
	notice, err := refundSettlementNotice(ctx, tx, before)
	if err != nil {
		return err
	}
	at := c.clock.Now().UTC().Truncate(time.Microsecond)
	if err := publishRefundSettledNotified(ctx, tx, after, notice, at); err != nil {
		return err
	}
	if err := markPayoutInstructionAnswered(ctx, tx, reference, eventID, at,
		payoutRefundDisbursedAction); err != nil {
		return err
	}
	record := audit.HistoryRecord{
		Target: after.Reference, TargetKind: refundClaimKind, TargetRevision: after.Revision,
		PreviousRevision: before.Revision, Action: refundClaimPaidAction,
		Actor: domain.PrincipalID(accountingActor), Channel: audit.ChannelService,
		Outcome: audit.OutcomeSuccess, PreviousState: before.State, NextState: after.State,
		TaxpayerReference:    after.TaxpayerReference,
		ChangedFields:        []string{instructionStateField, refundFundingRevision},
		CorrelationReference: eventID,
	}
	if err := WriteHistory(ctx, tx, c.writer, HistoryChange{
		Record: record, Before: before, After: after,
	}); err != nil {
		return err
	}
	return confirmClosureRefund(ctx, c.confirmer, after)
}
