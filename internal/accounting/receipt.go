package accounting

import (
	"context"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/audit"
	"github.com/mtjikuzu/civiclevy/internal/clock"
	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/domain"
	"github.com/mtjikuzu/civiclevy/internal/paymentcontract"
)

const (
	paymentKind              = "payment"
	channelNotInEffectReason = "channel_not_in_effect"
)

type receiptPosting struct {
	PaymentCleared
	service *Service
	digest  string
}

// ReceivePayment checks the sender and version before dispatching cleared evidence.
func (s *Service) ReceivePayment(ctx context.Context, source, eventID string, raw []byte) error {
	if source != paymentcontract.Source {
		return ErrSourceNotAuthorised
	}
	payment, err := ReadPaymentCleared(raw)
	if err != nil {
		return err
	}
	digest, err := instructionDigest(raw)
	if err != nil {
		return err
	}
	kind := paymentKind
	if payment.Target != nil && payment.Target.Purpose == paymentcontract.PurposeNonTax {
		kind = NonTaxReceiptKind
	}
	return s.DispatchMovement(ctx, MovementInstruction{
		Kind: kind, Source: source, EventID: eventID,
		receipt: &receiptPosting{PaymentCleared: payment, service: s, digest: digest},
	})
}

// ReceiptHandlers activates both legs of a receipt. Only cleared evidence
// can initiate a journal, never a standalone exchange difference. Non-tax
// receipts post only to the general ledger and accept an optional applied reply.
func ReceiptHandlers(st *Store, c clock.Clock, pack *countrypack.Pack, publish publishRefusal,
	applied ...publishInstructionApplied,
) []MovementHandler {
	publishApplied := publishInstructionApplied(func(context.Context, pgx.Tx, time.Time, InstructionApplied) error {
		return nil
	})
	if len(applied) > 0 && applied[0] != nil {
		publishApplied = applied[0]
	}
	handle := func(ctx context.Context, in MovementInstruction) error {
		r := in.receipt
		if in.Kind != paymentKind || r == nil || in.EventID == "" {
			return domain.ErrMalformedPayload
		}
		poster := journalPoster{service: r.service, pack: pack, clock: c}
		return st.WithTx(ctx, func(ctx context.Context, tx pgx.Tx) error {
			return poster.applyReceipt(ctx, tx, in, publish)
		})
	}
	nonTax := func(ctx context.Context, in MovementInstruction) error {
		r := in.receipt
		if in.Kind != NonTaxReceiptKind || r == nil || in.EventID == "" {
			return domain.ErrMalformedPayload
		}
		poster := journalPoster{service: r.service, pack: pack, clock: c}
		return st.WithTx(ctx, func(ctx context.Context, tx pgx.Tx) error {
			return poster.applyNonTaxReceipt(ctx, tx, in, publish, publishApplied)
		})
	}
	return []MovementHandler{
		{Kind: paymentKind, Handle: handle},
		{Kind: NonTaxReceiptKind, Handle: nonTax},
		{Kind: fxDifferenceKind, Handle: handle},
	}
}

// Check the reference before pricing so later pack changes cannot revalue a replay.
func (p journalPoster) applyReceipt(ctx context.Context, tx pgx.Tx, in MovementInstruction, publish publishRefusal) error {
	r := in.receipt
	key := instructionKey{in.Source, "payment_cleared", r.PaymentReference}
	prior, err := key.lookup(ctx, tx)
	if err != nil || prior.digest == r.digest {
		return err
	}
	if prior.digest != "" {
		return key.refuse(ctx, tx, in.EventID, "instruction_reference_conflict", paymentKind, p.clock.Now(), publish)
	}
	v, err := r.value(p.pack)
	if err != nil {
		return err
	}
	if v.reason != "" && r.SettledAmount == nil {
		return key.refuse(ctx, tx, in.EventID, v.reason, paymentKind, p.clock.Now(), publish)
	}
	return p.postReceipt(ctx, tx, key, r, v)
}

