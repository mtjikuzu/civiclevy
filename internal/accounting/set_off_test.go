package accounting

import (
	"context"
	"errors"
	"maps"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/accounting/calc"
	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/domain"
	"github.com/mtjikuzu/civiclevy/internal/paymentcontract"
)

const (
	refundTotal   = "20000.00"
	refundGrant   = "REFUND-GRANT"
	approvalEvent = "approved"
)

func refundDebt(t *testing.T, f assessmentFixture, ref string, minor int64) {
	t.Helper()
	postSweepDebt(t, f, sweepDebt{
		registration: "REFUND-PAYE", taxpayer: f.Taxpayer, taxType: "paye",
		reference: ref, start: "2025-12-01", end: "2026-01-01", due: "2026-01-25", minor: minor,
	})
}

func reserveForSetOff(t *testing.T, f assessmentFixture, s RefundReservations) *paymentcontract.RefundAmount {
	t.Helper()
	return reserveRefundForSetOff(t, f, s, refundTotal)
}

func reserveRefundForSetOff(t *testing.T, f assessmentFixture, s RefundReservations, amount string) *paymentcontract.RefundAmount {
	t.Helper()
	account, _ := accountByRegistration(t, f, f.Registration)
	in := refundInput(account, amount)
	if err := s.Reserve(t.Context(), "reserve", in); err != nil {
		t.Fatal(err)
	}
	return &in.RefundAmount
}

func copyRefundPack(p assessmentFixture) *countrypack.Pack {
	pack := *p.Pack
	pack.Accounting.WriteOffs.Tiers = maps.Clone(pack.Accounting.WriteOffs.Tiers)
	return &pack
}

func liabilityReferenceFor(t *testing.T, p assessmentFixture, returnReference string) string {
	t.Helper()
	var reference string
	err := p.store.QueryRow(t.Context(), `SELECT l.liability_reference FROM liability l
		JOIN assessment a ON a.liability_id=l.id WHERE a.return_reference=$1`, returnReference).Scan(&reference)
	if err != nil {
		t.Fatal(err)
	}
	return reference
}

func checkSetOff(t *testing.T, f assessmentFixture, residual int64, settled int) {
	t.Helper()
	var reserved, spent, available int64
	var count int
	err := f.store.QueryRow(t.Context(), `SELECT sum(reserved_minor),sum(spent_minor),sum(available_minor),
		(SELECT count(*) FROM liability WHERE settlement='settled') FROM credit_balance`).
		Scan(&reserved, &spent, &available, &count)
	if err != nil || reserved != residual || spent != 20000_00-residual || available != 0 || count != settled {
		t.Fatalf("reserved=%d spent=%d available=%d settled=%d: %v", reserved, spent, available, count, err)
	}
	checkLiabilityProjection(t, f.store)
}

func TestRefundSetOffSettlesOtherTaxOnce(t *testing.T) {
	t.Parallel()
	f, p := creditReallocationSetup(t)
	p.post(t, p.Handoff(refundGrant, -20000_00))
	refundDebt(t, p, "DEBT", 7500_00)
	var replies refundReplies
	s := replies.receiver(f.service)
	in := reserveForSetOff(t, p, s)
	ctx := t.Context()
	child, err := s.Approve(ctx, p.service, "approval", in)
	if err != nil || child == "" {
		t.Fatalf("set-off child = %q, %v, refusals %v", child, err, replies.refused)
	}
	if len(replies.applied) != 0 {
		t.Fatalf("refund approval must not publish instruction_applied: %+v", replies.applied)
	}
	checkSetOff(t, p, 0, 1)
	p.targetDebt(t, p.Registration, "AFTER", februaryStart, marchStart, 500_00)
	replay, err := s.Approve(ctx, p.service, "replay", in)
	if err != nil || replay != child || len(replies.refused) != 0 {
		t.Fatalf("replayed child = %q, %v, refusals %v", replay, err, replies.refused)
	}
	checkSetOff(t, p, 0, 1)
	assertSetOffVoucher(t, p, child)
	assertRefundPayable(t, p, assertReady(t, replies, "12500.00", 1))
	if err := s.Return(ctx, p.service, "cancel", refundCancelled, refundReference); err != nil {
		t.Fatal(err)
	}
	var available int64
	err = p.store.QueryRow(ctx, "SELECT available_minor FROM credit_balance").Scan(&available)
	if err != nil || available != 12500_00 || len(replies.returned) != 1 || len(replies.applied) != 0 {
		t.Fatalf("available after cancellation = %d, returns = %+v applied = %+v, %v",
			available, replies.returned, replies.applied, err)
	}
}

