package accounting

import (
	"context"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/clock"
)

const (
	// The tax is effective on its due day and a payment on its value day.
	earlyValueDay = "2026-01-10"
	dueDay        = "2026-01-25"
)

// earlyFixture records everything on 10 January, before the due day, so the
// same journal can be read on either side of the day the tax takes effect.
func earlyFixture(t *testing.T) (postingFixture, time.Time) {
	t.Helper()
	f := newPostingFixture(t, allocationKind, refundKind)
	recorded := time.Date(2026, 1, 10, 9, 0, 0, 0, time.UTC)
	f.clock = clock.NewFixedClock(recorded)
	return f, recorded
}

func (f postingFixture) money(t *testing.T, text string) postingPart {
	t.Helper()
	amount, err := f.pack.Money(text)
	if err != nil {
		t.Fatal(err)
	}
	return postingPart{Amount: amount, TaxType: "vat", Component: "TAXLB"}
}

// postEarlyPayment books the tax, a receipt effective on the early value day
// and the allocation that spends that receipt on the tax.
func (f postingFixture) postEarlyPayment(t *testing.T, tax, paid, allocated string) {
	t.Helper()
	assessment := f.entry("assessment")
	assessment.Parts[0].Amount = f.money(t, tax).Amount
	receipt := f.payment()
	receipt.EffectiveOn = earlyValueDay
	receipt.Parts[0].Amount = f.money(t, paid).Amount
	f.mustPost(t, assessment)
	f.mustPost(t, receipt)
	spend := f.money(t, allocated)
	spend.Debit = postingTarget{AccountID: f.account.ID, CreditID: testCreditID}
	spend.Credit = postingTarget{AccountID: f.account.ID, LiabilityID: 42}
	allocation := f.entry("allocation")
	allocation.MovementInstruction = MovementInstruction{Kind: allocationKind, Source: accountingSource}
	allocation.EffectiveOn = earlyValueDay
	allocation.Parts = []postingPart{spend}
	f.mustPost(t, allocation)
}

