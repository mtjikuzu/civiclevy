package accounting

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/mtjikuzu/civiclevy/internal/audit"
	"github.com/mtjikuzu/civiclevy/internal/auth"
	"github.com/mtjikuzu/civiclevy/internal/clock"
)

func TestTrialBalanceThroughPeriodEndAndTaxpayerControls(t *testing.T) {
	t.Parallel()
	f := newPostingFixture(t)
	ctx := t.Context()
	first, err := f.post(ctx, f.entry("first"), f.payment())
	if err != nil {
		t.Fatal(err)
	}
	extendTrialTotals(t, f)
	f.clock = clock.NewFixedClock(first.RecordedAt.Add(31 * 24 * time.Hour))
	other := f.entry("second")
	other.Parts[0].Debit = postingTarget{AccountID: f.openSecondAccount(t), LiabilityID: 43}
	second, err := f.post(ctx, other)
	if err != nil {
		t.Fatal(err)
	}

	const march = "2026-03"
	trialRequest(t, f, march, "?final=true", http.StatusConflict)
	lag := trialRead(t, f, march)
	if lag.TotalsCurrent || lag.CompleteThroughJournal != first.Reference {
		t.Fatalf("provisional = %+v", lag)
	}
	checkTrialLeaves(t, f, lag, "24.68", "12.34")
	extendTrialTotals(t, f)
	for _, tc := range []struct{ month, through, total, receivable string }{
		{february, first.Reference, "24.68", "12.34"},
		{march, second.Reference, "37.02", "24.68"},
	} {
		got := trialRead(t, f, tc.month)
		if !got.TotalsCurrent || got.CompleteThroughJournal != tc.through || got.Period != tc.month || got.Currency != f.pack.Currency {
			t.Fatalf("period cutoff = %+v", got)
		}
		checkTrialLeaves(t, f, got, tc.total, tc.receivable)
	}

	// Change the projection alone. The control must still see the original lines.
	_, err = f.store.Exec(ctx, `UPDATE period_total SET debit_minor=debit_minor+1
		WHERE ledger_account='1100' AND period=$1`, march)
	if err != nil {
		t.Fatal(err)
	}
	for _, leaf := range trialRead(t, f, march).Accounts {
		if leaf.Code == "1100" && (leaf.Control.Matches || leaf.Control.TaxpayerBalance != "24.68" || leaf.Balance != "24.69") {
			t.Fatalf("undetected control difference = %+v", leaf)
		}
	}
}

func TestTrialBalanceRefusesOutOfRangeTotals(t *testing.T) {
	t.Parallel()
	f := newPostingFixture(t)
	trialRequest(t, f, february, "", http.StatusNotFound)
	if _, err := f.post(t.Context(), f.entry("assessment"), f.payment()); err != nil {
		t.Fatal(err)
	}
	extendTrialTotals(t, f)
	// Each leaf fits in minor units, but the sum of the two debits does not.
	_, err := f.store.Exec(t.Context(), `UPDATE period_total SET debit_minor=9223372036854775807
		WHERE ledger_account='1100'`)
	if err != nil {
		t.Fatal(err)
	}
	trialRequest(t, f, february, "", http.StatusInternalServerError)
}

func extendTrialTotals(t *testing.T, f postingFixture) {
	t.Helper()
	w := jobWorker(t, f.store, f.clock.Now())
	if err := w.ExtendPeriodTotals(t.Context(), f.pack); err != nil {
		t.Fatal(err)
	}
}

func trialRequest(t *testing.T, f postingFixture, month, query string, status int) []byte {
	t.Helper()
	actor := auth.Principal{ID: "reader", Roles: []auth.Role{officer}, Office: "A", Offices: []auth.Office{"A"}}
	ctx := auth.WithPrincipal(t.Context(), actor)
	path := "/api/v1/accounting-periods/" + month + "/trial-balance"
	req := httptest.NewRequestWithContext(ctx, http.MethodGet, path+query, nil)
	res := httptest.NewRecorder()
	NewPeriodHandler(f.store, f.pack, audit.NewWriter(f.clock)).ServeHTTP(res, req)
	if res.Code != status {
		t.Fatalf("trial balance = %d %s, want %d", res.Code, res.Body, status)
	}
	return res.Body.Bytes()
}

func trialRead(t *testing.T, f postingFixture, month string) TrialBalance {
	t.Helper()
	var got TrialBalance
	if err := json.Unmarshal(trialRequest(t, f, month, "", http.StatusOK), &got); err != nil {
		t.Fatal(err)
	}
	return got
}

func checkTrialLeaves(t *testing.T, f postingFixture, got TrialBalance, total, receivable string) {
	t.Helper()
	if got.TotalDebit != total || got.TotalCredit != total {
		t.Fatalf("debits %s, credits %s, want %s each", got.TotalDebit, got.TotalCredit, total)
	}
	leaves := make(map[string]bool)
	for _, a := range f.pack.Accounting.Chart {
		if a.Leaf {
			leaves[a.Code] = a.TaxpayerLevel
		}
	}
	for _, a := range got.Accounts {
		taxpayer, ok := leaves[a.Code]
		if !ok || taxpayer != (a.Control != nil) {
			t.Fatalf("unexpected leaf or control = %+v", a)
		}
		delete(leaves, a.Code)
		if taxpayer && (!a.Control.Matches || a.Control.TaxpayerBalance != a.Balance) {
			t.Fatalf("%s control = %+v, balance %s", a.Code, a.Control, a.Balance)
		}
		checkTrialAmounts(t, a, receivable)
	}
	if len(leaves) != 0 {
		t.Fatalf("missing leaves = %v", leaves)
	}
}

func checkTrialAmounts(t *testing.T, a TrialBalanceAccount, receivable string) {
	t.Helper()
	debit, credit, balance := "0.00", "0.00", "0.00"
	switch a.Code {
	case "1100":
		debit, balance = receivable, receivable
	case "4100":
		credit, balance = receivable, receivable
	case "1030":
		debit, balance = "12.34", "12.34"
	case "2100":
		credit, balance = "12.34", "12.34"
	}
	if a.Debit != debit || a.Credit != credit || a.Balance != balance {
		t.Fatalf("leaf %+v, want debit %s credit %s balance %s", a, debit, credit, balance)
	}
}
