package accounting

import (
	"testing"

	"github.com/mtjikuzu/civiclevy/internal/accounting/acctest"
)

const (
	lateDueDate   = "2026-02-04"
	lateFiledDate = "2026-02-16"
	lateDays      = 12
)

func (f assessmentFixture) lateHandoff(returnRef string, taxMinor int64, prior int) acctest.Payload {
	payload := f.Handoff(returnRef, taxMinor)
	setLate(payload, taxMinor, lateDays, prior, lateFiledDate, false)
	return payload
}

func setLate(payload acctest.Payload, taxMinor int64, daysLate, prior int, filedOn string, deemed bool) {
	payload["due_date"], payload["statutory_due_date"] = lateDueDate, lateDueDate
	payload["filed_on"], payload["first_filed_on"] = filedOn, filedOn
	payload["lateness"] = acctest.Payload{
		"days_late": daysLate, "nil": taxMinor == 0, "deemed": deemed, "late_filings_in_lookback": prior,
	}
}

func assertQuery(t *testing.T, f assessmentFixture, query string) {
	t.Helper()
	var ok bool
	if err := f.store.QueryRow(t.Context(), query).Scan(&ok); err != nil || !ok {
		t.Fatalf("query check = %t, %v\n%s", ok, err, query)
	}
}

func TestLateFilingPenaltyPostsOnceAndRedeliveryDoesNotRepost(t *testing.T) {
	t.Parallel()
	f := newAssessmentFixture(t)
	payload := f.lateHandoff(returnToAmend, 200000, 1)
	f.deliverHandoff(t, payload)
	f.deliverHandoff(t, payload)
	checkLiabilityProjection(t, f.store)
	assertQuery(t, f, `SELECT (SELECT count(*) FROM ledger_entry WHERE kind='late_filing_penalty')=1
		AND NOT EXISTS (SELECT FROM ledger_entry WHERE kind='late_filing_penalty_reversal')
		AND (SELECT count(*) FROM ledger_journal)=2 AND (SELECT count(*) FROM instruction)=1
		AND c.component='LFPEN' AND c.basis_minor=200000 AND c.due_minor=10000 AND c.posted_minor=10000
		AND c.covers_from='2026-02-05' AND c.covers_to='2026-02-16'
		AND NOT c.capped AND NOT c.relieved AND c.entry_id IS NOT NULL
		AND b.debit_minor=10000 AND b.credit_minor=0
		AND (SELECT count(*) FROM accounting.outbox
		     WHERE event_type='io.civiclevy.accounting.charge_posted'
		       AND data->>'penalty_kind'='late_filing' AND data->>'taxpayer_reference'='TP-000001'
		       AND data->>'component'='LFPEN' AND data->>'amount'='100.00'
		       AND data->>'covers_from'='2026-02-05' AND data->>'covers_to'='2026-02-16')=1
		FROM charge c JOIN liability_balance b USING (liability_id)
		WHERE c.component='LFPEN' AND b.component='LFPEN'`)
}

func TestLateFilingPenaltyRestatesOnReplacement(t *testing.T) {
	t.Parallel()
	f := newAssessmentFixture(t)
	f.deliverHandoff(t, f.lateHandoff(returnToAmend, 200000, 1))
	change := f.amendment(amendCause, 200000, 100000)
	setLate(change, 100000, lateDays, 1, lateFiledDate, false)
	f.deliverHandoff(t, change)
	checkLiabilityProjection(t, f.store)
	assertQuery(t, f, `SELECT array_agg(posted_minor ORDER BY entry_id)=ARRAY[10000,-5000]::bigint[]
		AND array_agg(due_minor ORDER BY entry_id)=ARRAY[10000,5000]::bigint[]
		AND array_agg(basis_minor ORDER BY entry_id)=ARRAY[200000,100000]::bigint[]
		AND bool_and(NOT relieved) AND bool_and(entry_id IS NOT NULL)
		AND (SELECT count(*) FROM ledger_entry WHERE kind='late_filing_penalty')=1
		AND (SELECT count(*) FROM ledger_entry WHERE kind='late_filing_penalty_reversal')=1
		AND (SELECT count(*) FROM ledger_entry r JOIN ledger_entry o ON o.id=r.reverses_entry_id
			WHERE r.kind='late_filing_penalty_reversal' AND o.kind='late_filing_penalty')=1
		AND (SELECT debit_minor-credit_minor FROM liability_balance WHERE component='LFPEN')=5000
		AND (SELECT count(*) FROM accounting.outbox
		     WHERE event_type='io.civiclevy.accounting.charge_posted' AND data ? 'taxpayer_reference')=1
		FROM charge WHERE component='LFPEN'`)
}

