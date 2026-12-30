package wiring

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/mtjikuzu/civiclevy/internal/accounting"
	"github.com/mtjikuzu/civiclevy/internal/auth"
	"github.com/mtjikuzu/civiclevy/internal/clock"
	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/payments"
	"github.com/mtjikuzu/civiclevy/internal/server"
)

const (
	settlementAccount = "provider_cash"
	reportHeader      = "sequence_no,statement_on,opening_balance,closing_balance\n"
	reportColumns     = "entry_reference,value_on,amount,reference_text,reference\n"
)

func configureSettlement(pack *countrypack.Pack) {
	bank := pack.Accounting.BankAccounts[0]
	bank.Code = settlementAccount
	pack.Accounting.BankAccounts = append(pack.Accounting.BankAccounts, bank)
	pack.Payments.Channels[0].BankAccount = settlementAccount
	pack.Payments.Channels[0].SettlementDays = 1
}

func TestProviderReportReconcilesThreeCallbacksWithoutNewPayments(t *testing.T) {
	t.Parallel()
	svc, registry, ledger, pack := paymentNoticeServices(t, configureSettlement)
	handler := server.New(svc.Clock, registry, nil, auth.NewSyntheticResolver(DemoPrincipals()), Routes(pack, svc)...)
	for _, entry := range []string{"REF-A", "REF-B", "REF-C"} {
		postBankCallback(t, handler, svc, entry, "")
	}
	drainPaymentAnswers(t, svc.Dispatcher)
	const report = reportHeader + "1,2026-12-15,0.00,150.00\n" + reportColumns +
		"REF-C,2026-12-15,50.00,,\nREF-A,2026-12-15,50.00,,\nREF-B,2026-12-15,50.00,,\n"
	uploadBankCSV(t, accounting.NewBankStatementHandler(ledger, pack, svc.Clock), settlementAccount, report, http.StatusOK)
	drainPaymentAnswers(t, svc.Dispatcher)
	officer, err := accounting.NewRequests(ledger, pack, svc.Clock).OfficerHandler()
	if err != nil {
		t.Fatal(err)
	}
	assertReportReconciled(t, officer)
	assertSettlementPayments(t, svc, 3)
}

func assertReportReconciled(t *testing.T, handler http.Handler) {
	t.Helper()
	ctx := auth.WithPrincipal(t.Context(), auth.Principal{
		ID: "treasury-a", Roles: []auth.Role{"treasury_officer"}, Office: "A", Offices: []auth.Office{"A"},
	})
	const body = `{"bank_account":"provider_cash","from_on":"2026-12-15","to_on":"2026-12-15"}`
	req := httptest.NewRequestWithContext(ctx, http.MethodPost, accounting.BankReconciliationsPath, strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Idempotency-Key", "open-settlement")
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	var result accounting.BankReconciliation
	if err := json.Unmarshal(rec.Body.Bytes(), &result); err != nil || rec.Code != http.StatusOK ||
		len(result.Matched) != 3 || result.Unexplained != "0.00" || result.BookBalance != "150.00" {
		t.Fatalf("reconciliation = %d %s, %v", rec.Code, rec.Body, err)
	}
}

func assertSettlementPayments(t *testing.T, svc *Services, want int64) {
	t.Helper()
	st := svc.PaymentsStore
	paid := countRows(t, st, `SELECT count(*) FROM payments.payment`)
	messages := countRows(t, st, `SELECT count(*) FROM payments.outbox WHERE event_type=$1`, payments.PaymentClearedType)
	matched := countRows(t, st, `SELECT count(DISTINCT p.reference) FROM payments.payment p
		JOIN payments.payment_part pt ON pt.payment_reference=p.reference
		JOIN payments.bank_line b ON b.payment_reference=p.reference AND b.entry_reference=pt.provider_reference
		WHERE p.state='cleared' AND b.outcome='matched' AND pt.provider='example_bank'
		AND p.bank_account=$1 AND b.bank_account=$1`, settlementAccount)
	if paid != want || matched != want || messages != want {
		t.Fatalf("payments=%d matched=%d messages=%d, want %d each", paid, matched, messages, want)
	}
}

func TestProviderReportCreatesOnePaymentWithoutCallback(t *testing.T) {
	t.Parallel()
	svc, _, ledger, pack := paymentNoticeServices(t, configureSettlement)
	const report = reportHeader + "1,2026-12-15,0.00,50.00\n" + reportColumns + "LATE,2026-12-14,50.00,,\n"
	uploadBankCSV(t, accounting.NewBankStatementHandler(ledger, pack, svc.Clock), settlementAccount, report, http.StatusOK)
	drainPaymentAnswers(t, svc.Dispatcher)
	if err := svc.PaymentsJobs.BankLines.RunDaily(t.Context(), "catch-up"); err != nil {
		t.Fatal(err)
	}
	assertSettlementPayments(t, svc, 1)
	drainPaymentAnswers(t, svc.Dispatcher)
	if countRows(t, ledger, `SELECT count(*) FROM bank_statement_line WHERE state='matched' AND entry_reference='LATE'`) != 1 {
		t.Fatal("late receipt failed to reconcile")
	}
}

func TestProviderSettlementWatchNamesOnlyMissingCallbackOnce(t *testing.T) {
	t.Parallel()
	svc, registry, ledger, pack := paymentNoticeServices(t, configureSettlement)
	handler := server.New(svc.Clock, registry, nil, auth.NewSyntheticResolver(DemoPrincipals()), Routes(pack, svc)...)
	for _, entry := range []string{"DAY-ONE", "MISSING", "DAY-TWO"} {
		postBankCallback(t, handler, svc, entry, "")
	}
	drainPaymentAnswers(t, svc.Dispatcher)
	upload := accounting.NewBankStatementHandler(ledger, pack, svc.Clock)
	const first = reportHeader + "1,2026-12-15,0.00,50.00\n" + reportColumns + "DAY-ONE,2026-12-15,50.00,,\n"
	const second = reportHeader + "2,2026-12-16,50.00,100.00\n" + reportColumns + "DAY-TWO,2026-12-15,50.00,,\n"
	uploadBankCSV(t, upload, settlementAccount, first, http.StatusOK)
	drainPaymentAnswers(t, svc.Dispatcher)
	watch := payments.ProviderSettlementWatch{Store: svc.PaymentsStore, Pack: pack}
	watch.Clock = clock.NewFixedClock(svc.Clock.Now().AddDate(0, 0, 1))
	if err := watch.RunDaily(t.Context(), "boundary"); err != nil {
		t.Fatal(err)
	}
	const alerts = `SELECT count(*) FROM core.history_record WHERE action='provider_settlement_alert_raised'`
	if countRows(t, svc.PaymentsStore, alerts) != 0 {
		t.Fatal("alert within settlement period")
	}
	uploadBankCSV(t, upload, settlementAccount, second, http.StatusOK)
	drainPaymentAnswers(t, svc.Dispatcher)
	for day := 2; day <= 3; day++ {
		watch.Clock = clock.NewFixedClock(svc.Clock.Now().AddDate(0, 0, day))
		if err := watch.RunDaily(t.Context(), "overdue"); err != nil {
			t.Fatal(err)
		}
	}
	if countRows(t, svc.PaymentsStore, alerts) != 1 ||
		countRows(t, svc.PaymentsStore, alerts+` AND metadata->>'provider_reference'='MISSING'
			AND metadata->>'provider'='example_bank' AND metadata->>'bank_account'=$1`, settlementAccount) != 1 {
		t.Fatal("expected one alert naming the omitted callback")
	}
}
