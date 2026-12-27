package accounting

import (
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/mtjikuzu/civiclevy/internal/accounting/acctest"
)

func importReport(t *testing.T, f assessmentFixture) ImportProgress {
	t.Helper()
	h := NewImportHandler(f.store, f.Clock)
	body := progressResponse(t.Context(), t, h, http.MethodGet, ImportPath, officer, http.StatusOK)
	var p ImportProgress
	requireImportSuccess(t, json.Unmarshal([]byte(body), &p), "decode import report")
	return p
}

func TestImportChecksEverySimulatedEntry(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, reference string
		amount          int64
	}{
		{"missing entry", "RET-0001/v1/post/2", 100001},
		{"different amount", "RET-0001/v1/post/1", 100002},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			f := newAssessmentFixture(t)
			history, acks := buildImportHandoffs(t, f, 1, 1)
			simulated := f.Handoff("RET-0001", tc.amount)
			simulated[entryList].([]acctest.Payload)[0][entryRef] = tc.reference
			acks[0].simulated = handoffJSON(t, simulated)
			seedImportAcknowledgements(t, f.store, acks)
			assertImportMismatch(t, f, history, tc.reference)
		})
	}
}

func assertImportMismatch(t *testing.T, f assessmentFixture, history mapHandoffHistory, ref string) {
	t.Helper()
	const events = "SELECT count(*) FROM outbox"
	before := importCount(t, f.store, events)
	r := f.receiver()
	_, err := r.Import(t.Context(), history)
	if !errors.Is(err, ErrImportMismatch) || !strings.Contains(err.Error(), ref) {
		t.Fatalf("import error = %v, want import_mismatch naming %q, report %+v", err, ref, importReport(t, f))
	}
	report := importReport(t, f)
	if report.State != importMismatch || report.MismatchBusinessReference != ref {
		t.Fatalf("failed comparison = %+v, want %q", report, ref)
	}
	if _, err := r.Import(t.Context(), history); !errors.Is(err, ErrImportMismatch) {
		t.Fatalf("repeat import = %v", err)
	}
	event := requestedEvent(t, f.Handoff("AFTER", 100))
	if err := r.SendEvent(t.Context(), handoffDestination, event); !errors.Is(err, ErrImportMismatch) {
		t.Fatal("receiver accepted a delivery after a mismatch")
	}
	if got := importCount(t, f.store, events); got != before {
		t.Fatalf("published %d events after a mismatch", got-before)
	}
}

func importFixtureAck(t *testing.T, p acctest.Payload, journal string) handoffImportAck {
	t.Helper()
	return handoffImportAck{handoff: p[handoffReferenceField].(string), journal: journal,
		business: p[entryList].([]acctest.Payload)[0][entryRef].(string), payload: handoffJSON(t, p)}
}

func TestImportChecksAcknowledgementJournal(t *testing.T) {
	t.Parallel()
	f := newAssessmentFixture(t)
	p := f.Handoff(returnToAmend, 200)
	f.post(t, p)
	ack := importFixtureAck(t, p, "JRN-000002")
	seedImportAcknowledgements(t, f.store, []handoffImportAck{ack})
	assertImportMismatch(t, f, mapHandoffHistory{}, postRef)
	report := importReport(t, f)
	if report.RealAcknowledgements != 0 || report.SimulatedAcknowledgements != 1 || report.RealHandoffs != 1 {
		t.Fatalf("conflicting acknowledgement = %+v", report)
	}
}

func TestImportReportAndNextReference(t *testing.T) {
	t.Parallel()
	f := newAssessmentFixture(t)
	acks := []handoffImportAck{
		importFixtureAck(t, f.Handoff(returnToAmend, -205), "JRN-999999"),
		importFixtureAck(t, f.amendment(amendCause, -205, 0), "JRN-1000000"),
	}
	history := mapHandoffHistory{acks[0].handoff: acks[0].payload, acks[1].handoff: acks[1].payload}
	seedImportAcknowledgements(t, f.store, acks)
	_, err := f.receiver().Import(t.Context(), history)
	requireImportSuccess(t, err, "import superseded credit")
	report := importReport(t, f)
	if report.State != finished || report.SimulatedHandoffs != 2 || report.SimulatedEntries != 3 ||
		report.SimulatedAcknowledgements != 2 || report.RealHandoffs != 2 || report.RealEntries != 3 ||
		report.RealAcknowledgements != 2 || report.MismatchBusinessReference != "" {
		t.Fatalf("closing report = %+v", report)
	}
	f.deliverHandoff(t, f.Handoff("LIVE", 300))
	assertQuery(t, f, `SELECT EXISTS (SELECT FROM ledger_journal WHERE journal_reference='JRN-1000001')`)
}

func TestIdleImportDetectsSequenceBehindHighestReference(t *testing.T) {
	t.Parallel()
	f := newAssessmentFixture(t)
	history, acks := buildImportHandoffs(t, f, 2, 2)
	acks[0].offset = -time.Second
	seedImportAcknowledgements(t, f.store, acks)
	_, err := f.receiver().Import(t.Context(), history)
	requireImportSuccess(t, err, "initial comparison")
	runPrivileged(t, postingFixture{store: f.store}, "SELECT setval('journal_reference_seq',1)")
	assertImportMismatch(t, f, history, acks[0].business)
}
