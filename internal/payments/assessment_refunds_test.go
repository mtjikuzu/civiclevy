package payments

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/mtjikuzu/civiclevy/internal/clock"
	"github.com/mtjikuzu/civiclevy/internal/domain"
	"github.com/mtjikuzu/civiclevy/internal/testpack"
)

func TestAssessmentAmount(t *testing.T) {
	t.Parallel()
	pack, err := testpack.Default(clock.NewFixedClock(time.Date(2026, 12, 15, 12, 0, 0, 0, time.UTC)))
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name, net, free, held, amount, state string
		wantErr                              error
	}{
		{"account limit", "300.00", "250.00", "0.00", "250.00", refundSubmitted, nil},
		{"net limit at floor", "10.00", "150.00", "100.00", "10.00", refundSubmitted, nil},
		{"held portion", "150.01", "150.00", "100.00", "150.01", refundVerifying, nil},
		{"below floor", "9.99", "250.00", "0.00", "9.99", refundCarriedForward, nil},
		{"nothing due", "0.00", "250.00", "0.00", "", "", nil},
		{"invalid balance", "bad", "250.00", "0.00", "", "", domain.ErrUnavailable},
		{"inconsistent lots", "250.00", "250.00", "1.00", "", "", domain.ErrUnavailable},
	} {
		c := RefundClaim{RefundableNetCredit: tc.net}
		credit := ReservableCredit{Reservable: "250.00", Free: tc.free, Held: tc.held,
			Credits: []ReservableCreditLot{{Held: true, CreditReference: "held"}}}
		_, err := c.assessmentAmount(pack, credit, 10_00)
		if !errors.Is(err, tc.wantErr) || c.Amount != tc.amount || c.State != tc.state {
			t.Errorf("%s: claim=%+v err=%v", tc.name, c, err)
		}
	}
}

type assessmentPages struct {
	LedgerFacts
	currency string
	pages    map[string]ReservableAccountPage
	cursors  []string
	visits   []string
}

func (p *assessmentPages) ReservableAccounts(_ context.Context, cursor string, limit int) (ReservableAccountPage, error) {
	page, ok := p.pages[cursor]
	if !ok || limit != 50 {
		return ReservableAccountPage{}, domain.ErrUnavailable
	}
	p.cursors = append(p.cursors, cursor)
	return page, nil
}

func (p *assessmentPages) RefundableBalance(_ context.Context, taxpayer string, cutoff time.Time) (RefundableBalance, error) {
	p.visits = append(p.visits, taxpayer)
	return RefundableBalance{Taxpayer: taxpayer, Cutoff: cutoff, Currency: p.currency,
		RefundableNetCredit: "25.00", Accounts: []RefundableAccount{{AccountReference: "account-" + taxpayer, TaxType: "vat"}}}, nil
}

func TestAssessmentRefundsVisitsEachAccountOnceAcrossPages(t *testing.T) {
	t.Parallel()
	st, pack, c := payoutTestRuntime(t)
	pages := &assessmentPages{currency: pack.Currency, pages: make(map[string]ReservableAccountPage)}
	var want []string
	cursors := []string{"", "middle", "end"}
	for i, cursor := range cursors {
		var page ReservableAccountPage
		if i+1 < len(cursors) {
			page.NextCursor = cursors[i+1]
		}
		for len(page.Accounts) < 50 && len(want) < 120 {
			id := fmt.Sprintf("owner-%03d", len(want))
			want = append(want, id)
			page.Accounts = append(page.Accounts, ReservableAccount{TaxpayerReference: id,
				Credit: ReservableCredit{AccountReference: "account-" + id, Currency: pack.Currency,
					Reservable: "25.00", Free: "25.00", Held: "0.00"}})
		}
		pages.pages[cursor] = page
	}
	job := AssessmentRefunds{Store: st, Pack: pack, Clock: c, Ledger: pages}
	if err := job.RunDaily(t.Context(), ""); err != nil || len(pages.cursors) != 0 {
		t.Fatalf("claim-only pack read pages %v, %v", pages.cursors, err)
	}
	policy := pack.Payments.Refunds.TaxTypes["vat"]
	policy.IntakeMode = RefundIntakeAssessment
	pack.Payments.Refunds.TaxTypes["vat"] = policy
	if err := job.RunDaily(t.Context(), ""); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(pages.cursors, cursors) || !slices.Equal(pages.visits, want) {
		t.Fatalf("pages=%v visits=%v", pages.cursors, pages.visits)
	}
	var notices int
	if err := st.QueryRow(t.Context(), "SELECT count(*) FROM payments.outbox").Scan(&notices); err != nil || notices != 120 {
		t.Fatalf("assessment notices=%d err=%v", notices, err)
	}
}

