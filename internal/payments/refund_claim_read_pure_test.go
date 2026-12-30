package payments

import (
	"errors"
	"testing"
	"time"

	"github.com/mtjikuzu/civiclevy/internal/auth"
	"github.com/mtjikuzu/civiclevy/internal/clock"
	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/domain"
	"github.com/mtjikuzu/civiclevy/internal/testpack"
)

func refundReadPack(t *testing.T) *countrypack.Pack {
	t.Helper()
	pack, err := testpack.Default(clock.NewFixedClock(time.Date(2026, 12, 15, 12, 0, 0, 0, time.UTC)))
	if err != nil {
		t.Fatal(err)
	}
	return pack
}

func TestRefundClaimAgeDays(t *testing.T) {
	t.Parallel()
	pack := refundReadPack(t)
	created := time.Date(2026, 12, 15, 12, 0, 0, 0, time.UTC)
	for _, tc := range []struct {
		name string
		now  time.Time
		want int
	}{
		{"same day", time.Date(2026, 12, 15, 23, 59, 0, 0, time.UTC), 0},
		{"next day", time.Date(2026, 12, 16, 0, 1, 0, 0, time.UTC), 1},
		{"three days", time.Date(2026, 12, 18, 0, 1, 0, 0, time.UTC), 3},
		{"before creation", time.Date(2026, 12, 14, 23, 59, 0, 0, time.UTC), 0},
	} {
		if got := refundClaimAgeDays(pack, created, tc.now); got != tc.want {
			t.Errorf("%s: age = %d, want %d", tc.name, got, tc.want)
		}
	}
}

func TestBuildRefundClaimSummary(t *testing.T) {
	t.Parallel()
	pack := refundReadPack(t)
	now := time.Date(2026, 12, 15, 12, 0, 0, 0, time.UTC)
	base := storedRefundClaim{
		Reference: "refund-1", Taxpayer: "TP-1", AccountReference: "ACC-1", TaxType: "vat",
		PayoutAccountReference: "payout-1", AmountMinor: 20000, Currency: pack.Currency,
		FractionalDigits: pack.FractionalDigits, State: refundSubmitted,
		CreatedAt: now.AddDate(0, 0, -2), Revision: 1,
	}
	for _, tc := range []struct {
		name   string
		change func(*storedRefundClaim, *RefundLedger)
		check  func(*testing.T, RefundClaimSummary)
	}{
		{
			name: "set off in part",
			change: func(_ *storedRefundClaim, l *RefundLedger) {
				l.SetOffs = []RefundLedgerSetOff{{LiabilityReference: "LIAB-1", TaxType: "paye", Amount: "75.00"}}
				l.Payable = &RefundLedgerPayable{Amount: "125.00", Interest: "0.00", State: "raised"}
			},
			check: func(t *testing.T, got RefundClaimSummary) {
				t.Helper()
				if got.Amount != "200.00" || got.Residual != "125.00" || got.Interest != "0.00" ||
					len(got.SetOffs) != 1 || got.SetOffs[0].LiabilityReference != "LIAB-1" ||
					got.SetOffs[0].TaxType != "paye" || got.SetOffs[0].Amount != "75.00" ||
					got.Payout == nil || *got.Payout != (RefundClaimPayout{AccountReference: "payout-1", Amount: "125.00", State: "raised"}) ||
					got.AgeDays != 2 || got.Reference != "refund-1" || got.State != refundSubmitted {
					t.Fatalf("summary = %+v", got)
				}
			},
		},
		{
			name: "no set-off or payable",
			check: func(t *testing.T, got RefundClaimSummary) {
				t.Helper()
				if got.Residual != "200.00" || got.Interest != "0.00" || got.SetOffs == nil ||
					len(got.SetOffs) != 0 || got.Payout != nil {
					t.Fatalf("summary = %+v", got)
				}
			},
		},
		{
			name: "multiple set-offs with interest",
			change: func(_ *storedRefundClaim, l *RefundLedger) {
				l.SetOffs = []RefundLedgerSetOff{
					{LiabilityReference: "LIAB-1", TaxType: "paye", Amount: "50.00"},
					{LiabilityReference: "LIAB-2", TaxType: "income_tax", Amount: "25.00"},
				}
				l.Payable = &RefundLedgerPayable{Amount: "126.50", Interest: "1.50", State: "settled"}
			},
			check: func(t *testing.T, got RefundClaimSummary) {
				t.Helper()
				if got.Residual != "125.00" || got.Interest != "1.50" || len(got.SetOffs) != 2 ||
					got.Payout == nil || got.Payout.Amount != "126.50" || got.Payout.State != "settled" {
					t.Fatalf("summary = %+v", got)
				}
			},
		},
	} {
		claim := base
		var ledger RefundLedger
		if tc.change != nil {
			tc.change(&claim, &ledger)
		}
		got, err := buildRefundClaimSummary(refundClaimSummaryInput{Claim: claim, Ledger: ledger, Pack: pack, Now: now})
		if err != nil {
			t.Fatalf("%s: %v", tc.name, err)
		}
		tc.check(t, got)
	}
}

