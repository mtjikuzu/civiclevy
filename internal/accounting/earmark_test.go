package accounting

import (
	"testing"

	"github.com/mtjikuzu/civiclevy/internal/accounting/acctest"
	"github.com/mtjikuzu/civiclevy/internal/paymentcontract"
)

func (f assessmentFixture) postPeriod(t *testing.T, ref, start, end, due string, minor int64) {
	t.Helper()
	payload := f.Handoff(ref, minor)
	payload["period_start"], payload["period_end"] = start, end
	payload["due_date"], payload["statutory_due_date"] = due, due
	f.post(t, payload)
}

func (f assessmentFixture) periodTarget(start, end string) acctest.Payload {
	target := f.ClearedPayment("target", 1)["target"].(acctest.Payload)
	target["period_start"], target["period_end"] = start, end
	return target
}

func (f assessmentFixture) payEarmarked(t *testing.T, ref string, minor int64, target acctest.Payload) error {
	t.Helper()
	payload := f.ClearedPayment(ref, minor)
	payload["target"] = target
	return f.service.ReceivePayment(t.Context(), paymentcontract.Source, ref, handoffJSON(t, payload))
}

func TestEarmarkedPeriodClearsTargetBeforeOlderDebt(t *testing.T) {
	t.Parallel()
	f := newAssessmentFixture(t)
	f.postPeriod(t, "JAN", "2026-01-01", "2026-02-01", "2026-02-25", 100_000)
	f.postPeriod(t, "MAR", "2026-03-01", "2026-04-01", "2026-04-25", 200_000)
	if err := f.payEarmarked(t, "EARMARK-MAR", 250_000, f.periodTarget("2026-03-01", "2026-04-01")); err != nil {
		t.Fatal(err)
	}
	var ok bool
	err := f.store.QueryRow(t.Context(), `SELECT
		(SELECT array_agg(l.period_start::text ORDER BY a.id)
		   FROM allocation a JOIN liability l ON l.id=a.liability_id)=ARRAY['2026-03-01','2026-01-01']
		AND (SELECT array_agg(a.amount_minor ORDER BY a.id) FROM allocation a)=ARRAY[200000,50000]::bigint[]
		AND (SELECT earmark_result FROM receipt WHERE payment_reference='EARMARK-MAR')='earmark_applied'
		AND (SELECT period_start::text FROM receipt WHERE payment_reference='EARMARK-MAR')='2026-03-01'
		AND (SELECT settlement FROM liability WHERE period_start='2026-03-01')='settled'
		AND (SELECT settlement FROM liability WHERE period_start='2026-01-01')='part_settled'`).Scan(&ok)
	if err != nil || !ok {
		t.Fatalf("earmarked period allocation = %v, %v", ok, err)
	}
	checkLiabilityProjection(t, f.store)
}

func TestUnknownEarmarkFallsBackToOldestDebtAndRecordsWhy(t *testing.T) {
	t.Parallel()
	f := newAssessmentFixture(t)
	f.postPeriod(t, "JAN", "2026-01-01", "2026-02-01", "2026-02-25", 300_000)
	f.postPeriod(t, "MAR", "2026-03-01", "2026-04-01", "2026-04-25", 200_000)
	if err := f.payEarmarked(t, "MISSING-PERIOD", 50_000, f.periodTarget("2026-05-01", "2026-06-01")); err != nil {
		t.Fatal(err)
	}
	var ok bool
	err := f.store.QueryRow(t.Context(), `SELECT
		(SELECT l.period_start::text FROM allocation a JOIN liability l ON l.id=a.liability_id)='2026-01-01'
		AND (SELECT amount_minor FROM allocation)=50000
		AND (SELECT earmark_result FROM receipt WHERE payment_reference='MISSING-PERIOD')='earmark_not_found'
		AND (SELECT period_start::text || ':' || period_end::text FROM receipt WHERE payment_reference='MISSING-PERIOD')
			='2026-05-01:2026-06-01'
		AND (SELECT settlement FROM liability WHERE period_start='2026-01-01')='part_settled'
		AND (SELECT settlement FROM liability WHERE period_start='2026-03-01')='open'`).Scan(&ok)
	if err != nil || !ok {
		t.Fatalf("missing period earmark = %v, %v", ok, err)
	}
	checkLiabilityProjection(t, f.store)
}

