package accounting

import (
	"context"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/accounting/allocation"
	"github.com/mtjikuzu/civiclevy/internal/audit"
	"github.com/mtjikuzu/civiclevy/internal/clock"
	"github.com/mtjikuzu/civiclevy/internal/domain"
	"github.com/mtjikuzu/civiclevy/internal/paymentcontract"
)

const setOffKind = "set_off"

// Approve applies the mandatory set-off and returns the child request reference.
// An empty result means no voucher was needed or the instruction was refused.
func (s RefundReservations) Approve(ctx context.Context, service *Service, eventID string, in *paymentcontract.RefundAmount) (string, error) {
	if eventID == "" || in == nil || !paymentcontract.Valid(in) {
		return "", domain.ErrMalformedPayload
	}
	var child string
	err := s.Store.WithTx(ctx, func(ctx context.Context, tx pgx.Tx) error {
		var err error
		child, err = s.applyApproval(ctx, tx, service, eventID, in)
		return err
	})
	if err != nil {
		return "", err
	}
	return child, nil
}

func (s RefundReservations) applyApproval(ctx context.Context, tx pgx.Tx, service *Service, eventID string, in *paymentcontract.RefundAmount) (string, error) {
	root, err := lockRefund(ctx, tx, in.RefundReference)
	if err != nil {
		return "", err
	}
	at := s.Clock.Now().UTC().Truncate(time.Microsecond)
	key := instructionKey{paymentcontract.Source, "refund_approved", in.RefundReference}
	refuse := func(reason string) (string, error) {
		return "", key.refuse(ctx, tx, eventID, reason, refundKind, at, s.PublishRefusal)
	}
	amount, err := s.Pack.Money(in.Amount)
	if err != nil {
		return refuse("amount_scale_invalid")
	}
	child, applied, err := previousSetOff(ctx, tx, root.id)
	if err != nil {
		return "", err
	}
	switch {
	case applied && amount.MinorUnits() != root.minor:
		return refuse("instruction_reference_conflict")
	case applied:
		return child, nil
	case root.state != approvedState:
		return refuse("reservation_unknown")
	case amount.MinorUnits() != root.minor:
		return refuse("refund_amount_mismatch")
	}
	post := setOffPosting{poster: journalPoster{service, s.Pack, clock.NewFixedClock(at)},
		tx: tx, root: root, reference: key.reference, eventID: eventID, reserved: amount}
	err = service.DispatchMovement(ctx, MovementInstruction{Kind: setOffKind, Source: accountingSource, setOff: &post})
	if err != nil {
		return "", err
	}
	return post.child.reference, post.recordResult(ctx)
}

type setOffPosting struct {
	poster                      journalPoster
	tx                          pgx.Tx
	root, child                 refundRequest
	reference, eventID, voucher string
	reserved                    domain.Money
}

// SetOffHandler accepts only Accounting's internal instruction after Payments
// authority, refund identity and amount have been checked.
func SetOffHandler() MovementHandler {
	return MovementHandler{Kind: setOffKind, Handle: func(ctx context.Context, in MovementInstruction) error {
		if in.setOff == nil {
			return domain.ErrMalformedPayload
		}
		return in.setOff.post(ctx)
	}}
}

func (p *setOffPosting) post(ctx context.Context) error {
	ids, err := p.lockAccounts(ctx)
	if err != nil {
		return err
	}
	at := p.poster.clock.Now()
	if err := bringQueuedRecalculations(ctx, p.tx, p.poster.pack, at, ids, false); err != nil {
		return err
	}
	open, targets, err := p.debts(ctx, ids)
	if err != nil {
		return err
	}
	holds, err := p.holds(ctx, ids)
	if err != nil {
		return err
	}
	policy := p.poster.pack.Accounting.SetOff
	plan, err := allocation.SetOff(open, holds, p.reserved, allocation.SetOffPolicy{
		AccountOrder: policy.AccountOrder, ExcludedHolds: policy.ExcludedHolds,
		WithinAccount: p.poster.allocationOrder(),
	})
	if err != nil || len(plan.Allocations) == 0 {
		return err
	}
	credits, err := activeRefundParts(ctx, p.tx, p.reference, p.root.account)
	if err != nil {
		return err
	}
	return p.postPlan(ctx, plan, targets, credits)
}