func TestAssessmentScanRejectsMissingFactsAndSkipsManualTypes(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	if err := (AssessmentRefunds{}).RunDaily(ctx, ""); !errors.Is(err, domain.ErrUnavailable) {
		t.Fatalf("missing dependencies: %v", err)
	}
	now := time.Date(2026, 12, 15, 12, 0, 0, 0, time.UTC)
	pack, err := testpack.Default(clock.NewFixedClock(now))
	if err != nil {
		t.Fatal(err)
	}
	ledger := refundLedger(pack.Currency)
	s := refundClaims{ledger: ledger, pack: pack}
	account := ReservableAccount{TaxpayerReference: payoutTestTaxpayer, Credit: ledger.credit}
	run := JobRun{Cutoff: now}
	if err := s.assess(ctx, nil, run, account); err != nil {
		t.Fatalf("manual type: %v", err)
	}
	ledger.balanceErr = domain.ErrUnavailable
	if err := s.assess(ctx, nil, run, account); !errors.Is(err, domain.ErrUnavailable) {
		t.Fatalf("unavailable balance: %v", err)
	}
	scan := assessmentScan{ledger: &assessmentPages{}, claims: s}
	if _, err := scan.next(ctx, nil, run); !errors.Is(err, domain.ErrUnavailable) {
		t.Fatalf("missing page: %v", err)
	}
	account.Credit.Currency = "other"
	scan.page.Accounts = []ReservableAccount{account}
	if _, err := scan.next(ctx, nil, run); !errors.Is(err, domain.ErrUnavailable) {
		t.Fatalf("wrong currency: %v", err)
	}
}

type assessmentOwnerLedger struct {
	*refundTestLedger
}

func (l assessmentOwnerLedger) ReservableAccounts(context.Context, string, int) (ReservableAccountPage, error) {
	other := l.credit
	other.AccountReference = "other"
	return ReservableAccountPage{Accounts: []ReservableAccount{
		{TaxpayerReference: l.balance.Taxpayer, Credit: l.credit},
		{TaxpayerReference: l.balance.Taxpayer, Credit: other},
	}}, nil
}

func TestAssessmentRefundCapsOneClaimAcrossTwoAccounts(t *testing.T) {
	t.Parallel()
	svc := payoutTestService(t, payoutRegistry(), payoutTestStepUp{valid: payoutTestCode})
	account := createPayoutTestAccount(t, svc)
	verifyRefundDestination(t, svc, account.Reference)
	policy := svc.pack.Payments.Refunds.TaxTypes["vat"]
	policy.IntakeMode = RefundIntakeAssessment
	svc.pack.Payments.Refunds.TaxTypes["vat"] = policy
	ledger := assessmentOwnerLedger{refundLedger(svc.pack.Currency)}
	job := AssessmentRefunds{Store: svc.store, Pack: svc.pack, Clock: svc.clock, Ledger: ledger}
	for _, net := range []string{"0.00", "110.00"} {
		ledger.balance.RefundableNetCredit = net
		if err := job.RunDaily(t.Context(), ""); err != nil {
			t.Fatal(err)
		}
	}
	var count int
	var ref, selected string
	var amount int64
	err := svc.store.QueryRow(t.Context(), `SELECT count(*), min(reference), min(account_reference), min(amount_minor)
		FROM payments.refund_claim`).Scan(&count, &ref, &selected, &amount)
	if err != nil || count != 1 || selected != refundTestAccount || amount != 110_00 {
		t.Fatalf("claims=%d account=%q amount=%d err=%v", count, selected, amount, err)
	}
	if entry := readHistoryEntry(t, svc.store, ref); entry.Actor != Source || entry.Metadata[MetadataJobRun] == nil {
		t.Fatalf("assessment history = %+v", entry)
	}
}

func TestAssessmentScanResumesAfterCheckpoint(t *testing.T) {
	t.Parallel()
	account := func(suffix string) ReservableAccount {
		return ReservableAccount{
			TaxpayerReference: "owner-" + suffix,
			Credit: ReservableCredit{
				AccountReference: "account-owner-" + suffix, Currency: "example",
				Reservable: "25.00", Free: "25.00", Held: "0.00",
			},
		}
	}
	pages := &assessmentPages{pages: map[string]ReservableAccountPage{
		"":   {Accounts: []ReservableAccount{account("000")}, NextCursor: "c1"},
		"c1": {Accounts: []ReservableAccount{account("001")}, NextCursor: "c2"},
		"c2": {},
	}}
	scan := assessmentScan{ledger: pages}
	if err := scan.loadPage(t.Context(), "account-owner-000"); err != nil {
		t.Fatal(err)
	}
	if len(scan.page.Accounts) != 1 ||
		scan.page.Accounts[0].Credit.AccountReference != "account-owner-001" ||
		scan.page.NextCursor != "c2" || !slices.Equal(pages.cursors, []string{"", "c1"}) {
		t.Fatalf("resumed page = %+v cursors=%v", scan.page, pages.cursors)
	}
	pages.cursors = nil
	afterLast := assessmentScan{ledger: pages}
	if err := afterLast.loadPage(t.Context(), "account-owner-999"); err != nil ||
		len(afterLast.page.Accounts) != 0 || !slices.Equal(pages.cursors, []string{"", "c1", "c2"}) {
		t.Fatalf("page after last = %+v cursors=%v err=%v", afterLast.page, pages.cursors, err)
	}
	single := &assessmentPages{pages: map[string]ReservableAccountPage{
		"": {Accounts: []ReservableAccount{account("000")}},
	}}
	lastPage := assessmentScan{ledger: single}
	if err := lastPage.loadPage(t.Context(), "account-owner-999"); err != nil ||
		len(lastPage.page.Accounts) != 0 {
		t.Fatalf("last page after checkpoint = %+v err=%v", lastPage.page, err)
	}
}
