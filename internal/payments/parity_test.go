package payments

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"testing"

	"github.com/mtjikuzu/civiclevy/internal/clock"
	"github.com/mtjikuzu/civiclevy/internal/domain"
)

const parityTestPath = "/api/v1/payment-parity-checks/" + paymentTestDay

func TestParityReadAccess(t *testing.T) {
	t.Parallel()
	svc, _ := paymentTestService(t, openHistoryStore(t))
	h := NewPaymentHandler(svc)
	assertPaymentHandlerProblem(t, h, paymentTestActor(), http.MethodGet, parityTestPath, http.StatusForbidden, "role_missing")
	assertPaymentHandlerProblem(t, h, paymentTestReader(), http.MethodGet, parityTestPath, http.StatusNotFound, "not found")
	assertPaymentHandlerProblem(t, h, paymentTestReader(), http.MethodPost, parityTestPath, http.StatusMethodNotAllowed, "")
	assertPaymentHandlerProblem(t, h, paymentTestReader(), http.MethodGet, "/api/v1/payment-parity-checks/invalid", http.StatusNotFound, "not found")
}

type parityLedger struct {
	LedgerFacts
	totals  ReceiptTotals
	pages   map[string]ReceiptReferencePage
	queries int
	failure error
}

func (l *parityLedger) ReceiptTotals(_ context.Context, q ReceiptQuery) (ReceiptTotals, error) {
	out := ReceiptTotals{Source: q.Source, BankAccount: q.BankAccount, FromOn: q.FromOn, ToOn: q.ToOn,
		Currency: l.totals.Currency, Received: ReceiptTotal{Sum: parityZero}, Reversed: ReceiptTotal{Sum: parityZero}}
	if q.BankAccount == paymentTestBank && q.FromOn <= paymentTestDay && q.ToOn >= paymentTestDay {
		out.Received, out.Reversed = l.totals.Received, l.totals.Reversed
	}
	return out, l.failure
}

func (l *parityLedger) ReceiptReferences(_ context.Context, q ReceiptDayQuery) (ReceiptReferencePage, error) {
	if q.Day != paymentTestDay || q.BankAccount != paymentTestBank || q.Source != Source || q.Limit < 1 {
		return ReceiptReferencePage{}, errors.New("unexpected reference lookup")
	}
	l.queries++
	return l.pages[q.Cursor], l.failure
}

const parityZero = "0.00"

func parityFixture(t *testing.T) (*PaymentService, LedgerParity, *parityLedger) {
	t.Helper()
	svc, pack := paymentTestService(t, openHistoryStore(t))
	ledger := &parityLedger{totals: ReceiptTotals{Currency: pack.Currency,
		Received: ReceiptTotal{Sum: parityZero}, Reversed: ReceiptTotal{Sum: parityZero}}}
	return svc, LedgerParity{Store: svc.store, Pack: pack, Clock: svc.clock, Ledger: ledger}, ledger
}

func runParity(t *testing.T, svc *PaymentService, job LedgerParity) ParityCheck {
	t.Helper()
	if err := job.RunDaily(t.Context(), paymentTestRequest); err != nil {
		t.Fatal(err)
	}
	rec := payoutHTTP(t, NewPaymentHandler(svc), paymentTestReader(), http.MethodGet, parityTestPath, "")
	var checks []ParityCheck
	if rec.Code != http.StatusOK || rec.Header().Get("Cache-Control") != "no-store" ||
		json.Unmarshal(rec.Body.Bytes(), &checks) != nil || len(checks) != 1 {
		t.Fatalf("read parity = %d %s", rec.Code, rec.Body)
	}
	return checks[0]
}

func TestParityTenPartsLessOneReversal(t *testing.T) {
	t.Parallel()
	svc, job, ledger := parityFixture(t)
	var part string
	var receipts []ReceiptEvidenceReference
	for i := range 10 {
		req := bankPaymentRequest()
		req.EntryReference = fmt.Sprintf("entry-%d", i)
		req.Cleared = true
		part = recordPayment(t, svc, req).Parts[0].Reference
		receipts = append(receipts, ReceiptEvidenceReference{Kind: ReceiptEvidenceKindReceipt, Reference: part})
	}
	event := outcomeEvent(PaymentReversedAction, part, fmt.Sprintf(`{"schema_id":"PaymentReversed","schema_version":1,
		"payment_reference":%q,"journal_reference":"journal-example"}`, part))
	consumer := NewPaymentOutcomeConsumer(job.Store, job.Pack, job.Clock, nil, nil)
	consumeOutcome(t, consumer, event)
	consumeOutcome(t, consumer, event)
	ledger.totals.Received = ReceiptTotal{Count: 10, Sum: "1252.50"}
	ledger.totals.Reversed = ReceiptTotal{Count: 1, Sum: paymentTestAmount}
	got := runParity(t, svc, job)
	want := ReceiptTotal{Count: 9, Sum: "1127.25"}
	if got.State != parityEqual || got.Difference != parityZero || got.Payments != want ||
		got.Ledger != want || got.Day != paymentTestDay || got.BankAccount != paymentTestBank || ledger.queries != 0 {
		t.Fatalf("net check = %+v, reference calls = %d", got, ledger.queries)
	}
	ledger.totals.Reversed = ReceiptTotal{Sum: parityZero}
	ledger.pages = map[string]ReceiptReferencePage{"": {References: receipts}}
	missing := ReceiptEvidenceReference{Kind: ReceiptEvidenceKindReversal, Reference: part}
	got = runParity(t, svc, job)
	if got.State != parityDifferent || got.Difference != "-125.25" || !slices.Equal(got.PaymentsOnly, []ReceiptEvidenceReference{missing}) {
		t.Fatalf("missing reversal = %+v", got)
	}
}