func TestPackWithoutEarmarkingUsesOrdinaryOrder(t *testing.T) {
	t.Parallel()
	f := newAssessmentFixture(t)
	f.Pack.Accounting.Allocation.Earmarking = false
	f.postPeriod(t, "JAN", "2026-01-01", "2026-02-01", "2026-02-25", 100_000)
	f.postPeriod(t, "MAR", "2026-03-01", "2026-04-01", "2026-04-25", 200_000)
	if err := f.payEarmarked(t, "NO-EARMARK", 50_000, f.periodTarget("2026-03-01", "2026-04-01")); err != nil {
		t.Fatal(err)
	}
	var ok bool
	err := f.store.QueryRow(t.Context(), `SELECT
		(SELECT l.period_start::text FROM allocation a JOIN liability l ON l.id=a.liability_id)='2026-01-01'
		AND (SELECT earmark_result FROM receipt WHERE payment_reference='NO-EARMARK')='earmarking_disabled'
		AND (SELECT settlement FROM liability WHERE period_start='2026-01-01')='part_settled'
		AND (SELECT settlement FROM liability WHERE period_start='2026-03-01')='open'`).Scan(&ok)
	if err != nil || !ok {
		t.Fatalf("disabled earmarking = %v, %v", ok, err)
	}
}

func TestEarmarkedLiabilityAndMissingLiabilityTargets(t *testing.T) {
	t.Parallel()
	f := newAssessmentFixture(t)
	f.postPeriod(t, "JAN", "2026-01-01", "2026-02-01", "2026-02-25", 100_000)
	f.postPeriod(t, "MAR", "2026-03-01", "2026-04-01", "2026-04-25", 200_000)
	var march string
	if err := f.store.QueryRow(t.Context(), `SELECT liability_reference FROM liability
		WHERE period_start='2026-03-01'`).Scan(&march); err != nil {
		t.Fatal(err)
	}
	if err := f.payEarmarked(t, "EARMARK-LIAB", 50_000,
		acctest.Payload{"liability_reference": march}); err != nil {
		t.Fatal(err)
	}
	missing := f.periodTarget("2026-01-01", "2026-02-01")
	missing["liability_reference"] = "LIAB-MISSING"
	if err := f.payEarmarked(t, "MISSING-LIAB", 25_000, missing); err != nil {
		t.Fatal(err)
	}
	var ok bool
	err := f.store.QueryRow(t.Context(), `SELECT
		(SELECT l.period_start::text FROM allocation a JOIN liability l ON l.id=a.liability_id
		  JOIN receipt r ON r.credit_id=a.credit_id WHERE r.payment_reference='EARMARK-LIAB')='2026-03-01'
		AND (SELECT earmark_result FROM receipt WHERE payment_reference='EARMARK-LIAB')='earmark_applied'
		AND (SELECT liability_reference FROM receipt WHERE payment_reference='EARMARK-LIAB')=$1
		AND (SELECT l.period_start::text FROM allocation a JOIN liability l ON l.id=a.liability_id
		  JOIN receipt r ON r.credit_id=a.credit_id WHERE r.payment_reference='MISSING-LIAB')='2026-01-01'
		AND (SELECT earmark_result FROM receipt WHERE payment_reference='MISSING-LIAB')='earmark_not_found'`, march).Scan(&ok)
	if err != nil || !ok {
		t.Fatalf("liability earmark = %v, %v", ok, err)
	}
	checkLiabilityProjection(t, f.store)
}