func TestBuildRefundClaimSummaryFailsClosed(t *testing.T) {
	t.Parallel()
	pack := refundReadPack(t)
	now := time.Date(2026, 12, 15, 12, 0, 0, 0, time.UTC)
	base := storedRefundClaim{
		Reference: "refund-1", Taxpayer: "TP-1", AccountReference: "ACC-1", TaxType: "vat",
		PayoutAccountReference: "payout-1", AmountMinor: 20000, Currency: pack.Currency,
		FractionalDigits: pack.FractionalDigits, State: refundSubmitted, CreatedAt: now, Revision: 1,
	}
	for _, tc := range []struct {
		name   string
		change func(*refundClaimSummaryInput)
	}{
		{"missing pack", func(in *refundClaimSummaryInput) { in.Pack = nil }},
		{"other currency", func(in *refundClaimSummaryInput) { in.Claim.Currency = "other" }},
		{"other scale", func(in *refundClaimSummaryInput) { in.Claim.FractionalDigits++ }},
		{"set-off above amount", func(in *refundClaimSummaryInput) {
			in.Ledger.SetOffs = []RefundLedgerSetOff{{LiabilityReference: "LIAB-1", Amount: "200.01"}}
		}},
		{"zero set-off", func(in *refundClaimSummaryInput) {
			in.Ledger.SetOffs = []RefundLedgerSetOff{{LiabilityReference: "LIAB-1", Amount: "0.00"}}
		}},
		{"malformed set-off", func(in *refundClaimSummaryInput) {
			in.Ledger.SetOffs = []RefundLedgerSetOff{{LiabilityReference: "LIAB-1", Amount: "bad"}}
		}},
		{"malformed interest", func(in *refundClaimSummaryInput) {
			in.Ledger.Payable = &RefundLedgerPayable{Amount: "10.00", Interest: "bad", State: "raised"}
		}},
		{"malformed payable", func(in *refundClaimSummaryInput) {
			in.Ledger.Payable = &RefundLedgerPayable{Amount: "bad", Interest: "0.00", State: "raised"}
		}},
		{"blank payable state", func(in *refundClaimSummaryInput) {
			in.Ledger.Payable = &RefundLedgerPayable{Amount: "10.00", Interest: "0.00"}
		}},
	} {
		in := refundClaimSummaryInput{Claim: base, Pack: pack, Now: now}
		tc.change(&in)
		if _, err := buildRefundClaimSummary(in); !errors.Is(err, domain.ErrUnavailable) {
			t.Errorf("%s: err = %v, want unavailable", tc.name, err)
		}
	}
}

func TestRefundAgentClaimsFilterAndRefusal(t *testing.T) {
	t.Parallel()
	pack := refundReadPack(t)
	now := time.Date(2026, 12, 15, 12, 0, 0, 0, time.UTC)
	actor := auth.Principal{ID: refundTestAgent, Roles: []auth.Role{auth.RoleApplicant}}
	rows := []storedRefundClaim{{Reference: "refund-vat", TaxType: "vat"}, {Reference: "refund-paye", TaxType: "paye"}}
	mandate := refundTestMandate()
	mandate.TaxTypes = []string{"vat"}
	got, err := refundAgentClaims(rows, []AccountMandate{mandate}, actor, payoutTestTaxpayer, pack, now)
	if err != nil || len(got) != 1 || got[0].Reference != "refund-vat" {
		t.Fatalf("filtered claims = %+v, %v", got, err)
	}
	mandate.TaxTypes = nil
	got, err = refundAgentClaims(rows, []AccountMandate{mandate}, actor, payoutTestTaxpayer, pack, now)
	if err != nil || len(got) != 2 {
		t.Fatalf("all-type mandate = %+v, %v", got, err)
	}
	other := refundTestMandate()
	other.Client = "other-taxpayer"
	if _, err := refundAgentClaims(rows, []AccountMandate{other}, actor, payoutTestTaxpayer, pack, now); !errors.Is(err, domain.ErrNotFound) {
		t.Fatalf("other client mandate = %v", err)
	}
	mandate.Actions = []string{"read_account"}
	if _, err := refundAgentClaims(rows, []AccountMandate{mandate}, actor, payoutTestTaxpayer, pack, now); !refundForbiddenReason(err) {
		t.Fatalf("missing action = %v", err)
	}
}

func refundForbiddenReason(err error) bool {
	var denied *domain.Error
	return errors.As(err, &denied) && denied.Code() == domain.CodeForbidden &&
		denied.Reason() == domain.ReasonMandateActionMissing
}

func TestRefundClaimLedgerLookup(t *testing.T) {
	t.Parallel()
	row := storedRefundClaim{Reference: "refund-1", RefundReference: "alt-refund"}
	ledger := refundLedger(refundReadPack(t).Currency)
	ledger.refundLedger = RefundLedger{
		RefundReference: "alt-refund",
		SetOffs:         []RefundLedgerSetOff{{LiabilityReference: "LIAB-1", TaxType: "paye", Amount: "75.00"}},
	}
	got, err := (refundClaims{ledger: ledger}).claimLedger(t.Context(), row)
	if err != nil || got.RefundReference != "alt-refund" || len(got.SetOffs) != 1 ||
		len(ledger.refundLedgerCalls) != 2 || ledger.refundLedgerCalls[0] != "refund-1" ||
		ledger.refundLedgerCalls[1] != "alt-refund" {
		t.Fatalf("fallback ledger = %+v calls %v err %v", got, ledger.refundLedgerCalls, err)
	}
	empty := &refundTestLedger{refundLedgerErr: domain.ErrNotFound}
	got, err = (refundClaims{ledger: empty}).claimLedger(t.Context(), row)
	if err != nil || got.RefundReference != "refund-1" || len(got.SetOffs) != 0 || got.Payable != nil {
		t.Fatalf("missing ledger = %+v, %v", got, err)
	}
	failing := &refundTestLedger{refundLedgerErr: errors.New("ledger unavailable")}
	if _, err := (refundClaims{ledger: failing}).claimLedger(t.Context(), row); !errors.Is(err, domain.ErrUnavailable) {
		t.Fatalf("failing ledger = %v", err)
	}
}
