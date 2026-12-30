package payments

import (
	"errors"
	"math"
	"slices"
	"testing"

	"github.com/mtjikuzu/civiclevy/internal/domain"
)

func TestParityTotalsCompareCountAndExactAmount(t *testing.T) {
	t.Parallel()
	pack, _ := paymentTestPack(t)
	q := ReceiptQuery{Source: Source, BankAccount: paymentTestBank, FromOn: paymentTestDay, ToOn: paymentTestDay}
	for _, tc := range []struct {
		name              string
		received          ReceiptTotal
		reversed          string
		state, difference string
	}{
		{"scale", ReceiptTotal{Count: 1, Sum: "1"}, "0", parityEqual, parityZero},
		{"count alone", ReceiptTotal{Count: 2, Sum: "1.00"}, "0", parityDifferent, parityZero},
		{"ledger higher", ReceiptTotal{Count: 1, Sum: "1.01"}, "0", parityDifferent, "-0.01"},
		{"payments higher", ReceiptTotal{Count: 1, Sum: "0.99"}, "0", parityDifferent, "0.01"},
		{"bad receipt", ReceiptTotal{Sum: "bad"}, "0", "", ""},
		{"bad reversal", ReceiptTotal{Sum: "1"}, "bad", "", ""},
		{"negative count", ReceiptTotal{Count: -1, Sum: "1"}, "0", "", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			totals := ReceiptTotals{Source: q.Source, BankAccount: q.BankAccount, FromOn: q.FromOn, ToOn: q.ToOn,
				Currency: pack.Currency, Received: tc.received, Reversed: ReceiptTotal{Sum: tc.reversed}}
			got, err := compareTotals(pack, q, parityParts{received: 1, netMinor: 100}, totals)
			if (err != nil) != (tc.state == "") || got.State != tc.state || got.Difference != tc.difference {
				t.Fatalf("comparison = %+v, %v", got, err)
			}
		})
	}
}

func TestParityFailsClosedOnIncompleteOrOverflowingResults(t *testing.T) {
	t.Parallel()
	pack, _ := paymentTestPack(t)
	totals := ReceiptTotals{Currency: pack.Currency, Received: ReceiptTotal{Sum: "0"}, Reversed: ReceiptTotal{Count: 1, Sum: "1"}}
	if _, err := compareTotals(pack, ReceiptQuery{}, parityParts{netMinor: math.MaxInt64}, totals); err == nil {
		t.Fatal("overflow accepted")
	}
	job := LedgerParity{}
	if err := job.RunDaily(t.Context(), ""); !errors.Is(err, domain.ErrUnavailable) {
		t.Fatalf("unconfigured job = %v", err)
	}
	ledger := &parityLedger{pages: map[string]ReceiptReferencePage{"": {NextCursor: "loop"}, "loop": {NextCursor: "loop"}}}
	job.Ledger = ledger
	query := ReceiptDayQuery{Source: Source, BankAccount: paymentTestBank, Day: paymentTestDay, Limit: 1}
	if _, err := job.ledgerEvidence(t.Context(), query); !errors.Is(err, domain.ErrUnavailable) {
		t.Fatalf("repeated cursor = %v", err)
	}
	ledger.failure = domain.ErrNotFound
	if _, err := job.ledgerEvidence(t.Context(), query); !errors.Is(err, ledger.failure) {
		t.Fatalf("reference error = %v", err)
	}
}

func TestParityEvidenceKeepsKindsAndSortsEachSide(t *testing.T) {
	t.Parallel()
	receipt := ReceiptEvidenceReference{Kind: ReceiptEvidenceKindReceipt, Reference: "a"}
	reversal := ReceiptEvidenceReference{Kind: ReceiptEvidenceKindReversal, Reference: "a"}
	other := ReceiptEvidenceReference{Kind: ReceiptEvidenceKindReceipt, Reference: "b"}
	local := evidenceSet{receipt: {}, reversal: {}, other: {}}
	c := ParityCheck{State: parityEqual}
	c.compareEvidence(local, local)
	if c.State != parityEqual || !c.ReferencesCompared || len(c.PaymentsOnly)+len(c.LedgerOnly) != 0 {
		t.Fatalf("identical evidence = %+v", c)
	}
	c.compareEvidence(local, evidenceSet{receipt: {}})
	if c.State != parityDifferent || !slices.Equal(c.PaymentsOnly, []ReceiptEvidenceReference{reversal, other}) {
		t.Fatalf("local differences = %+v", c)
	}
}

func TestParityRejectsMalformedReversals(t *testing.T) {
	t.Parallel()
	pack, c := paymentTestPack(t)
	consumer := NewPaymentOutcomeConsumer(&Store{}, pack, c, nil, nil)
	for _, raw := range []string{"{", "{}", `{"schema_id":"PaymentReversed","schema_version":1,"payment_reference":"another","journal_reference":"example"}`} {
		event := outcomeEvent(PaymentReversedAction, "part", raw)
		if err := consumer.Consume(t.Context(), event); !errors.Is(err, domain.ErrMalformedPayload) {
			t.Fatalf("reversal %s = %v", raw, err)
		}
	}
}

func TestParityRangeChecksBankAndCatchesMissedSunday(t *testing.T) {
	t.Parallel()
	pack, c := paymentTestPack(t)
	job := LedgerParity{Ledger: &parityLedger{}, Pack: pack}
	first := c.Now()
	nextWeek := first.AddDate(0, 0, 7)
	if _, err := job.firstLedgerDay(t.Context(), paymentTestBank, first, nextWeek); !errors.Is(err, domain.ErrUnavailable) {
		t.Fatalf("wrong currency = %v", err)
	}
	before := ParityCheck{CheckedAt: first}
	if job.weeklyDue(before, first) || !job.weeklyDue(before, nextWeek) {
		t.Fatal("expected full comparison only after the missed Sunday")
	}
}