func TestParityNamesUnansweredPartAndRerunKeepsOneCheck(t *testing.T) {
	t.Parallel()
	svc, job, ledger := parityFixture(t)
	created := clearedOutcomePart(t, svc, paymentTestAmount, "")
	want := ReceiptEvidenceReference{Kind: ReceiptEvidenceKindReceipt, Reference: created.Parts[0].Reference}
	for range 2 {
		got := runParity(t, svc, job)
		if got.State != parityDifferent || got.Difference != paymentTestAmount ||
			!slices.Equal(got.PaymentsOnly, []ReceiptEvidenceReference{want}) || len(got.LedgerOnly) != 0 {
			t.Fatalf("missing receipt = %+v", got)
		}
	}
	if paymentCount(t, job.Store, "SELECT count(*) FROM payments.parity_check") != 1 ||
		paymentCount(t, job.Store, "SELECT count(*) FROM core.history_record WHERE action=$1", parityAlertAction) != 1 {
		t.Fatal("expected one check and one alert")
	}
	ledger.failure = domain.ErrUnavailable
	if err := job.RunDaily(t.Context(), paymentTestRequest); !errors.Is(err, domain.ErrUnavailable) {
		t.Fatalf("ledger error = %v", err)
	}
}

func TestParityWeeklyComparisonFindsSubstitutionAcrossPages(t *testing.T) {
	t.Parallel()
	svc, job, ledger := parityFixture(t)
	first := clearedOutcomePart(t, svc, paymentTestAmount, "first")
	second := clearedOutcomePart(t, svc, paymentTestAmount, "second")
	ledger.totals.Received = ReceiptTotal{Count: 2, Sum: "250.50"}
	if got := runParity(t, svc, job); got.State != parityEqual || ledger.queries != 0 {
		t.Fatalf("daily parity = %+v", got)
	}
	common := ReceiptEvidenceReference{Kind: ReceiptEvidenceKindReceipt, Reference: first.Parts[0].Reference}
	other := ReceiptEvidenceReference{Kind: ReceiptEvidenceKindReceipt, Reference: "other-part"}
	ledger.pages = map[string]ReceiptReferencePage{
		"":     {References: []ReceiptEvidenceReference{common}, NextCursor: "next"},
		"next": {References: []ReceiptEvidenceReference{other}},
	}
	job.Clock = clock.NewFixedClock(job.Clock.Now().AddDate(0, 0, 5))
	got := runParity(t, svc, job)
	if got.State != parityDifferent || got.Difference != parityZero || !got.ReferencesCompared ||
		len(got.PaymentsOnly) != 1 || got.PaymentsOnly[0].Reference != second.Parts[0].Reference ||
		!slices.Equal(got.LedgerOnly, []ReceiptEvidenceReference{other}) || ledger.queries != 2 {
		t.Fatalf("weekly parity = %+v, reference calls = %d", got, ledger.queries)
	}
	job.Clock = clock.NewFixedClock(job.Clock.Now().AddDate(0, 0, 1))
	if got = runParity(t, svc, job); got.State != parityDifferent {
		t.Fatalf("unresolved difference cleared by daily totals: %+v", got)
	}
}

func TestParityFindsOlderLedgerOnlyDayAndKeepsCheckOnPageFailure(t *testing.T) {
	t.Parallel()
	svc, job, ledger := parityFixture(t)
	job.Clock = clock.NewFixedClock(job.Clock.Now().AddDate(0, 2, 0))
	ref := ReceiptEvidenceReference{Kind: ReceiptEvidenceKindReceipt, Reference: "orphan-receipt"}
	ledger.totals.Received = ReceiptTotal{Count: 1, Sum: paymentTestAmount}
	ledger.pages = map[string]ReceiptReferencePage{"": {References: []ReceiptEvidenceReference{ref}}}
	got := runParity(t, svc, job)
	if got.State != parityDifferent || got.Difference != "-125.25" || !slices.Equal(got.LedgerOnly, []ReceiptEvidenceReference{ref}) {
		t.Fatalf("ledger-only receipt = %+v", got)
	}
	ledger.pages = map[string]ReceiptReferencePage{"": {NextCursor: "again"}, "again": {NextCursor: "again"}}
	if err := job.RunDaily(t.Context(), paymentTestRequest); !errors.Is(err, domain.ErrUnavailable) {
		t.Fatalf("incomplete pages = %v", err)
	}
	if paymentCount(t, job.Store, "SELECT count(*) FROM payments.parity_check WHERE revision=1 AND state='different'") != 1 {
		t.Fatal("failed reference read replaced the previous result")
	}
}
