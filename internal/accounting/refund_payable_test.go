package accounting

import (
	"errors"
	"maps"
	"slices"
	"testing"

	"github.com/jackc/pgx/v5/pgconn"

	"github.com/mtjikuzu/civiclevy/internal/accounting/acctest"
	"github.com/mtjikuzu/civiclevy/internal/accounting/allocation"
	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/domain"
)

func assertReady(t *testing.T, replies refundReplies, net string, count int) RefundReady {
	t.Helper()
	if len(replies.ready) != 1 {
		t.Fatalf("refund_ready replies = %+v", replies.ready)
	}
	got := replies.ready[0]
	if got.RefundReference != refundReference || got.NetResidual != net || len(got.SetOffs) != count ||
		len(got.VoucherNumber) != 10 || got.VoucherNumber[2:4] != "RP" {
		t.Fatalf("unexpected refund_ready = %+v", got)
	}
	return got
}

func assertRefundPayable(t *testing.T, p assessmentFixture, ready RefundReady) {
	t.Helper()
	var ok bool
	err := p.store.QueryRow(t.Context(), `SELECT count(*)=2 AND
		bool_and(f.state='raised' AND f.revision=1 AND f.amount_minor=1250000
			AND f.amount_minor=l.amount_minor AND l.bank_account='') AND
		count(*) FILTER (WHERE l.ledger_account='2100' AND l.side='debit'
			AND l.account_id=f.account_id AND l.credit_id IS NOT NULL)=1 AND
		count(*) FILTER (WHERE l.ledger_account='2300' AND l.side='credit')=1
		FROM refund_payable f JOIN ledger_entry e ON e.business_reference=f.refund_reference
		JOIN ledger_journal j ON j.id=e.journal_id JOIN ledger_line l ON l.entry_id=e.id
		JOIN request r ON r.voucher_number=j.voucher_number
		WHERE f.refund_reference=$1 AND j.voucher_number=$2 AND e.kind='refund' AND e.source=$3
		AND r.kind='refund' AND r.state='approved' AND r.locks_taxpayer`,
		refundReference, ready.VoucherNumber, testPayments).Scan(&ok)
	if err != nil || !ok {
		t.Fatalf("expected one balanced RP journal for the raised payable: %v", err)
	}
	var liability string
	err = p.store.QueryRow(t.Context(), `SELECT liability_reference FROM liability WHERE settlement='settled'`).Scan(&liability)
	item := ready.SetOffs[0]
	if err != nil || item.LiabilityReference != liability || item.Amount != "7500.00" {
		t.Fatalf("set-off for %s = %+v, %v", liability, item, err)
	}
}

func assertNoRefundPosting(t *testing.T, p assessmentFixture) {
	t.Helper()
	checkSetOff(t, p, 20000_00, 0)
	var empty bool
	err := p.store.QueryRow(t.Context(), `SELECT NOT EXISTS (SELECT FROM refund_payable)
		AND NOT EXISTS (SELECT FROM refund_set_off)
		AND NOT EXISTS (SELECT FROM voucher_counter WHERE type IN ('NP','RP'))
		AND NOT EXISTS (SELECT FROM request WHERE kind='set_off')
		AND NOT EXISTS (SELECT FROM ledger_entry WHERE kind IN ('set_off','refund'))`).Scan(&empty)
	if err != nil || !empty {
		t.Fatalf("unexpected set-off or payable: %v", err)
	}
}

func TestRefundApprovalRechecksHoldAndRollsBackSetOffOnPayableFailure(t *testing.T) {
	t.Parallel()
	f, p := creditReallocationSetup(t)
	p.post(t, p.Handoff(refundGrant, -20000_00))
	refundDebt(t, p, "ACCRUED", 7500_00)
	var replies refundReplies
	s := replies.receiver(f.service)
	in := reserveForSetOff(t, p, s)
	ctx := t.Context()
	var ref string
	err := p.store.QueryRow(ctx, `INSERT INTO accounting.hold
		(source,hold_reference,kind,account_id,credit_id,stops_interest,stops_penalty,stops_collection,effective_from,state)
		SELECT $1,credit_reference,'refund_verify',account_id,id,false,false,false,$2,'active' FROM credit
		RETURNING hold_reference`, handoffSource, p.Clock.Now()).Scan(&ref)
	if err != nil {
		t.Fatal(err)
	}
	_, err = s.Approve(ctx, p.service, "held", in)
	replies.expectRefusal(t, err, "refund_hold_active")
	assertNoRefundPosting(t, p)
	holds := Holds{Store: p.store, Pack: p.Pack, Clock: p.Clock, PublishApplied: noApplied}
	if err := holds.ReleaseRefund(ctx, "verified", ref); err != nil {
		t.Fatal(err)
	}

	// Only the RP series is missing. The NP child has completed by this point.
	broken := *p.Pack
	broken.Accounting.Vouchers.Types = maps.Clone(broken.Accounting.Vouchers.Types)
	delete(broken.Accounting.Vouchers.Types, refundKind)
	s.Pack = &broken
	_, err = s.Approve(ctx, p.service, approvalEvent, in)
	if dbErr, ok := errors.AsType[*pgconn.PgError](err); !ok || dbErr.TableName != "voucher_counter" {
		t.Fatalf("expected refund voucher failure, got %v", err)
	}
	assertNoRefundPosting(t, p)
	broken.Accounting.Vouchers = p.Pack.Accounting.Vouchers
	broken.Accounting.PostingRules = slices.DeleteFunc(slices.Clone(p.Pack.Accounting.PostingRules), func(r countrypack.PostingRule) bool {
		return r.Kind == refundKind
	})
	if _, err := s.Approve(ctx, p.service, approvalEvent, in); !errors.Is(err, countrypack.ErrMissingPolicy) {
		t.Fatalf("expected missing refund posting rule, got %v", err)
	}
	assertNoRefundPosting(t, p)
	if len(replies.ready) != 0 {
		t.Fatalf("premature refund reply: %+v", replies.ready)
	}
	s.Pack = p.Pack
	if _, err := s.Approve(ctx, p.service, approvalEvent, in); err != nil {
		t.Fatal(err)
	}
	assertRefundPayable(t, p, assertReady(t, replies, "12500.00", 1))
}

func TestRefundReadyCombinesComponentsInFirstAllocationOrder(t *testing.T) {
	t.Parallel()
	pack := acctest.New(t).Pack
	items := []allocation.Allocation{
		{LiabilityReference: "B", Amount: chargeMoney(t, pack, 100)},
		{LiabilityReference: "A", Amount: chargeMoney(t, pack, 200)},
		{LiabilityReference: "B", Amount: chargeMoney(t, pack, 25)},
	}
	got, err := appliedSetOffs(items)
	if err != nil || len(got) != 2 || got[0].LiabilityReference != "B" || got[0].Amount != "1.25" ||
		got[1].LiabilityReference != "A" || got[1].Amount != "2.00" {
		t.Fatalf("set-off totals = %+v, %v", got, err)
	}
	items[2].Amount = domain.Money{}
	if _, err := appliedSetOffs(items); err == nil {
		t.Fatal("combined incompatible amounts")
	}
}