func (k instructionKey) refuse(ctx context.Context, tx pgx.Tx, eventID, reason, targetKind string, at time.Time, publish publishRefusal) error {
	refusal, err := BuildInstructionRefused(k.source, k.message, k.reference, reason)
	if err != nil {
		return err
	}
	if err := k.recordRefusal(ctx, tx, reason, at); err != nil {
		return err
	}
	if err := publish(ctx, tx, eventID, at, refusal); err != nil {
		return err
	}
	return audit.NewWriter(clock.NewFixedClock(at)).RecordActionFailed(ctx, tx, audit.Event{
		Actor: domain.PrincipalID(k.source), Channel: audit.ChannelService, Purpose: k.message, Correlation: eventID,
		TargetKind: targetKind, Target: k.reference, Reason: reason,
	})
}

// receiptPart resolves the account and, unless held in suspense, grants the
// credit the payment line posts against.
func (p journalPoster) receiptPart(ctx context.Context, tx pgx.Tx, r *receiptPosting, v *receiptValue) (postingPart, earmarkDecision, error) {
	part := postingPart{Amount: v.amount, BankAccount: r.BankAccount}
	var account paymentAccount
	var earmark earmarkDecision
	// Unquoted settlements are held even if the registration is known.
	// Never open a taxpayer account for such a receipt.
	if v.reason == "" {
		var err error
		account, err = p.receiptAccountFor(ctx, tx, r, v)
		if err != nil {
			return part, earmark, err
		}
	}
	if v.reason != "" {
		part.Component = suspenseComponent
		return part, earmark, nil
	}
	// Advance credit waits earmarked for its period instead of clearing now.
	if !r.isAdvance() {
		var err error
		earmark, err = r.resolveEarmark(ctx, tx, p.pack, account.id)
		if err != nil {
			return part, earmark, err
		}
		part.Earmark, part.Plan = earmark.target, earmark.plan
	}
	creditID, err := r.grantCredit(ctx, tx, account.id)
	if err != nil {
		return part, earmark, err
	}
	part.TaxType = account.taxType
	part.Credit = postingTarget{AccountID: account.id, CreditID: creditID}
	return part, earmark, nil
}

func (p journalPoster) receiptAccountFor(ctx context.Context, tx pgx.Tx,
	r *receiptPosting, v *receiptValue,
) (paymentAccount, error) {
	if r.Target == nil && !p.pack.PaymentChannelInEffect(r.Channel, r.ValueDate) {
		v.reason = channelNotInEffectReason
		return paymentAccount{}, nil
	}
	account, err := receiptAccount(ctx, tx, p.pack, r.Target)
	if err != nil {
		return account, err
	}
	if account.id == 0 {
		v.reason = "account_unknown"
	}
	return account, nil
}

func (p journalPoster) postReceipt(ctx context.Context, tx pgx.Tx, key instructionKey, r *receiptPosting, v receiptValue) error {
	part, earmark, err := p.receiptPart(ctx, tx, r, &v)
	if err != nil {
		return err
	}
	j, err := p.postJournal(ctx, tx, journalRequest{
		Actor: paymentcontract.Source, Correlation: r.PaymentReference, Entries: r.entries(v, part),
		AllocateCredits: part.Credit.CreditID != 0 && !r.isAdvance(),
	})
	if err != nil {
		return err
	}
	ref, err := r.insertReceipt(ctx, tx, j.EntryIDs[0], part.Credit.CreditID, v, earmark.result)
	if err != nil {
		return err
	}
	if err := p.recordBankEntryReference(ctx, tx, j.EntryIDs[0], r); err != nil {
		return err
	}
	if part.Credit.CreditID != 0 {
		if err := publishPaymentAllocated(ctx, tx, j, part.Credit.CreditID, p.pack); err != nil {
			return err
		}
	}
	if err := key.recordApplied(ctx, tx, r.digest, j.ID, j.RecordedAt); err != nil {
		return err
	}
	writer := audit.NewWriter(clock.NewFixedClock(j.RecordedAt))
	history := audit.HistoryRecord{
		TargetKind: "receipt", Target: ref, TargetRevision: 1, NextState: v.state(),
		Action: "receipt_" + v.state(), Actor: paymentcontract.Source, Channel: audit.ChannelService,
		CorrelationReference: r.PaymentReference, BasisReference: j.Reference, Outcome: audit.OutcomeSuccess,
	}
	if v.reason != "" {
		if err := openSuspense(ctx, tx, writer, history, j.RecordedAt); err != nil {
			return err
		}
	}
	return writer.WriteLocalHistory(ctx, tx, history)
}
