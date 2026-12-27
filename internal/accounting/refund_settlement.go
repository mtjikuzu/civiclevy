package accounting

import (
	"context"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/audit"
	"github.com/mtjikuzu/civiclevy/internal/clock"
	"github.com/mtjikuzu/civiclevy/internal/domain"
	"github.com/mtjikuzu/civiclevy/internal/paymentcontract"
)

// Disburse consumes Payments' confirmation of a paid refund.
func (s RefundReservations) Disburse(ctx context.Context, service *Service, eventID string, in *paymentcontract.RefundDisbursed) error {
	if eventID == "" || in == nil || !paymentcontract.Valid(in) {
		return domain.ErrMalformedPayload
	}
	return s.Store.WithTx(ctx, func(ctx context.Context, tx pgx.Tx) error {
		return s.applyDisbursement(ctx, tx, service, eventID, in)
	})
}

func (s RefundReservations) applyDisbursement(ctx context.Context, tx pgx.Tx, service *Service, eventID string, in *paymentcontract.RefundDisbursed) error {
	key := instructionKey{paymentcontract.Source, "refund_disbursed", in.RefundReference}
	root, err := lockRefund(ctx, tx, key.reference)
	if err != nil {
		return err
	}
	payable, err := settlementPayable(ctx, tx, key)
	if err != nil {
		return err
	}
	at := s.Clock.Now().UTC().Truncate(time.Microsecond)
	refuse := func(reason string) error {
		return key.refuse(ctx, tx, eventID, reason, refundKind, at, s.PublishRefusal)
	}
	amount, err := s.Pack.Money(in.Amount)
	if err != nil {
		return refuse("amount_scale_invalid")
	}
	digest := paidRefundDigest(key.reference, s.Pack.Currency, amount.MinorUnits(), in.BankAccount)
	switch {
	case payable.digest == digest:
		return nil
	case payable.digest != "":
		return refuse("instruction_reference_conflict")
	case payable.state != payableRaised || root.state != approvedState:
		return refuse("reservation_unknown")
	case payable.minor != amount.MinorUnits():
		return refuse("refund_amount_mismatch")
	}

	post := refundSettlement{poster: journalPoster{service, s.Pack, clock.NewFixedClock(at)}, tx: tx,
		root: root, key: key, revision: payable.revision, eventID: eventID,
		part: postingPart{Amount: amount, BankAccount: in.BankAccount}}
	if err := service.DispatchMovement(ctx, MovementInstruction{Kind: refundKind, Source: key.source, settlement: &post}); err != nil {
		return err
	}
	if err := key.recordApplied(ctx, tx, digest, post.journal.ID, at); err != nil {
		return err
	}
	return s.PublishSettled(ctx, tx, eventID, at, RefundJournal{
		PaymentReply:    PaymentReply{domain.VersionOne("RefundSettled")},
		RefundReference: key.reference, JournalReference: post.journal.Reference,
	})
}

type refundSettlement struct {
	poster   journalPoster
	tx       pgx.Tx
	root     refundRequest
	key      instructionKey
	revision int
	eventID  string
	part     postingPart
	journal  postedJournal
}

func (p *refundSettlement) post(ctx context.Context) error {
	at := p.poster.clock.Now()
	day, err := p.poster.pack.LocalDay(at)
	if err != nil {
		return err
	}
	entry := postingEntry{MovementInstruction: MovementInstruction{Kind: refundKind, Source: p.key.source},
		BusinessReference: refundEntryReference(p.key.message, p.key.reference), EffectiveOn: day, Parts: []postingPart{p.part}}
	p.journal, err = p.poster.postJournal(ctx, p.tx, journalRequest{Actor: paymentcontract.Source, Office: p.root.office,
		Correlation: p.eventID, Entries: []postingEntry{entry}})
	if err != nil {
		return err
	}
	if err := p.settlePayable(ctx); err != nil {
		return err
	}
	if err := p.root.change(ctx, p.tx, completedState, p.eventID, at); err != nil {
		return err
	}
	return audit.NewWriter(p.poster.clock).WriteLocalHistory(ctx, p.tx, audit.HistoryRecord{
		Target: p.key.reference, TargetKind: "refund_payable", TargetRevision: p.revision + 1,
		PreviousRevision: p.revision, PreviousState: payableRaised, NextState: "settled", Action: "refund_payable_settled",
		Actor: paymentcontract.Source, Channel: audit.ChannelService, Outcome: audit.OutcomeSuccess,
		CorrelationReference: p.eventID, BasisReference: p.journal.Reference,
	})
}
