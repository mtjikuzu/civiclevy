package accounting

import (
	"context"
	"strings"

	"github.com/mtjikuzu/civiclevy/internal/accounting/allocation"
	"github.com/mtjikuzu/civiclevy/internal/audit"
	"github.com/mtjikuzu/civiclevy/internal/domain"
	"github.com/mtjikuzu/civiclevy/internal/paymentcontract"
)

const (
	payableRaised       = "raised"
	refundApproved      = "refund_approved"
	refundDisbursed     = "refund_disbursed"
	refundPayableTarget = "refund_payable"
)

// RefundHandler owns both legs of a refund. Only approval spends taxpayer credit.
func RefundHandler() MovementHandler {
	return MovementHandler{Kind: refundKind, Handle: func(ctx context.Context, in MovementInstruction) error {
		if in.resolution != nil {
			return in.resolution.disburse(ctx)
		}
		if in.refund == nil {
			return domain.ErrMalformedPayload
		}
		return in.refund.approve(ctx)
	}}
}

func (p *refundApproval) approve(ctx context.Context) error {
	err := p.poster.service.DispatchMovement(ctx, MovementInstruction{Kind: setOffKind, Source: accountingSource, refund: p})
	if err != nil {
		return err
	}
	requests := Requests{pack: p.poster.pack}
	voucher, err := requests.submissionVoucher(ctx, p.tx, Request{Kind: refundKind}, p.poster.clock.Now())
	if err != nil {
		return err
	}
	setOffs, err := appliedSetOffs(p.plan.Allocations)
	if err != nil {
		return err
	}
	p.ready = RefundReady{
		PaymentReply: PaymentReply{domain.VersionOne("RefundReady")}, RefundReference: p.reference,
		NetResidual: p.plan.Residual.String(), SetOffs: setOffs, VoucherNumber: voucher,
	}
	next := completedState
	if p.plan.Residual.MinorUnits() > 0 {
		if err := p.raisePayable(ctx); err != nil {
			return err
		}
		// The open root keeps the taxpayer lock until the payable is resolved.
		next = approvedState
	}
	for _, c := range p.credits {
		if err := c.checkSpend(ctx, p.tx, c.spent); err != nil {
			return err
		}
	}
	if err := p.recordResult(ctx, next); err != nil {
		return err
	}
	return audit.NewWriter(p.poster.clock).WriteLocalHistory(ctx, p.tx, audit.HistoryRecord{
		Target: p.root.reference, TargetKind: requestTarget, TargetRevision: p.root.revision + 1,
		PreviousRevision: p.root.revision, PreviousState: p.root.state, NextState: next, Action: "refund_" + next,
		Actor: paymentcontract.Source, Channel: audit.ChannelService, Outcome: audit.OutcomeSuccess,
		CorrelationReference: p.eventID, Metadata: map[string]any{voucherNumberKey: voucher, "net_residual": p.ready.NetResidual},
	})
}

func (p *refundApproval) raisePayable(ctx context.Context) error {
	if err := p.postJournal(ctx, refundKind, paymentcontract.Source, p.ready.VoucherNumber, p.payable); err != nil {
		return err
	}
	if err := p.insertPayable(ctx); err != nil {
		return err
	}
	record := payableHistory(p.reference, p.eventID, p.root.reference, "", payableRaised, 1)
	record.Metadata = map[string]any{voucherNumberKey: p.ready.VoucherNumber, amountMinorKey: p.plan.Residual.MinorUnits()}
	return audit.NewWriter(p.poster.clock).WriteLocalHistory(ctx, p.tx, record)
}

func payableHistory(reference, eventID, basis, previous, next string, revision int) audit.HistoryRecord {
	return audit.HistoryRecord{
		Target: reference, TargetKind: refundPayableTarget, TargetRevision: revision, PreviousRevision: revision - 1,
		PreviousState: previous, NextState: next, Action: "refund_payable_" + next,
		Actor: paymentcontract.Source, Channel: audit.ChannelService, Outcome: audit.OutcomeSuccess,
		CorrelationReference: eventID, BasisReference: basis,
	}
}

func (p *refundApproval) postJournal(ctx context.Context, kind, source, voucher string, parts []postingPart) error {
	day, err := p.poster.pack.LocalDay(p.poster.clock.Now())
	if err != nil {
		return err
	}
	ref := p.reference
	if kind == refundKind {
		ref = refundEntryReference(refundApproved, ref)
	}
	entry := postingEntry{MovementInstruction: MovementInstruction{Kind: kind, Source: source},
		BusinessReference: ref, EffectiveOn: day, Parts: parts}
	_, err = p.poster.postJournal(ctx, p.tx, journalRequest{Actor: domain.PrincipalID(source), Office: p.root.office,
		Correlation: p.eventID, Voucher: voucher, Entries: []postingEntry{entry}})
	return err
}

// Both legs share the refund movement kind. Keep plain approval references
// and qualify any that could otherwise be mistaken for a settlement key.
func refundEntryReference(message, ref string) string {
	if message == refundApproved && !strings.Contains(ref, ":") {
		return ref
	}
	return message + ":" + ref
}

// Payments receives one total per liability in order of first allocation,
// even when principal and charges were cleared in different tiers.
func appliedSetOffs(items []allocation.Allocation) ([]paymentcontract.LiabilityAmount, error) {
	totals := make(map[string]domain.Money)
	out := make([]paymentcontract.LiabilityAmount, 0, len(items))
	for _, item := range items {
		ref := item.LiabilityReference
		total, seen := totals[ref]
		if !seen {
			out = append(out, paymentcontract.LiabilityAmount{LiabilityReference: ref})
			totals[ref] = item.Amount
			continue
		}
		sum, err := total.Add(item.Amount)
		if err != nil {
			return nil, err
		}
		totals[ref] = sum
	}
	for i, item := range out {
		out[i].Amount = totals[item.LiabilityReference].String()
	}
	return out, nil
}