func (f postingFixture) collectableArrears(t *testing.T, cutoff time.Time) string {
	t.Helper()
	var arrears string
	err := f.store.WithTx(t.Context(), func(ctx context.Context, tx pgx.Tx) error {
		state, err := readBalanceSources(ctx, tx)
		if err != nil {
			return err
		}
		b := BalanceSnapshot{Reference: f.account.Reference, Registration: "reg-1", TaxType: "vat", Currency: f.pack.Currency}
		ledger, err := b.read(ctx, tx, f.pack, cutoff, state)
		if err != nil {
			return err
		}
		amount, err := ledger.CollectableArrears()
		arrears = amount.String()
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	return arrears
}

type balanceWant struct {
	kind, debit, credit, amount, available, arrears, notYetDue string
}

func (f postingFixture) wantBalance(t *testing.T, label string, cutoff time.Time, want balanceWant) {
	t.Helper()
	b := f.balanceAt(t, cutoff)
	got := balanceWant{b.Kind, b.Debit, b.Credit, b.Amount, b.AvailableCredit, f.collectableArrears(t, cutoff), b.NotYetDue}
	if want.notYetDue == "" {
		want.notYetDue = "0.00"
	}
	if got != want {
		t.Fatalf("%s = %+v, want %+v", label, got, want)
	}
}

func TestBalanceEarlyPaymentSettlesTaxBeforeItsDueDay(t *testing.T) {
	t.Parallel()
	f, recorded := earlyFixture(t)
	f.postEarlyPayment(t, "12.34", "12.34", "12.34")
	// The allocation never shows without the tax it settles: no credit is
	// left to refund and nothing is owed, before or after the due day.
	settled := balanceWant{kind: "none", debit: "24.68", credit: "24.68", amount: "0.00", available: "0.00", arrears: "0.00"}
	f.wantBalance(t, "before the due day", recorded, settled)
	f.wantBalance(t, "after the due day", time.Date(2026, 1, 26, 12, 0, 0, 0, time.UTC), settled)
	if b := f.balanceAt(t, recorded); b.Unpaid {
		t.Fatalf("settled tax is unpaid: %+v", b)
	}
}

func TestBalanceEarlyOverpaymentKeepsOnlyTheUnspentLot(t *testing.T) {
	t.Parallel()
	f, recorded := earlyFixture(t)
	f.postEarlyPayment(t, "12.34", "20.00", "12.34")
	left := balanceWant{kind: "credit", debit: "24.68", credit: "32.34", amount: "7.66", available: "7.66", arrears: "0.00"}
	f.wantBalance(t, "before the due day", recorded, left)
	f.wantBalance(t, "after the due day", time.Date(2026, 1, 26, 12, 0, 0, 0, time.UTC), left)
}

func TestBalanceEarlyPartPaymentLeavesTheRestUntilDue(t *testing.T) {
	t.Parallel()
	f, recorded := earlyFixture(t)
	f.postEarlyPayment(t, "12.34", "5.00", "5.00")
	// Only the part that was paid counts before the due day. The balance of
	// the tax is posted but not yet effective.
	f.wantBalance(t, "before the due day", recorded,
		balanceWant{kind: "none", debit: "10.00", credit: "10.00", amount: "0.00", available: "0.00", arrears: "0.00", notYetDue: "7.34"})
	f.wantBalance(t, "after the due day", time.Date(2026, 1, 26, 12, 0, 0, 0, time.UTC),
		balanceWant{kind: "debit", debit: "17.34", credit: "10.00", amount: "7.34", available: "0.00", arrears: "7.34"})
}

func TestBalanceEarlyRefundNeverShowsWithoutTheCreditItDraws(t *testing.T) {
	t.Parallel()
	f, recorded := earlyFixture(t)
	// The credit takes effect on the due day. The refund is paid out before it.
	credit := f.payment()
	credit.EffectiveOn = dueDay
	refund := f.money(t, "12.34")
	refund.Debit = postingTarget{AccountID: f.account.ID, CreditID: testCreditID}
	paid := postingEntry{
		MovementInstruction: MovementInstruction{Kind: refundKind, Source: testPayments},
		BusinessReference:   "refund-1", EffectiveOn: earlyValueDay, Parts: []postingPart{refund},
	}
	f.mustPost(t, credit)
	f.mustPost(t, paid)
	spent := balanceWant{kind: "none", debit: "12.34", credit: "12.34", amount: "0.00", available: "0.00", arrears: "0.00"}
	f.wantBalance(t, "before the credit is effective", recorded, spent)
	f.wantBalance(t, "after the credit is effective", time.Date(2026, 1, 26, 12, 0, 0, 0, time.UTC), spent)
}

func TestBalanceUnpaidTaxStaysOutUntilDue(t *testing.T) {
	t.Parallel()
	f, recorded := earlyFixture(t)
	f.mustPost(t, f.entry("assessment"))
	f.wantBalance(t, "before the due day", recorded,
		balanceWant{kind: "none", debit: "0.00", credit: "0.00", amount: "0.00", available: "0.00", arrears: "0.00", notYetDue: "12.34"})
	// On its due day the tax is a debit and leaves the not yet due figure.
	f.wantBalance(t, "on the due day", time.Date(2026, 1, 25, 12, 0, 0, 0, time.UTC),
		balanceWant{kind: "debit", debit: "12.34", credit: "0.00", amount: "12.34", available: "0.00", arrears: "12.34"})
	f.wantBalance(t, "after the due day", time.Date(2026, 1, 26, 12, 0, 0, 0, time.UTC),
		balanceWant{kind: "debit", debit: "12.34", credit: "0.00", amount: "12.34", available: "0.00", arrears: "12.34"})
}

func TestBalanceNotYetDueLeavesWhenPaidEarly(t *testing.T) {
	t.Parallel()
	f, recorded := earlyFixture(t)
	f.postEarlyPayment(t, "20.00", "20.00", "20.00")
	if b := f.balanceAt(t, recorded); b.NotYetDue != "0.00" {
		t.Fatalf("tax paid before its due day is still not yet due: %+v", b)
	}
}
