package e2e

import (
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/mtjikuzu/civiclevy/internal/accounting"
	"github.com/mtjikuzu/civiclevy/internal/delivery"
	"github.com/mtjikuzu/civiclevy/internal/filing"
	"github.com/mtjikuzu/civiclevy/internal/wiring"
)

func TestJL61AccountingCutover(t *testing.T) {
	t.Parallel()
	db := newTestDatabase(t, "jl61")
	dir := t.TempDir()
	clock := newMutableClock(testInstant)
	simulation := map[string]string{accountingFixtureDir: dir}
	a := startAppWithClock(t, db.url, nil, deliveryStepped, simulation, clock)
	owner := registerAndApproveTaxpayer(t, a, registrationSetup{})
	vat := activateVAT(t, a, owner, "", "")
	a.dispatchPass(t)

	original := jl61File(t, a, vat.Reference, "2027-01-05")
	a.dispatchPass(t)
	a.dispatchPass(t)
	first := a1xReadHandoff(t, a, original)
	if first.State != filing.HandoffStateAcknowledged || first.JournalReference == "" {
		t.Fatalf("simulated acknowledgement = %+v", first)
	}

	refused := jl61File(t, a, vat.Reference, "2027-02-05")
	if err := os.WriteFile(filepath.Join(dir, "refuse.json"), []byte(`{"*":"account_closed"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	a.dispatchPass(t)
	a.dispatchPass(t)
	inFlight := jl61File(t, a, vat.Reference, "2027-03-05")
	if err := os.WriteFile(filepath.Join(dir, "unavailable"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	retry := jl61Pending(t, a, inFlight, 1)
	a1xAssertRefusedView(t, a1xReadHandoff(t, a, refused), "account_closed", 0, 2,
		a1xFilingHandoffPayload(t, a, refused).FiledAt)
	a.stopForRestart(t)

	// Startup runs the final import before the first real delivery pass.
	realEnv := map[string]string{wiring.AccountingModeEnv: string(wiring.AccountingModeReal)}
	startReal := func() *app {
		t.Helper()
		running := startAppWithClock(t, db.url, nil, deliveryStepped, realEnv, clock)
		jl61CheckImport(t, running, first)
		return running
	}
	a = startReal()
	a.stopForRestart(t)

	// The pre-retirement start guard still allows the double to take the next retry.
	a, err := jl61StartSimulation(t, db.url, simulation, clock)
	if err != nil {
		t.Fatalf("rollback after replay alone: %v", err)
	}
	clock.Set(retry)
	retry = jl61Pending(t, a, inFlight, 2)
	a.stopForRestart(t)

	a = startReal()
	clock.Set(retry)
	a.dispatchPass(t)
	a.dispatchPass(t)
	posted := jl61Posted(t, a, inFlight)
	a.stopForRestart(t)

	if _, err := jl61StartSimulation(t, db.url, simulation, clock); !errors.Is(err, accounting.ErrAccountingModeRegression) {
		t.Fatalf("rollback after first real reply = %v, want accounting_mode_regression", err)
	}
	// The current binary also rejects the retired setting before opening stores.
	err = wiring.ValidateAccountingMode(func(string) string { return string(wiring.AccountingModeSimulated) })
	if !errors.Is(err, accounting.ErrAccountingModeRegression) {
		t.Fatalf("simulated startup = %v, want accounting_mode_regression", err)
	}

	a = startReal()
	a1xAssertRequestedView(t, a1xRetryHandoff(t, a, refused), clock.Now())
	a.dispatchPass(t)
	a.dispatchPass(t)
	if jl61Posted(t, a, original) != first.JournalReference || jl61Posted(t, a, inFlight) != posted {
		t.Fatal("restart changed a journal reference")
	}
	jl61Posted(t, a, refused)
	if n := readJSONCount(t, a.filingStore, `SELECT count(*) FROM filing.liability_handoff`); n != 3 {
		t.Fatalf("Filing holds %d handoffs, want three", n)
	}
	if n := readJSONCount(t, a.accountingStore, `SELECT count(*) FROM (
		SELECT business_reference FROM accounting.ledger_entry GROUP BY business_reference HAVING count(*) > 1
	) duplicates`); n != 0 {
		t.Fatalf("duplicate business references = %d", n)
	}
	a.finishDelivery(t)
}

func jl61File(t *testing.T, a *app, registration, day string) string {
	t.Helper()
	newFilingClock(t, a).toDay(day)
	obligation := filingOpenObligation(t, a, testTokenApplicant1, registration)
	draft := filingSaveCleanDraft(t, a, testTokenApplicant1, obligation.Reference)
	a1xSubmitVersion(t, a, draft.Reference, "jl61-"+day)
	return a1xHandoffRef(t, a, draft.Reference, filing.HandoffCauseFirstPosting, 1)
}

func jl61Pending(t *testing.T, a *app, ref string, attempt int64) time.Time {
	t.Helper()
	retry := a.dispatchWhileAccountingUnavailable(t)
	if h := a1xReadHandoff(t, a, ref); h.State != filing.HandoffStateRequested || h.JournalReference != "" {
		t.Fatalf("in-flight handoff = %+v", h)
	}
	event := a1xLatestHandoffEvent(t, a, ref)
	if n := readJSONCount(t, a.filingStore, `SELECT attempts FROM filing.event_delivery
		WHERE event_id=$1 AND destination='accounting' AND state='pending'`, event.ID); n != attempt {
		t.Fatalf("pending attempts = %d, want %d", n, attempt)
	}
	if want := a.clock.Now().Add(delivery.DefaultConfig().RetryDelay(int(attempt))); !retry.Equal(want) {
		t.Fatalf("handoff retry at %v, want %v", retry, want)
	}
	return retry
}

func jl61StartSimulation(t *testing.T, url string, env map[string]string, clock *mutableClock) (*app, error) {
	t.Helper()
	st, err := wiring.OpenAccountingStore(t.Context(), url)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	if err := accounting.CheckSimulatedModeStart(t.Context(), st); err != nil {
		return nil, err
	}
	return startAppWithClock(t, url, nil, deliveryStepped, env, clock), nil
}

func jl61CheckImport(t *testing.T, a *app, first filing.LiabilityHandoffView) {
	t.Helper()
	ready := journeyDecodeResponse[map[string]string](t, "cutover readiness",
		journeyCall(t, a, "readiness", http.MethodGet, "/readyz", "", ""), http.StatusOK)
	if ready["accounting_mode"] != "real" || ready["accounting_import_state"] != "finished" || ready["accounting_handoffs_imported"] != "1" {
		t.Fatalf("cutover readiness = %v", ready)
	}
	report := journeyDecodeResponse[accounting.ImportProgress](t, "import report",
		journeyCall(t, a, "import", http.MethodGet, "/api/v1/accounting-import", "accounting-a", ""), http.StatusOK)
	if report.State != "finished" || report.HandoffReference != first.Reference || report.JournalReference != first.JournalReference ||
		report.SimulatedHandoffs != 1 || report.RealHandoffs != 1 ||
		report.SimulatedAcknowledgements != 1 || report.RealAcknowledgements != 1 || report.RealEntries != 1 || report.SimulatedEntries != 1 {
		t.Fatalf("import report = %+v, want only %+v", report, first)
	}
}

func jl61Posted(t *testing.T, a *app, ref string) string {
	t.Helper()
	h := a1xReadHandoff(t, a, ref)
	if h.State != filing.HandoffStateAcknowledged || h.JournalReference == "" {
		t.Fatalf("expected acknowledgement for %s, got %+v", ref, h)
	}
	if n := readJSONCount(t, a.filingStore, `SELECT count(*) FROM filing.return_version_history
		WHERE "return"=$1 AND version_no=1 AND to_state='posted'`, h.Return); n != 1 {
		t.Fatalf("%s posted %d times", ref, n)
	}
	business := a1xFilingHandoffPayload(t, a, ref).Entries[0].BusinessReference
	if n := readJSONCount(t, a.accountingStore, `SELECT count(*) FROM accounting.outbox
		WHERE event_type=$1 AND data->>'handoff_reference'=$2`, filing.EventTypeLiabilityHandoffAcknowledged, ref); n != 1 {
		t.Fatalf("%s received %d acknowledgements", ref, n)
	}
	if n := readJSONCount(t, a.accountingStore, `SELECT count(*) FROM accounting.instruction i
		JOIN accounting.ledger_journal j ON j.id=i.journal_id
		JOIN accounting.ledger_entry e ON e.journal_id=j.id
		WHERE i.reference=$1 AND j.journal_reference=$2 AND e.business_reference=$3`, ref, h.JournalReference, business); n != 1 {
		t.Fatalf("%s has %d matching entries in %s", ref, n, h.JournalReference)
	}
	return h.JournalReference
}
