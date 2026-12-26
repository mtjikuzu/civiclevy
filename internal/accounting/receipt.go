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

const paymentKind = "payment"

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
	return s.DispatchMovement(ctx, MovementInstruction{
		Kind: paymentKind, Source: source, EventID: eventID,
		receipt: &receiptPosting{PaymentCleared: payment, service: s, digest: digest},
	})
}

// ReceiptHandler applies one payment, including its credit or suspense item, in the
// journal transaction. The instruction key is independent of the delivery ID.
func ReceiptHandler(st *Store, c clock.Clock, pack *countrypack.Pack, publish publishRefusal) MovementHandler {
	return MovementHandler{Kind: paymentKind, Handle: func(ctx context.Context, in MovementInstruction) error {
		r := in.receipt
		if r == nil || in.EventID == "" {
			return domain.ErrMalformedPayload
		}
		key := instructionKey{in.Source, "payment_cleared", r.PaymentReference}
		return st.WithTx(ctx, func(ctx context.Context, tx pgx.Tx) error {
			prior, err := key.lookup(ctx, tx)
			if err != nil || prior.digest == r.digest {
				return err
			}
			switch {
			case prior.digest != "":
				return key.refusePayment(ctx, tx, in.EventID, "instruction_reference_conflict", c.Now(), publish)
			case r.Currency != pack.Currency:
				return key.refusePayment(ctx, tx, in.EventID, ErrCurrencyNotLedgerCurrency.Error(), c.Now(), publish)
			}
			poster := journalPoster{service: r.service, pack: pack, clock: c}
			return poster.postReceipt(ctx, tx, key, r)
		})
	}}
}

func (k instructionKey) refusePayment(ctx context.Context, tx pgx.Tx, eventID, reason string, at time.Time, publish publishRefusal) error {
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
		Actor: paymentcontract.Source, Channel: audit.ChannelService, Purpose: k.message, Correlation: eventID,
		TargetKind: paymentKind, Target: k.reference, Reason: reason,
	})
}

func (p journalPoster) postReceipt(ctx context.Context, tx pgx.Tx, key instructionKey, r *receiptPosting) error {
	amount, err := p.pack.Money(r.Amount)
	if err != nil {
		return domain.ErrMalformedPayload
	}
	account, err := receiptAccount(ctx, tx, p.pack, r.Target)
	if err != nil {
		return err
	}
	part := postingPart{Amount: amount, BankAccount: r.BankAccount}
	if account.id == 0 {
		part.Component = suspenseComponent
	} else {
		creditID, err := r.grantCredit(ctx, tx, account.id)
		if err != nil {
			return err
		}
		part.TaxType = account.taxType
		part.Credit = postingTarget{AccountID: account.id, CreditID: creditID}
	}
	entry := postingEntry{
		MovementInstruction: MovementInstruction{Kind: paymentKind, Source: key.source},
		BusinessReference:   r.PaymentReference, EffectiveOn: r.ValueDate,
		Parts: []postingPart{part},
	}
	j, err := p.postJournal(ctx, tx, journalRequest{Actor: paymentcontract.Source, Correlation: r.PaymentReference, Entries: []postingEntry{entry}})
	if err != nil {
		return err
	}
	ref, err := r.insertReceipt(ctx, tx, j.EntryIDs[0], part.Credit.CreditID, amount.MinorUnits())
	if err != nil {
		return err
	}
	if err := key.recordApplied(ctx, tx, r.digest, j.ID, j.RecordedAt); err != nil {
		return err
	}
	writer := audit.NewWriter(clock.NewFixedClock(j.RecordedAt))
	history := audit.HistoryRecord{
		TargetKind: "receipt", Target: ref, TargetRevision: 1, NextState: "applied",
		Action: "receipt_applied", Actor: paymentcontract.Source, Channel: audit.ChannelService,
		CorrelationReference: r.PaymentReference, BasisReference: j.Reference, Outcome: audit.OutcomeSuccess,
	}
	if account.id == 0 {
		history.NextState, history.Action = "suspense", "receipt_held_in_suspense"
		if err := openSuspense(ctx, tx, writer, history, j.RecordedAt); err != nil {
			return err
		}
	}
	return writer.WriteLocalHistory(ctx, tx, history)
}
