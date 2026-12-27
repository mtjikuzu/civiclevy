package accounting

import (
	"context"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/audit"
	"github.com/mtjikuzu/civiclevy/internal/clock"
	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/domain"
)

const (
	paymentReversalKind   = "payment_reversal"
	receiptReversedAction = "receipt_reversed" // Local receipt history only.
)

type paymentReversalPosting struct {
	tx      pgx.Tx
	event   audit.Event
	problem problemPayment
}

type appliedReceipt struct {
	entryID, creditID, accountID    int64
	amount, unspent                 int64
	payment, bank, taxType, valueOn string
	revision                        int
}

func (s *Requests) applyPaymentReversal(ctx context.Context, in MovementInstruction) error {
	post := in.paymentReversal
	if post == nil {
		return domain.ErrMalformedPayload
	}
	tx, event, problem := post.tx, post.event, post.problem
	receipt, err := lockAppliedReceipt(ctx, tx, problem.Receipt)
	if err != nil {
		return err
	}
	releases, err := liveAllocationRowsForCredit(ctx, tx, receipt.creditID)
	if err != nil {
		return err
	}
	req, err := receipt.reversalJournal(s.pack, in, releases)
	if err != nil {
		return err
	}
	req.Actor, req.Office, req.Correlation = event.Actor, event.Office, event.Correlation
	at := s.clock.Now()
	day, err := s.pack.LocalDay(at)
	if err != nil {
		return err
	}
	fee := dishonourPosting{tx: tx, receipt: receipt, reference: problem.Receipt, day: day, journal: &req}
	if err := s.movements.DispatchMovement(ctx, MovementInstruction{Kind: dishonourKind, Source: accountingSource, dishonour: &fee}); err != nil {
		return err
	}
	poster := journalPoster{service: s.movements, pack: s.pack, clock: clock.NewFixedClock(at)}
	j, err := poster.postJournal(ctx, tx, req)
	if err != nil {
		return err
	}
	if err := receipt.reverse(ctx, tx, j, event, problem.Receipt); err != nil {
		return err
	}
	return receipt.publishReversed(ctx, tx, j, problem.Class, fee.amount)
}

// Release allocations before taking back the grant. A prior refund or set-off
// has already consumed part of it. Debit that part to the account alone so the
// credit cannot go negative and the full receipt still comes out of cash.
func (r appliedReceipt) reversalJournal(pack *countrypack.Pack, in MovementInstruction, releases []allocationRelease) (journalRequest, error) {
	var req journalRequest
	for _, rel := range releases {
		entry, err := allocationReversalEntry(pack, rel)
		if err != nil {
			return req, err
		}
		req.Entries = append(req.Entries, entry)
		req.PaymentReleases = append(req.PaymentReleases, rel.allocationID)
		r.unspent += rel.amountMinor
	}
	// The release rows are matched to the first entries by position, so the
	// revenue taken back with them follows all of the allocation reversals.
	for _, rel := range releases {
		recognised, err := recognitionReversal(pack, rel)
		if err != nil {
			return req, err
		}
		req.Entries = append(req.Entries, recognised...)
	}
	payment := postingEntry{
		MovementInstruction: in, BusinessReference: r.payment, EffectiveOn: r.valueOn,
		ReversesEntryID: &r.entryID, Reason: in.paymentReversal.problem.Class,
	}
	covered := min(r.amount, r.unspent)
	for _, debit := range []struct{ minor, creditID int64 }{{covered, r.creditID}, {r.amount - covered, 0}} {
		if debit.minor == 0 {
			continue
		}
		amount, err := domain.NewMoney(pack.Currency, pack.FractionalDigits, debit.minor)
		if err != nil {
			return req, err
		}
		payment.Parts = append(payment.Parts, postingPart{Amount: amount, TaxType: r.taxType, BankAccount: r.bank,
			Debit: postingTarget{AccountID: r.accountID, CreditID: debit.creditID}})
	}
	req.Entries = append(req.Entries, payment)
	return req, nil
}

func (r appliedReceipt) reverse(ctx context.Context, tx pgx.Tx, j postedJournal, event audit.Event, ref string) error {
	tag, err := tx.Exec(ctx, `UPDATE receipt SET state='reversed',revision=revision+1
		WHERE entry_id=$1 AND revision=$2 AND state='applied'`, r.entryID, r.revision)
	if err != nil {
		return err
	}
	if tag.RowsAffected() != 1 {
		return alreadyReversed()
	}
	return audit.NewWriter(clock.NewFixedClock(j.RecordedAt)).WriteLocalHistory(ctx, tx, audit.HistoryRecord{
		TargetKind: receiptTargetKind, Target: ref, PreviousRevision: r.revision, TargetRevision: r.revision + 1,
		PreviousState: receiptApplied, NextState: problemReversed, Action: receiptReversedAction,
		Actor: event.Actor, Office: event.Office, Channel: event.Channel, CorrelationReference: event.Correlation,
		BasisReference: j.Reference, Outcome: audit.OutcomeSuccess,
	})
}
