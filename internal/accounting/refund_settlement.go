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
	key := instructionKey{paymentcontract.Source, refundDisbursed, in.RefundReference}
	post, err := s.lockResolution(ctx, tx, service, key, eventID)
	if err != nil {
		return err
	}
	at := post.poster.clock.Now()
	payable := post.payable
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
	case payable.state != payableRaised || post.root.state != approvedState:
		return refuse("reservation_unknown")
	case payable.minor != amount.MinorUnits():
		return refuse("refund_amount_mismatch")
	}

	post.part = postingPart{Amount: amount, BankAccount: in.BankAccount}
	if err := service.DispatchMovement(ctx, MovementInstruction{Kind: refundKind, Source: key.source, resolution: post}); err != nil {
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

type refundResolution struct {
	poster  journalPoster
	tx      pgx.Tx
	root    refundRequest
	key     instructionKey
	payable refundPayable
	eventID string
	part    postingPart
	journal postedJournal
}

func (s RefundReservations) lockResolution(ctx context.Context, tx pgx.Tx, service *Service, key instructionKey, eventID string) (*refundResolution, error) {
	root, err := lockRefund(ctx, tx, key.reference)
	if err != nil {
		return nil, err
	}
	payable, err := settlementPayable(ctx, tx, key)
	if err != nil {
		return nil, err
	}
	at := s.Clock.Now().UTC().Truncate(time.Microsecond)
	return &refundResolution{poster: journalPoster{service, s.Pack, clock.NewFixedClock(at)}, tx: tx,
		root: root, key: key, payable: payable, eventID: eventID}, nil
}

func (p *refundResolution) disburse(ctx context.Context) error {
	at := p.poster.clock.Now()
	day, err := p.poster.pack.LocalDay(at)
	if err != nil {
		return err
	}
	entry := postingEntry{MovementInstruction: MovementInstruction{Kind: refundKind, Source: p.key.source},
		BusinessReference: refundEntryReference(p.key.message, p.key.reference), EffectiveOn: day, Parts: []postingPart{p.part}}
	return p.post(ctx, []postingEntry{entry}, payableSettled)
}

func (p *refundResolution) post(ctx context.Context, entries []postingEntry, next string) error {
	var err error
	p.journal, err = p.poster.postJournal(ctx, p.tx, journalRequest{Actor: paymentcontract.Source, Office: p.root.office,
		Correlation: p.eventID, Entries: entries})
	if err != nil {
		return err
	}
	if err := p.updatePayable(ctx, next); err != nil {
		return err
	}
	// A recall follows settlement, which already closed this root.
	if p.payable.state == payableRaised {
		if err := p.root.change(ctx, p.tx, completedState, p.eventID, p.poster.clock.Now()); err != nil {
			return err
		}
	}
	record := payableHistory(p.key.reference, p.eventID, p.journal.Reference, p.payable.state, next, p.payable.revision+1)
	return audit.NewWriter(p.poster.clock).WriteLocalHistory(ctx, p.tx, record)
}