func assertSetOffVoucher(t *testing.T, p assessmentFixture, child string) {
	t.Helper()
	var ok bool
	err := p.store.QueryRow(t.Context(), `SELECT
		(SELECT count(*) FROM ledger_journal WHERE voucher_number LIKE '__NP%')=1 AND
		(SELECT count(*) FROM request WHERE kind='set_off')=1 AND count(*)=4 AND
		count(*) FILTER (WHERE l.ledger_account='2100' AND l.side='debit' AND l.tax_type='vat' AND l.credit_id IS NOT NULL)=1 AND
		count(*) FILTER (WHERE l.ledger_account='1100' AND l.side='credit' AND l.tax_type='paye' AND l.liability_id IS NOT NULL)=1 AND
		count(*) FILTER (WHERE l.ledger_account='2500' AND l.side='credit' AND l.tax_type='vat')=1 AND
		count(*) FILTER (WHERE l.ledger_account='2500' AND l.side='debit' AND l.tax_type='paye')=1
		FROM request r JOIN request parent ON parent.id=r.parent_request_id
		JOIN ledger_journal j ON j.voucher_number=r.voucher_number
		JOIN ledger_entry e ON e.journal_id=j.id JOIN ledger_line l ON l.entry_id=e.id
		WHERE parent.kind='refund' AND parent.state='approved' AND parent.locks_taxpayer
		AND r.request_reference=$1 AND r.state='completed' AND r.maker=$2 AND r.amount_minor=750000
		AND e.kind='set_off' AND e.source=$2 AND l.amount_minor=750000`, child, accountingSource).Scan(&ok)
	if err != nil || !ok {
		t.Fatalf("expected one completed NP child with balanced clearing legs: %v", err)
	}
}

func TestRefundSetOffSkipsStatuteBarredDebt(t *testing.T) {
	t.Parallel()
	f, p := creditReallocationSetup(t)
	p.post(t, p.Handoff(refundGrant, -1000_00))
	oldDue := countrypack.StatutoryDay(p.Pack, p.Clock.Now().AddDate(-7, 0, 0))
	newDue := countrypack.StatutoryDay(p.Pack, p.Clock.Now().AddDate(-1, 0, 0))
	postSweepDebt(t, p, sweepDebt{registration: "REFUND-PAYE", taxpayer: p.Taxpayer, taxType: "paye",
		reference: "STATUTE-OLD", start: "2018-12-01", end: "2019-01-01", due: oldDue, minor: 1000_00})
	postSweepDebt(t, p, sweepDebt{registration: "REFUND-PAYE", taxpayer: p.Taxpayer, taxType: "paye",
		reference: "STATUTE-NEW", start: "2024-12-01", end: "2025-01-01", due: newDue, minor: 1000_00})
	oldRef, newRef := liabilityReferenceFor(t, p, "STATUTE-OLD"), liabilityReferenceFor(t, p, "STATUTE-NEW")
	pack := copyRefundPack(p)
	pack.Accounting.SetOff.SkipStatuteBarred = true
	for tier, policy := range pack.Accounting.WriteOffs.Tiers {
		policy.StatuteBarYears = 5
		pack.Accounting.WriteOffs.Tiers[tier] = policy
	}
	var replies refundReplies
	s := replies.receiver(f.service)
	s.Pack = pack
	in := reserveRefundForSetOff(t, p, s, "1000.00")
	child, err := s.Approve(t.Context(), p.service, approvalEvent, in)
	if err != nil || child == "" {
		t.Fatalf("set-off child = %q, %v, refusals %v", child, err, replies.refused)
	}
	ready := assertReady(t, replies, "0.00", 1)
	if ready.SetOffs[0].LiabilityReference != newRef || ready.SetOffs[0].Amount != "1000.00" {
		t.Fatalf("set-offs = %+v, want %s", ready.SetOffs, newRef)
	}
	var oldState, newState string
	var oldOpen int64
	err = p.store.QueryRow(t.Context(), `SELECT
		(SELECT settlement FROM liability WHERE liability_reference=$1),
		(SELECT settlement FROM liability WHERE liability_reference=$2),
		(SELECT debit_minor-credit_minor FROM liability_balance b JOIN liability l ON l.id=b.liability_id
		 WHERE l.liability_reference=$1)`, oldRef, newRef).Scan(&oldState, &newState, &oldOpen)
	if err != nil || oldState != "open" || newState != "settled" || oldOpen != 1000_00 {
		t.Fatalf("old=%s open=%d new=%s: %v", oldState, oldOpen, newState, err)
	}
	checkLiabilityProjection(t, p.store)
}