func TestLateFilingPenaltyRecordsFirstTimeRelief(t *testing.T) {
	t.Parallel()
	f := newAssessmentFixture(t)
	const returnRef = "RELIEF-RET"
	payload := f.lateHandoff(returnRef, 200000, 0)
	f.deliverHandoff(t, payload)
	f.deliverHandoff(t, payload)
	payload[handoffReferenceField] = "RELIEF-REDELIVERED"
	f.deliverHandoff(t, payload)
	assertQuery(t, f, `SELECT (SELECT count(*) FROM ledger_entry)=1
		AND (SELECT count(*) FROM ledger_journal)=1 AND (SELECT count(*) FROM charge)=1
		AND c.component='LFPEN' AND c.entry_id IS NULL AND c.relieved AND c.basis_minor=200000
		AND c.due_minor=0 AND c.posted_minor=0 AND NOT c.capped
		AND c.covers_from='2026-02-05' AND c.covers_to='2026-02-16'
		AND NOT EXISTS (SELECT FROM liability_balance WHERE component='LFPEN')
		FROM charge c`)
}

func TestLateFilingPenaltySkipsNilReturn(t *testing.T) {
	t.Parallel()
	f := newAssessmentFixture(t)
	f.deliverHandoff(t, f.lateHandoff("NIL-RET", 0, 2))
	assertQuery(t, f, `SELECT NOT EXISTS (SELECT FROM charge WHERE component='LFPEN')
		AND NOT EXISTS (SELECT FROM ledger_entry WHERE kind='late_filing_penalty')`)
}

func TestLateFilingPenaltyReversesWhenStandingVersionCancelled(t *testing.T) {
	t.Parallel()
	f := newAssessmentFixture(t)
	f.deliverHandoff(t, f.lateHandoff(returnToAmend, 200000, 1))
	f.deliverHandoff(t, f.amendment(cancelCause, 200000, 0))
	checkLiabilityProjection(t, f.store)
	assertQuery(t, f, `SELECT array_agg(posted_minor ORDER BY entry_id)=ARRAY[10000,-10000]::bigint[]
		AND (SELECT count(*) FROM ledger_entry WHERE kind='late_filing_penalty_reversal')=1
		AND (SELECT debit_minor-credit_minor FROM liability_balance WHERE component='LFPEN')=0
		AND (SELECT count(*) FROM accounting.outbox
		     WHERE event_type='io.civiclevy.accounting.charge_posted'
		       AND data->>'penalty_kind'='late_filing' AND data->>'taxpayer_reference'='TP-000001'
		       AND data->>'component'='LFPEN' AND data->>'amount'='-100.00')=1
		FROM charge WHERE component='LFPEN'`)
}

func TestLateFilingPenaltyRestatesAcrossDeemedReplacement(t *testing.T) {
	t.Parallel()
	f := newAssessmentFixture(t)
	deemed := f.lateHandoff(returnToAmend, 200000, 1)
	setLate(deemed, 200000, lateDays, 1, lateFiledDate, true)
	f.deliverHandoff(t, deemed)
	actual := f.amendment("deemed_replacement", 200000, 300000)
	setLate(actual, 300000, 5, 1, "2026-02-09", false)
	f.deliverHandoff(t, actual)
	checkLiabilityProjection(t, f.store)
	assertQuery(t, f, `SELECT array_agg(posted_minor ORDER BY entry_id)=ARRAY[10000,5000]::bigint[]
		AND array_agg(due_minor ORDER BY entry_id)=ARRAY[10000,15000]::bigint[]
		AND array_agg(basis_minor ORDER BY entry_id)=ARRAY[200000,300000]::bigint[]
		AND array_agg(covers_to::text ORDER BY entry_id)=ARRAY['2026-02-16','2026-02-09']::text[]
		AND (SELECT debit_minor-credit_minor FROM liability_balance WHERE component='LFPEN')=15000
		AND (SELECT count(*) FROM accounting.outbox
		     WHERE event_type='io.civiclevy.accounting.charge_posted' AND data ? 'taxpayer_reference')=1
		FROM charge WHERE component='LFPEN'`)
}

func TestLateFilingPenaltyPackFailureRollsBackHandoff(t *testing.T) {
	t.Parallel()
	f := newAssessmentFixture(t)
	payload := f.lateHandoff("EARLY-RET", 200000, 1)
	payload["period_start"], payload["period_end"] = "2025-11-01", "2025-12-01"
	payload["due_date"], payload["statutory_due_date"] = "2025-12-25", "2025-12-25"
	payload["filed_on"], payload["first_filed_on"] = "2026-01-06", "2026-01-06"
	if _, err := f.apply(t, payload); err == nil {
		t.Fatal("late filing before the pack edition posted")
	}
	assertQuery(t, f, `SELECT NOT EXISTS (SELECT FROM liability) AND NOT EXISTS (SELECT FROM ledger_journal)
		AND NOT EXISTS (SELECT FROM instruction) AND NOT EXISTS (SELECT FROM charge)`)
}
