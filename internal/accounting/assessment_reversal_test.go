package accounting

import (
	"slices"
	"testing"

	"github.com/mtjikuzu/civiclevy/internal/accounting/acctest"
)

const (
	versionField  = "version_no"
	amendCause    = "supersede"
	cancelCause   = "cancel"
	returnToAmend = "RET"
	reverseRef    = "RET/v1/reverse/1"
	postRef       = "RET/v1/post/1"
	entryList     = "entries"
	entryRef      = "business_reference"
)

func (f assessmentFixture) amendment(cause string, prior, next int64) acctest.Payload {
	payload := f.Handoff(returnToAmend, next)
	payload[handoffReferenceField], payload["cause"] = "HO-"+cause, cause
	post := payload[entryList].([]acctest.Payload)[0]
	post[entryRef], post[versionField] = "RET/v2/post/1", 2
	reverse := f.Handoff(returnToAmend, prior)[entryList].([]acctest.Payload)[0]
	reverse[entryRef], reverse["kind"], reverse["reverses"] = reverseRef, "reverse", postRef
	entries := []acctest.Payload{reverse, post}
	switch cause {
	case cancelCause:
		entries = entries[:1]
	case "restore":
		post[entryRef], post[versionField] = "RET/v1/post/2", 1
		entries = entries[1:]
	}
	payload[entryList] = entries
	return payload
}

func (f assessmentFixture) deliverHandoff(t *testing.T, payload acctest.Payload) {
	t.Helper()
	if err := f.receiver().SendEvent(t.Context(), handoffDestination, requestedEvent(t, payload)); err != nil {
		t.Fatal(err)
	}
}

func (f assessmentFixture) checkTax(t *testing.T, state string, minor int64) {
	t.Helper()
	checkLiabilityProjection(t, f.store)
	var ok bool
	err := f.store.QueryRow(t.Context(), `SELECT (SELECT count(*) FROM liability)=1
		AND l.settlement=$1 AND coalesce(b.debit_minor-b.credit_minor,0)=$2
		AND h.next_state=l.settlement
		FROM liability l LEFT JOIN liability_balance b ON b.liability_id=l.id AND b.component='TAXLB'
		JOIN core.history_record h ON h.target=l.liability_reference AND h.target_revision=l.revision`,
		state, minor).Scan(&ok)
	if err != nil || !ok {
		t.Fatalf("want %s with %d minor units and matching history, got %t, %v", state, minor, ok, err)
	}
}

func TestSupersedePostsBothEntriesInOneJournal(t *testing.T) {
	t.Parallel()
	f := newAssessmentFixture(t)
	f.deliverHandoff(t, f.Handoff(returnToAmend, 5000000))
	change := f.amendment(amendCause, 5000000, 4500000)
	change["due_date"] = "2026-03-01"
	f.deliverHandoff(t, change)
	f.deliverHandoff(t, change)
	change[handoffReferenceField] = "HO-AGAIN"
	f.deliverHandoff(t, change)
	f.checkTax(t, liabilityOpen, 4500000)
	checkSettlementAmounts(t, f.store, "50000.00", "45000.00")
	var ok bool
	err := f.store.QueryRow(t.Context(), `SELECT (SELECT count(*) FROM ledger_journal)=2
		AND (SELECT count(*) FROM ledger_entry)=3 AND (SELECT count(*) FROM assessment)=2
		AND r.kind='assessment_reversal' AND r.effective_on=p.effective_on
		AND n.effective_on='2026-03-01' AND n.id>r.id
		AND (SELECT count(*) FROM outbox WHERE data->>'journal_reference'=j.journal_reference
			AND data->'business_references'='["RET/v1/reverse/1","RET/v2/post/1"]'::jsonb)=3
		FROM ledger_entry p JOIN ledger_entry r ON r.reverses_entry_id=p.id
		JOIN ledger_entry n ON n.journal_id=r.journal_id AND n.kind='assessment'
		JOIN ledger_journal j ON j.id=r.journal_id
		WHERE p.business_reference=$1 AND r.business_reference=$2`, postRef, reverseRef).Scan(&ok)
	if err != nil || !ok {
		t.Fatalf("ordered replacement, reversal link and replay acknowledgements = %t, %v", ok, err)
	}
}

func TestCancelThenRestoreReopensLiability(t *testing.T) {
	t.Parallel()
	f := newAssessmentFixture(t)
	f.deliverHandoff(t, f.Handoff(returnToAmend, 12345))
	cancel := f.amendment(cancelCause, 12345, 0)
	f.deliverHandoff(t, cancel)
	f.checkTax(t, "void", 0)
	f.deliverHandoff(t, f.amendment("restore", 0, 12345))
	cancel[handoffReferenceField] = "LATE-REPLAY"
	f.deliverHandoff(t, cancel)
	f.checkTax(t, liabilityOpen, 12345)
	checkSettlementAmounts(t, f.store, "123.45", "0.00", "123.45")
	var states []string
	err := f.store.QueryRow(t.Context(), `SELECT array_agg(data->>'settlement' ORDER BY id)
		FROM outbox WHERE event_type=$1`, settlementEventType).Scan(&states)
	if err != nil || !slices.Equal(states, []string{liabilityOpen, liabilityVoid, liabilityOpen}) {
		t.Fatalf("settlement events = %v, %v", states, err)
	}
}

func TestDeemedReplacementLeavesOnlyFiledTax(t *testing.T) {
	t.Parallel()
	f := newAssessmentFixture(t)
	deemed := f.Handoff(returnToAmend, 800000)
	deemed["lateness"].(acctest.Payload)["deemed"] = true
	f.deliverHandoff(t, deemed)
	f.deliverHandoff(t, f.amendment("deemed_replacement", 800000, 300000))
	f.checkTax(t, liabilityOpen, 300000)
}