func (p *setOffPosting) postPlan(ctx context.Context, plan allocation.SetOffPlan, targets map[string]setOffTarget, credits []refundPart) error {
	spend := p.root.minor - plan.Residual.MinorUnits()
	day, err := p.poster.pack.LocalDay(p.poster.clock.Now())
	if err != nil {
		return err
	}
	if err := p.startChild(ctx, spend); err != nil {
		return err
	}
	debits, err := p.consume(ctx, credits, spend)
	if err != nil {
		return err
	}
	parts := debits
	for _, item := range plan.Allocations {
		target := targets[item.LiabilityReference]
		parts = append(parts, postingPart{Amount: item.Amount, TaxType: target.taxType,
			Component: item.Component, Credit: target.credit})
	}
	entry := postingEntry{MovementInstruction: MovementInstruction{Kind: setOffKind, Source: accountingSource},
		BusinessReference: p.reference, EffectiveOn: day, Parts: parts}
	_, err = p.poster.postJournal(ctx, p.tx, journalRequest{Actor: accountingSource, Office: p.root.office,
		Correlation: p.eventID, Voucher: p.voucher, Entries: []postingEntry{entry}})
	if err != nil {
		return err
	}
	for i, debit := range debits {
		c := credits[i]
		c.amount = debit.Amount.MinorUnits()
		if err := c.checkSpend(ctx, p.tx, c.spent); err != nil {
			return err
		}
	}
	if err := p.child.update(ctx, p.tx, completedState); err != nil {
		return err
	}
	return p.history(ctx, approvedState, completedState, 2)
}

func (p *setOffPosting) history(ctx context.Context, previous, next string, revision int) error {
	return audit.NewWriter(p.poster.clock).WriteLocalHistory(ctx, p.tx, audit.HistoryRecord{
		Target: p.child.reference, TargetKind: requestTarget, TargetRevision: revision, PreviousRevision: revision - 1,
		PreviousState: previous, NextState: next, Action: "set_off_" + next,
		Actor: accountingSource, Channel: audit.ChannelService, Outcome: audit.OutcomeSuccess,
		CorrelationReference: p.eventID, BasisReference: p.root.reference,
		Metadata: map[string]any{"voucher_number": p.voucher, packVersionKey: p.poster.pack.Edition},
	})
}

// Free only the credit debited by this journal. Reservation lifetimes are
// immutable, so the last, partially used grant retains its unspent balance
// under the same refund reference in a new reservation at the posting instant.
func (p *setOffPosting) consume(ctx context.Context, credits []refundPart, spend int64) ([]postingPart, error) {
	var total int64
	for _, c := range credits {
		total += c.amount
	}
	if total != p.root.minor {
		return nil, domain.ErrConflict
	}
	reservations := CreditReservations{Clock: p.poster.clock, Actor: accountingSource}
	var parts []postingPart
	for _, c := range credits {
		take := min(c.amount, spend)
		if err := c.apply(ctx, p.tx, reservations, take); err != nil {
			return nil, err
		}
		amount, err := packMoney(p.poster.pack, take)
		if err != nil {
			return nil, err
		}
		parts = append(parts, postingPart{Amount: amount, TaxType: c.taxType,
			Debit: postingTarget{AccountID: c.accountID, CreditID: c.creditID}})
		spend -= take
		if spend == 0 {
			break
		}
	}
	return parts, nil
}

func (c refundPart) apply(ctx context.Context, tx pgx.Tx, s CreditReservations, take int64) error {
	if take == c.amount {
		return s.closeReservation(ctx, tx, c.creditReservation, c.Revision, reservationConsumed)
	}
	if err := s.closeReservation(ctx, tx, c.creditReservation, c.Revision, reservationReleased); err != nil {
		return err
	}
	result, err := s.Reserve(ctx, tx, c.creditID, "refund_residual", c.reference, c.amount-take)
	if result.Refusal != "" {
		return domain.ErrConflict
	}
	return err
}