func TestRefundSetOffTakesOldestDueAcrossAccounts(t *testing.T) {
	t.Parallel()
	f, p := creditReallocationSetup(t)
	p.post(t, p.Handoff(refundGrant, -1000_00))
	postSweepDebt(t, p, sweepDebt{registration: "REFUND-PAYE", taxpayer: p.Taxpayer, taxType: "paye",
		reference: "DEBT-JAN", start: "2025-12-01", end: "2026-01-01", due: "2026-01-25", minor: 1500_00})
	postSweepDebt(t, p, sweepDebt{registration: p.Registration, taxpayer: p.Taxpayer, taxType: "vat",
		reference: "DEBT-MAR", start: "2026-02-01", end: "2026-03-01", due: "2026-03-25", minor: 1500_00})
	janRef, marRef := liabilityReferenceFor(t, p, "DEBT-JAN"), liabilityReferenceFor(t, p, "DEBT-MAR")
	pack := copyRefundPack(p)
	pack.Accounting.SetOff.Order = calc.SetOffOrderOldestDueFirst
	var replies refundReplies
	s := replies.receiver(f.service)
	s.Pack = pack
	in := reserveRefundForSetOff(t, p, s, "1000.00")
	child, err := s.Approve(t.Context(), p.service, approvalEvent, in)
	if err != nil || child == "" {
		t.Fatalf("set-off child = %q, %v, refusals %v", child, err, replies.refused)
	}
	ready := assertReady(t, replies, "0.00", 1)
	if ready.SetOffs[0].LiabilityReference != janRef || ready.SetOffs[0].Amount != "1000.00" {
		t.Fatalf("set-offs = %+v, want %s", ready.SetOffs, janRef)
	}
	var janState, marState string
	err = p.store.QueryRow(t.Context(), `SELECT
		(SELECT settlement FROM liability WHERE liability_reference=$1),
		(SELECT settlement FROM liability WHERE liability_reference=$2)`, janRef, marRef).Scan(&janState, &marState)
	if err != nil || janState != "part_settled" || marState != "open" {
		t.Fatalf("january=%s march=%s: %v", janState, marState, err)
	}
	checkLiabilityProjection(t, p.store)
}

func TestRefundSetOffIncludesNewDebtAcrossReservedCredits(t *testing.T) {
	t.Parallel()
	f, p := creditReallocationSetup(t)
	p.post(t, p.Handoff("FIRST", -5000_00))
	p.post(t, p.Handoff("SECOND", -15000_00))
	refundDebt(t, p, "BEFORE", 7500_00)
	var replies refundReplies
	s := replies.receiver(f.service)
	in := reserveForSetOff(t, p, s)
	p.targetDebt(t, p.Registration, "NEW", februaryStart, marchStart, 500_00)
	var children [2]string
	postingFixture{store: p.store}.raceTransactions(t, func(ctx context.Context, tx pgx.Tx, i int) error {
		var err error
		children[i], err = s.applyApproval(ctx, tx, p.service, []string{approvalEvent, "duplicate"}[i], in)
		return err
	})
	if children[0] == "" || children[0] != children[1] {
		t.Fatalf("concurrent approvals returned different children: %v", children)
	}
	checkSetOff(t, p, 0, 2)
	ready := assertReady(t, replies, "12000.00", 2)
	if ready.SetOffs[0].Amount != "500.00" || ready.SetOffs[1].Amount != "7500.00" {
		t.Fatalf("set-offs out of pack order: %+v", ready.SetOffs)
	}
}

