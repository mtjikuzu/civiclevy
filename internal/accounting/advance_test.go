package accounting

import (
	"context"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/accounting/acctest"
	"github.com/mtjikuzu/civiclevy/internal/paymentcontract"
)

const (
	olderPeriodStart, olderPeriodEnd = "2025-12-01", "2026-01-01"
	yearPeriodStart, yearPeriodEnd   = "2026-01-01", "2027-01-01"
)

func (f assessmentFixture) advancePayment(ref string, minor int64, start, end string) acctest.Payload {
	p := f.ClearedPayment(ref, minor)
	target := p["target"].(acctest.Payload)
	target["purpose"], target["period_start"], target["period_end"] = paymentcontract.PurposeAdvance, start, end
	return p
}

func (f assessmentFixture) deliverPayment(t *testing.T, event string, payload acctest.Payload) {
	t.Helper()
	if err := f.service.ReceivePayment(t.Context(), paymentcontract.Source, event, handoffJSON(t, payload)); err != nil {
		t.Fatal(err)
	}
}

// olderDebtAndAdvance posts older debt on the account and an 18,000.00
// advance earmarked for the tax year.
func olderDebtAndAdvance(t *testing.T, f assessmentFixture) {
	t.Helper()
	older := f.Handoff("OLDER", 500_000)
	older["period_start"], older["period_end"] = olderPeriodStart, olderPeriodEnd
	older["due_date"], older["statutory_due_date"] = "2026-01-25", "2026-01-25"
	f.post(t, older)
	advance := f.advancePayment("ADV-1", 1_800_000, yearPeriodStart, yearPeriodEnd)
	for range 2 {
		f.deliverPayment(t, "advance", advance)
	}
}

func (f assessmentFixture) postYearAssessment(t *testing.T) {
	t.Helper()
	year := f.Handoff("YEAR", 2_500_000)
	year["period_start"], year["period_end"] = yearPeriodStart, yearPeriodEnd
	year["due_date"], year["statutory_due_date"] = "2026-02-25", "2026-02-25"
	f.post(t, year)
	year[handoffReferenceField] = "YEAR-REDELIVERED"
	f.post(t, year)
}

// JL9: an advance waits earmarked for its year and leaves older debt untouched.
func TestAdvanceCreditWaitsEarmarkedForItsYear(t *testing.T) {
	t.Parallel()
	f := newAssessmentFixture(t)
	olderDebtAndAdvance(t, f)
	valueDate := f.ClearedPayment("ADV-1", 1_800_000)["value_date"].(string)

	var ok bool
	err := f.store.QueryRow(t.Context(), `SELECT
		(SELECT settlement FROM liability WHERE period_start=$2 AND period_end=$3)='open'
		AND (SELECT debit_minor-b.credit_minor FROM liability_balance b
		     JOIN liability l ON l.id=b.liability_id
		     WHERE l.period_start=$2 AND l.period_end=$3)=500000
		AND (SELECT count(*) FROM allocation)=0
		AND c.origin='advance' AND c.period_start=$4 AND c.period_end=$5
		AND c.earmark='period:2026-01-01/2027-01-01' AND c.effective_on=$1::text::date
		AND b.granted_minor=1800000 AND b.spent_minor=0
		AND r.purpose='advance' AND r.state='applied'
		FROM credit c JOIN credit_balance b ON b.credit_id=c.id
		JOIN receipt r USING (credit_id)`,
		valueDate, olderPeriodStart, olderPeriodEnd, yearPeriodStart, yearPeriodEnd).Scan(&ok)
	if err != nil || !ok {
		t.Fatalf("earmarked advance and untouched older debt = %v, %v", ok, err)
	}
	var accountID int64
	if err := f.store.QueryRow(t.Context(), "SELECT id FROM taxpayer_account").Scan(&accountID); err != nil {
		t.Fatal(err)
	}
	err = f.store.WithTx(t.Context(), func(ctx context.Context, tx pgx.Tx) error {
		credits, err := SpendableCredits(ctx, tx, accountID, f.Pack)
		if err != nil {
			return err
		}
		if len(credits) != 0 {
			t.Fatalf("earmarked advance is spendable by a sweep: %+v", credits)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}

// JL9: the year's assessment draws the earmarked advance first.
func TestAdvanceCreditAppliesToItsYearsAssessment(t *testing.T) {
	t.Parallel()
	f := newAssessmentFixture(t)
	olderDebtAndAdvance(t, f)
	f.postYearAssessment(t)

	var ok bool
	err := f.store.QueryRow(t.Context(), `SELECT
		l.settlement='part_settled' AND b.debit_minor=2500000 AND b.credit_minor=1800000
		AND (SELECT count(*) FROM allocation)=1
		AND a.amount_minor=1800000
		AND (SELECT credit_minor FROM liability_balance yb JOIN liability yl ON yl.id=yb.liability_id
		     WHERE yl.period_start=$2 AND yl.period_end=$3)=0
		AND cb.spent_minor=1800000 AND cb.available_minor=0
		FROM liability l JOIN liability_balance b ON b.liability_id=l.id
		JOIN allocation a ON a.liability_id=l.id
		JOIN credit c ON c.id=a.credit_id JOIN credit_balance cb ON cb.credit_id=c.id
		WHERE l.period_start=$1 AND l.period_end=$4`,
		yearPeriodStart, olderPeriodStart, olderPeriodEnd, yearPeriodEnd).Scan(&ok)
	if err != nil || !ok {
		t.Fatalf("advance applied to the year's assessment = %v, %v", ok, err)
	}
	checkLiabilityProjection(t, f.store)
}
