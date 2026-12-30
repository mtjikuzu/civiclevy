package payments

import (
	"context"
	"errors"
	"slices"
	"testing"

	"github.com/mtjikuzu/civiclevy/internal/domain"
	"github.com/mtjikuzu/civiclevy/internal/payments/remittance"
)

type statementTestReader struct {
	fail    bool
	cursors []int64
}

func (r *statementTestReader) BookedLines(_ context.Context, account string, after int64) ([]StatementLine, error) {
	line := StatementLine{ID: 1, EntryReference: paymentTestBankRef, AmountMinor: 100, ValueOn: prefYesterday, CreditorReference: prefValidRef}
	if account != paymentTestBank {
		if account == "cash" && after == 0 {
			line.ID = 2
			return []StatementLine{line}, nil
		}
		return nil, nil
	}
	r.cursors = append(r.cursors, after)
	switch after {
	case 0:
		return []StatementLine{line}, nil
	case 1:
		if r.fail {
			return nil, domain.ErrUnavailable
		}
		line.ID = 3
		conflict := line
		conflict.ID, conflict.AmountMinor = 4, 200
		return []StatementLine{line, conflict,
			{ID: 5, EntryReference: "return-1", ValueOn: prefToday, AmountMinor: -100, Returned: true},
			{ID: 6, EntryReference: "unknown", ValueOn: prefToday, AmountMinor: 100, CreditorReference: "1747"},
			{ID: 7, EntryReference: "future", ValueOn: prefTomorrow, AmountMinor: 100, CreditorReference: prefValidRef},
			{ID: 8, EntryReference: "cancelled", ValueOn: prefToday, AmountMinor: 100, CreditorReference: prefValidRef},
			{ID: 9, EntryReference: "excess", ValueOn: prefToday, AmountMinor: prefAmountMinor + 1, CreditorReference: prefValidRef},
		}, nil
	}
	return nil, nil
}

func TestDailyMatchingResumesByAccountAfterLedgerFailure(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	st := openHistoryStore(t)
	pack, c := paymentTestPack(t)
	insertClearTestOrder(t, st, clearTestOrderSpec{Reference: prefValidRef, Kind: OrderKindLiability,
		Liability: "L-1", Registration: prefRegistration, Account: "A-1", TaxType: "vat", Currency: pack.Currency, AmountMinor: prefAmountMinor})
	jobs, err := NewJobService(ctx, st, c)
	if err != nil {
		t.Fatal(err)
	}
	reader := &statementTestReader{fail: true}
	if err := jobs.ConfigureBankLines(pack, reader); err != nil {
		t.Fatal(err)
	}
	job := jobs.BankLines
	if err := job.RunDaily(ctx, "first"); !errors.Is(err, domain.ErrUnavailable) {
		t.Fatalf("failed ledger read = %v", err)
	}
	if got := len(clearTestEvidence(t, st)); got != 1 {
		t.Fatalf("evidence before failure = %d", got)
	}
	req := bankPaymentRequest()
	req.EntryReference, req.Amount, req.PayerReference, req.PaymentReference = "cancelled", "1.00", prefValidRef, prefValidRef
	created := recordPayment(t, job.service, req)
	cancelled := cancelPaymentOK(t, NewPaymentHandler(job.service), created.Reference)
	reader.fail = false
	if err := job.RunDaily(ctx, "resume"); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(reader.cursors, []int64{0, 1, 1, 9}) {
		t.Fatalf("read cursors = %v", reader.cursors)
	}
	assertCancelledPaymentStored(t, st, cancelled)
	assertBankLineReplay(t, st)

	// A delivery racing another matching run must leave the cursor untouched.
	if _, err := jobs.worker.Start(ctx, JobBankLineMatching, c.Now()); err != nil {
		t.Fatal(err)
	}
	requireJobRunning(t, jobs.RunEvent(ctx, BankStatementLoadedEventType, c.Now()))
	assertBankLineReplay(t, st)
}

func assertBankLineReplay(t *testing.T, st *Store) {
	t.Helper()
	var matched, uniquePayments, conflicts, returned, unknown, future, excess int
	err := st.QueryRow(t.Context(), `SELECT count(*) FILTER (WHERE outcome='matched'),
		count(DISTINCT payment_reference), count(*) FILTER (WHERE reason='payment_reference_conflict'),
		count(*) FILTER (WHERE outcome='return'), count(*) FILTER (WHERE reason='order_not_found'),
		count(*) FILTER (WHERE reason='value_day_in_future'),
		count(*) FILTER (WHERE reason='amount_not_allowed') FROM payments.bank_line`).
		Scan(&matched, &uniquePayments, &conflicts, &returned, &unknown, &future, &excess)
	if err != nil || matched != 3 || uniquePayments != 2 || conflicts != 1 || returned != 1 || unknown != 1 || future != 1 || excess != 1 {
		t.Fatalf("matched=%d payments=%d conflicts=%d returned=%d unknown=%d future=%d excess=%d, %v",
			matched, uniquePayments, conflicts, returned, unknown, future, excess, err)
	}
	if got := len(clearTestEvidence(t, st)); got != 2 {
		t.Fatalf("evidence = %d, want one per bank identity", got)
	}
}

func TestConfigureBankLinesRequiresWorkerAndMatchingPolicy(t *testing.T) {
	t.Parallel()
	reader := &statementTestReader{}
	pack, _ := paymentTestPack(t)
	service := &JobService{}
	if err := service.ConfigureBankLines(pack, reader); !errors.Is(err, domain.ErrUnavailable) {
		t.Fatalf("no worker = %v", err)
	}
	service.worker = &JobWorker{}
	copyPack := *pack
	copyPack.Payments.Matching.Patterns = nil
	if err := service.ConfigureBankLines(&copyPack, reader); !errors.Is(err, remittance.ErrNoPatterns) {
		t.Fatalf("no patterns = %v", err)
	}
}