func TestRefundSetOffWithoutDebtStaysEmptyOnReplay(t *testing.T) {
	t.Parallel()
	f, p := creditReallocationSetup(t)
	p.post(t, p.Handoff(refundGrant, -20000_00))
	var replies refundReplies
	s := replies.receiver(f.service)
	in := reserveForSetOff(t, p, s)
	for _, event := range []string{"original", "retry"} {
		child, err := s.Approve(t.Context(), p.service, event, in)
		if err != nil || child != "" || len(replies.refused) != 0 {
			t.Fatalf("unexpected child %q, %v, refusals %v", child, err, replies.refused)
		}
		if event == "original" {
			refundDebt(t, p, "LATER", 500_00)
		}
	}
	var vouchers int
	err := p.store.QueryRow(t.Context(), "SELECT count(*) FROM ledger_journal WHERE voucher_number LIKE '__NP%'").Scan(&vouchers)
	if err != nil || vouchers != 0 {
		t.Fatalf("NP vouchers without debt = %d, %v", vouchers, err)
	}
	checkSetOff(t, p, 0, 0)
	assertReady(t, replies, refundTotal, 0)
}

func TestRefundSetOffRefusalsAndFullSpend(t *testing.T) {
	t.Parallel()
	f, p := creditReallocationSetup(t)
	p.post(t, p.Handoff(refundGrant, -20000_00))
	refundDebt(t, p, "EXCESS", 21000_00)
	var replies refundReplies
	s := replies.receiver(f.service)
	ctx := t.Context()
	unknown := refundInput("missing", refundTotal)
	_, err := s.Approve(ctx, p.service, "unknown", &unknown.RefundAmount)
	replies.expectRefusal(t, err, "reservation_unknown")
	in := reserveForSetOff(t, p, s)
	if _, err := s.Approve(ctx, p.service, "", in); !errors.Is(err, domain.ErrMalformedPayload) {
		t.Fatalf("missing delivery ID: %v", err)
	}
	in.Amount = "1.001"
	_, err = s.Approve(ctx, p.service, "scale", in)
	replies.expectRefusal(t, err, "amount_scale_invalid")
	in.Amount = "1"
	_, err = s.Approve(ctx, p.service, "wrong", in)
	replies.expectRefusal(t, err, "refund_amount_mismatch")
	assertNoRefundPosting(t, p)
	in.Amount = refundTotal
	if _, err := s.Approve(ctx, p.service, approvalEvent, in); err != nil {
		t.Fatal(err)
	}
	in.Amount = "10"
	_, err = s.Approve(ctx, p.service, "changed", in)
	replies.expectRefusal(t, err, "instruction_reference_conflict")
	checkSetOff(t, p, 0, 0)
	ready := assertReady(t, replies, "0.00", 1)
	if ready.SetOffs[0].Amount != refundTotal {
		t.Fatalf("full set-off = %+v", ready)
	}
	var closed bool
	err = p.store.QueryRow(ctx, `SELECT state='completed' AND NOT EXISTS (SELECT FROM refund_payable)
		AND NOT EXISTS (SELECT FROM ledger_entry WHERE kind='refund')
		FROM request WHERE kind='refund' AND voucher_number=$1`, ready.VoucherNumber).Scan(&closed)
	if err != nil || !closed {
		t.Fatalf("zero residual must release the lock without a payable: %v", err)
	}
	var partial bool
	err = p.store.QueryRow(ctx, "SELECT settlement='part_settled' FROM liability WHERE account_id=(SELECT id FROM taxpayer_account WHERE tax_type='paye')").Scan(&partial)
	if err != nil || !partial {
		t.Fatalf("expected partially settled debt: %v", err)
	}
}