func TestReversalRefusalsLeaveReplacementUnposted(t *testing.T) {
	t.Parallel()
	f := newAssessmentFixture(t)
	change := f.amendment(amendCause, 100, 200)
	f.deliverHandoff(t, change)
	f.checkReversalRefusal(t, change, "reversal_target_not_posted", 0)
	f.deliverHandoff(t, f.Handoff(returnToAmend, 100))
	f.deliverHandoff(t, change)
	f.checkTax(t, liabilityOpen, 200)
	again := f.amendment(cancelCause, 100, 0)
	again[entryList].([]acctest.Payload)[0][entryRef] = "RET/v1/reverse/2"
	f.deliverHandoff(t, again)
	f.checkReversalRefusal(t, again, "reversal_already_applied", 2)
	f.checkTax(t, liabilityOpen, 200)
}

func (f assessmentFixture) checkReversalRefusal(t *testing.T, payload acctest.Payload, reason string, journals int) {
	t.Helper()
	var ok bool
	err := f.store.QueryRow(t.Context(), `SELECT r.reason=$2 AND o.data->>'reason'=r.reason
		AND (SELECT count(*) FROM ledger_journal)=$3
		AND NOT EXISTS (SELECT FROM instruction WHERE reference=$1)
		FROM instruction_refusal r JOIN outbox o ON o.subject=r.reference
		WHERE r.reference=$1`, payload[handoffReferenceField], reason, journals).Scan(&ok)
	if err != nil || !ok {
		t.Fatalf("want refusal %s and %d journals, got %t, %v", reason, journals, ok, err)
	}
}

func TestCreditAndNilReversalsMirrorTheOriginal(t *testing.T) {
	t.Parallel()
	f := newAssessmentFixture(t)
	f.deliverHandoff(t, f.Handoff(returnToAmend, -700))
	change := f.amendment(amendCause, -700, 0)
	f.deliverHandoff(t, change)
	f.checkTax(t, liabilityVoid, 0)
	var ok bool
	err := f.store.QueryRow(t.Context(), `SELECT b.granted_minor=b.spent_minor AND b.spent_minor=700
		AND (SELECT count(*) FROM ledger_line d JOIN ledger_line c
			ON c.ledger_account=d.ledger_account AND c.amount_minor=d.amount_minor AND c.side<>d.side
			AND c.credit_id IS NOT DISTINCT FROM d.credit_id
			WHERE d.entry_id=p.id AND c.entry_id=r.id)=2
		FROM ledger_entry p JOIN ledger_entry r ON r.reverses_entry_id=p.id
		JOIN credit g ON g.origin_reference=p.business_reference
		JOIN credit_balance b ON b.credit_id=g.id`).Scan(&ok)
	if err != nil || !ok {
		t.Fatalf("exact credit reversal = %t, %v", ok, err)
	}
	cancel := f.amendment(cancelCause, 0, 0)
	reverse := cancel[entryList].([]acctest.Payload)[0]
	reverse[entryRef], reverse["reverses"], reverse[versionField] = "RET/v2/reverse/1", "RET/v2/post/1", 2
	f.deliverHandoff(t, cancel)
	err = f.store.QueryRow(t.Context(), `SELECT p.nil AND r.nil AND NOT EXISTS (
		SELECT FROM ledger_line WHERE entry_id IN (p.id,r.id))
		FROM ledger_entry p JOIN ledger_entry r ON r.reverses_entry_id=p.id WHERE r.reason='cancel'`).Scan(&ok)
	if err != nil || !ok {
		t.Fatalf("linked nil reversal without lines = %t, %v", ok, err)
	}
}

func TestReversalCannotChangeAmountOrPeriod(t *testing.T) {
	t.Parallel()
	f := newAssessmentFixture(t)
	f.deliverHandoff(t, f.Handoff(returnToAmend, 100))
	change := f.amendment(cancelCause, 99, 0)
	f.deliverHandoff(t, change)
	f.checkReversalRefusal(t, change, ErrBusinessReferenceConflict.Error(), 1)
	change[handoffReferenceField], change["period_start"] = "OTHER-PERIOD", "2025-12-01"
	f.deliverHandoff(t, change)
	f.checkReversalRefusal(t, change, "reversal_target_not_posted", 1)
	f.checkTax(t, liabilityOpen, 100)
}

// An amended assessment leaves only the replacement posted and not yet due:
// the reversal of the first version takes that version out of the figure.
func TestBalanceNotYetDueFollowsAnAmendedAssessment(t *testing.T) {
	t.Parallel()
	f := newAssessmentFixture(t)
	f.deliverHandoff(t, f.Handoff(returnToAmend, 5000000))
	query := BalanceQuery{Store: f.store, Pack: f.Pack}
	key := AccountKey{Registration: f.Registration, TaxType: "vat", Currency: f.Pack.Currency}
	read := func() BalanceSnapshot {
		t.Helper()
		b, err := query.Balance(t.Context(), key, f.Clock.Now())
		if err != nil {
			t.Fatal(err)
		}
		return b
	}
	if b := read(); b.NotYetDue != "50000.00" || b.Kind != "none" || b.Debit != "0.00" || b.Unpaid {
		t.Fatalf("posted before its due day = %+v, want 50000.00 not yet due and no debit", b)
	}
	change := f.amendment(amendCause, 5000000, 4500000)
	change["due_date"] = "2026-03-01"
	f.deliverHandoff(t, change)
	if b := read(); b.NotYetDue != "45000.00" || b.Kind != "none" || b.Debit != "0.00" {
		t.Fatalf("after the amendment = %+v, want only the 45000.00 replacement not yet due", b)
	}
}
