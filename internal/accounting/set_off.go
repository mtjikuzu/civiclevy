package accounting

import (
	"context"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/accounting/allocation"
	"github.com/mtjikuzu/civiclevy/internal/accounting/calc"
	"github.com/mtjikuzu/civiclevy/internal/audit"
	"github.com/mtjikuzu/civiclevy/internal/clock"
	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/domain"
	"github.com/mtjikuzu/civiclevy/internal/paymentcontract"
)

const setOffKind = "set_off"

// Approve sets off debts and raises the net payable in one transaction.
// It returns the child reference only when a set-off was posted.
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
	key := instructionKey{paymentcontract.Source, refundApproved, in.RefundReference}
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
	post := refundApproval{poster: journalPoster{service, s.Pack, clock.NewFixedClock(at)},
		tx: tx, root: root, reference: key.reference, eventID: eventID, reserved: amount}
	err = service.DispatchMovement(ctx, MovementInstruction{Kind: refundKind, Source: paymentcontract.Source, refund: &post})
	if reason, ok := errors.AsType[refundRefusal](err); ok {
		return refuse(reason.Error())
	}
	if err != nil {
		return "", err
	}
	return post.child.reference, s.PublishReady(ctx, tx, eventID, at, post.ready)
}

type refundApproval struct {
	poster                           journalPoster
	tx                               pgx.Tx
	root, child                      refundRequest
	reference, eventID, childVoucher string
	reserved                         domain.Money
	credits                          []refundPart
	payable                          []postingPart
	plan                             allocation.SetOffPlan
	ready                            RefundReady
}

// SetOffHandler accepts only Accounting's internal instruction after Payments
// authority, refund identity and amount have been checked.
func SetOffHandler() MovementHandler {
	return MovementHandler{Kind: setOffKind, Handle: func(ctx context.Context, in MovementInstruction) error {
		if in.refund == nil {
			return domain.ErrMalformedPayload
		}
		return in.refund.setOff(ctx)
	}}
}

func (p *refundApproval) setOff(ctx context.Context) error {
	ids, err := p.lockAccounts(ctx)
	if err != nil {
		return err
	}
	p.credits, err = activeRefundParts(ctx, p.tx, p.reference, p.root.account)
	if err != nil {
		return err
	}
	if err := p.validateCredits(); err != nil {
		return err
	}
	at := p.poster.clock.Now()
	if err := bringQueuedRecalculations(ctx, p.tx, p.poster.pack, at, ids, false); err != nil {
		return err
	}
	policy := p.poster.pack.Accounting.SetOff
	order, err := calc.ParseSetOffOrder(policy.EffectiveOrder())
	if err != nil {
		return err
	}
	planInstalments, err := calc.ParseSetOffPlanInstalments(policy.EffectivePlanInstalments())
	if err != nil {
		return err
	}
	tailFirst := planInstalments == calc.SetOffPlanInstalmentsTailFirst
	open, targets, err := p.debts(ctx, ids, tailFirst)
	if err != nil {
		return err
	}
	holds, err := p.holds(ctx, ids)
	if err != nil {
		return err
	}
	statuteBarred, err := p.statuteBarPolicy(policy, at)
	if err != nil {
		return err
	}
	p.plan, err = allocation.SetOff(open, holds, p.reserved, allocation.SetOffPolicy{
		AccountOrder: policy.AccountOrder, ExcludedHolds: policy.ExcludedHolds,
		WithinAccount: p.poster.allocationOrder(), OldestDueFirst: order == calc.SetOffOrderOldestDueFirst,
		StatuteBarred: statuteBarred, PlanInstalmentsTailFirst: tailFirst,
	})
	if err != nil {
		return err
	}
	spend := p.root.minor - p.plan.Residual.MinorUnits()
	debits, err := p.consume(ctx, spend)
	if err != nil || spend == 0 {
		return err
	}
	return p.postPlan(ctx, spend, targets, debits)
}

func (p *refundApproval) statuteBarPolicy(policy countrypack.SetOffPolicy, at time.Time) (func(allocation.Component) (bool, error), error) {
	if !policy.SkipStatuteBarred {
		return nil, nil
	}
	day, err := p.poster.pack.LocalDay(at)
	if err != nil {
		return nil, err
	}
	years := p.poster.pack.Accounting.WriteOffs.LimitationYears()
	return func(c allocation.Component) (bool, error) {
		return calc.StatuteBarred(c.DueDate, day, years)
	}, nil
}

func (p *refundApproval) postPlan(ctx context.Context, spend int64, targets map[string]setOffTarget, parts []postingPart) error {
	if err := p.startChild(ctx, spend); err != nil {
		return err
	}
	for _, item := range p.plan.Allocations {
		target := targets[item.LiabilityReference]
		parts = append(parts, postingPart{Amount: item.Amount, TaxType: target.taxType,
			Component: item.Component, Credit: target.credit})
	}
	if err := p.postJournal(ctx, setOffKind, accountingSource, p.childVoucher, parts); err != nil {
		return err
	}
	if err := p.child.update(ctx, p.tx, completedState); err != nil {
		return err
	}
	return p.history(ctx, approvedState, completedState, 2)
}

func (p *refundApproval) history(ctx context.Context, previous, next string, revision int) error {
	return audit.NewWriter(p.poster.clock).WriteLocalHistory(ctx, p.tx, audit.HistoryRecord{
		Target: p.child.reference, TargetKind: requestTarget, TargetRevision: revision, PreviousRevision: revision - 1,
		PreviousState: previous, NextState: next, Action: "set_off_" + next,
		Actor: accountingSource, Channel: audit.ChannelService, Outcome: audit.OutcomeSuccess,
		CorrelationReference: p.eventID, BasisReference: p.root.reference,
		Metadata: map[string]any{voucherNumberKey: p.childVoucher, packVersionKey: p.poster.pack.Edition},
	})
}

// Check every grant before bringing charges up to date or writing either journal.
func (p *refundApproval) validateCredits() error {
	var total int64
	for _, c := range p.credits {
		if c.refundHeld {
			return refundRefusal("refund_hold_active")
		}
		total += c.amount
	}
	if total != p.root.minor {
		return refundRefusal("reservation_unknown")
	}
	return nil
}

// Each reservation is consumed once. A single grant may fund both journals,
// so verify its total spend only after both have posted under the account locks.
func (p *refundApproval) consume(ctx context.Context, spend int64) ([]postingPart, error) {
	reservations := CreditReservations{Clock: p.poster.clock, Actor: accountingSource}
	var debits []postingPart
	for _, c := range p.credits {
		if err := reservations.closeReservation(ctx, p.tx, c.creditReservation, c.Revision, reservationConsumed); err != nil {
			return nil, err
		}
		take := min(c.amount, spend)
		var err error
		debits, err = p.appendDebit(debits, c, take)
		if err != nil {
			return nil, err
		}
		p.payable, err = p.appendDebit(p.payable, c, c.amount-take)
		if err != nil {
			return nil, err
		}
		spend -= take
	}
	return debits, nil
}

func (p *refundApproval) appendDebit(parts []postingPart, c refundPart, minor int64) ([]postingPart, error) {
	if minor == 0 {
		return parts, nil
	}
	amount, err := packMoney(p.poster.pack, minor)
	if err != nil {
		return nil, err
	}
	return append(parts, postingPart{Amount: amount, TaxType: c.taxType,
		Debit: postingTarget{AccountID: c.accountID, CreditID: c.creditID}}), nil
}