func TestRefundSetOffSkipsExcludedHoldAndRollsBackFailedPosting(t *testing.T) {
	t.Parallel()
	f, p := creditReallocationSetup(t)
	p.post(t, p.Handoff(refundGrant, -20000_00))
	refundDebt(t, p, "HELD-DEBT", 5000_00)
	other := openSweepAccount(t, p, "REFUND-PAYE", p.Taxpayer, "paye")
	ctx := t.Context()
	// The dispute allows ordinary collection but the set-off policy excludes it.
	holds := Holds{Store: p.store, Clock: p.Clock, Pack: holdPackWith(t, p.Pack, holdDisputeKind, countrypack.HoldPolicy{StopsInterest: true})}
	_, err := holds.Place(ctx, HoldPlacement{Source: holdAuditSource, Reference: "DISPUTE-1",
		Kind: holdDisputeKind, Account: other.Reference, EffectiveFrom: p.Clock.Now()})
	if err != nil {
		t.Fatal(err)
	}
	var replies refundReplies
	s := replies.receiver(f.service)
	in := reserveForSetOff(t, p, s)
	p.targetDebt(t, p.Registration, "FREE-DEBT", februaryStart, marchStart, 1000_00)
	broken := *p.Pack
	s.Pack = &broken
	broken.Accounting.Vouchers.Types = nil
	if _, err := s.Approve(ctx, p.service, approvalEvent, in); err == nil {
		t.Fatal("set-off posted without a voucher series")
	}
	broken.Accounting.Vouchers = p.Pack.Accounting.Vouchers
	broken.Accounting.SetOff.ClearingAccount = "missing"
	if _, err := s.Approve(ctx, p.service, approvalEvent, in); err == nil {
		t.Fatal("set-off posted without a clearing leaf")
	}
	broken.Accounting.SetOff.ClearingAccount = p.Pack.Accounting.SetOff.ClearingAccount
	broken.Accounting.SetOff.Order = "unknown_order"
	if _, err := s.Approve(ctx, p.service, approvalEvent, in); err == nil {
		t.Fatal("set-off posted with an unknown order")
	}
	broken.Accounting.SetOff.Order = p.Pack.Accounting.SetOff.Order
	broken.Accounting.SetOff.SkipStatuteBarred = true
	broken.Timezone = ""
	if _, err := s.Approve(ctx, p.service, approvalEvent, in); err == nil {
		t.Fatal("set-off posted without a pack timezone")
	}
	broken.Accounting.SetOff.SkipStatuteBarred = p.Pack.Accounting.SetOff.SkipStatuteBarred
	broken.Timezone = p.Pack.Timezone
	checkSetOff(t, p, 20000_00, 0)
	s.Pack = p.Pack
	if child, err := s.Approve(ctx, p.service, approvalEvent, in); err != nil || child == "" {
		t.Fatalf("retry after rollback: child %q, %v", child, err)
	}
	checkSetOff(t, p, 0, 1)
	assertReady(t, replies, "19000.00", 1)
}

func TestRefundSetOffRequiresActiveReservationAndInternalInstruction(t *testing.T) {
	t.Parallel()
	f, p := creditReallocationSetup(t)
	ctx := t.Context()
	err := p.service.DispatchMovement(ctx, MovementInstruction{Kind: setOffKind, Source: accountingSource})
	if !errors.Is(err, domain.ErrMalformedPayload) {
		t.Fatalf("direct set-off without a refund: %v", err)
	}
	err = p.service.DispatchMovement(ctx, MovementInstruction{Kind: refundKind, Source: paymentcontract.Source})
	if !errors.Is(err, domain.ErrMalformedPayload) {
		t.Fatalf("direct refund without approval: %v", err)
	}
	p.post(t, p.Handoff(refundGrant, -20000_00))
	refundDebt(t, p, "UNFUNDED", 7500_00)
	var replies refundReplies
	s := replies.receiver(f.service)
	in := reserveForSetOff(t, p, s)
	err = p.store.WithTx(ctx, func(ctx context.Context, tx pgx.Tx) error {
		var id int64
		if err := tx.QueryRow(ctx, "SELECT id FROM credit_reservation WHERE reference=$1", refundReference).Scan(&id); err != nil {
			return err
		}
		reservations := CreditReservations{Clock: p.Clock, Actor: accountingSource}
		return reservations.Release(ctx, tx, id, 1)
	})
	if err != nil {
		t.Fatal(err)
	}
	_, err = s.Approve(ctx, p.service, approvalEvent, in)
	replies.expectRefusal(t, err, "reservation_unknown")
	var spent int64
	err = p.store.QueryRow(ctx, "SELECT spent_minor FROM credit_balance").Scan(&spent)
	if err != nil || spent != 0 {
		t.Fatalf("spent after release = %d, %v", spent, err)
	}
}
