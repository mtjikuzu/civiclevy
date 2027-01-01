package e2e

import (
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/mtjikuzu/civiclevy/internal/filing"
)

const (
	filingJ19Reason  = "Reduce sales to the audited figure"
	filingJ19Amended = `{"box_01_std_sales":"250000.00","box_02_output_vat":"25000.00",` +
		`"box_03_input_vat":"12000.00","box_04_import_vat":"1000.00",` +
		`"box_05_net_tax_due":"12000.00"}`
	filingJ19ThirdFields = `{"box_01_std_sales":"250000.00","box_02_output_vat":"25000.00",` +
		`"box_03_input_vat":"10000.00","box_04_import_vat":"1000.00",` +
		`"box_05_net_tax_due":"14000.00"}`
	filingJ19AmendBody = `{"acknowledged_warnings":[],"confirm_supersede":true}`
)

func filingJ19ReturnPath(ref string) string {
	return "/api/v1/returns/" + ref
}

func filingJ19VersionState(t *testing.T, a *app, ref string, version int) string {
	t.Helper()
	return readJSONString(t, a.filingStore,
		`SELECT state FROM filing.return_version WHERE "return" = $1 AND version_no = $2`,
		ref, version)
}

func filingJ19DurableState(t *testing.T, a *app, ref string) string {
	t.Helper()
	var state string
	err := a.filingStore.QueryRow(t.Context(), `SELECT
		COALESCE((SELECT string_agg(to_jsonb(v)::text, ',' ORDER BY v.version_no)
		          FROM filing.return_version v WHERE v."return" = $1), '') || '|' ||
		COALESCE((SELECT string_agg(to_jsonb(h)::text, ',' ORDER BY h.id)
		          FROM filing.return_version_history h WHERE h."return" = $1), '') || '|' ||
		COALESCE((SELECT string_agg(to_jsonb(d)::text, ',' ORDER BY d."return")
		          FROM filing.return_draft d WHERE d."return" = $1), '') || '|' ||
		COALESCE((SELECT string_agg(to_jsonb(tr)::text, ',' ORDER BY tr.reference)
		          FROM filing.tax_return tr WHERE tr.reference = $1), '') || '|' ||
		COALESCE((SELECT string_agg(to_jsonb(a)::text, ',' ORDER BY a.version_no)
		          FROM filing.assessment a WHERE a."return" = $1), '') || '|' ||
		COALESCE((SELECT string_agg(to_jsonb(h)::text, ',' ORDER BY h.reference)
		          FROM filing.liability_handoff h WHERE h."return" = $1), '') || '|' ||
		COALESCE((SELECT string_agg(to_jsonb(e)::text, ',' ORDER BY e.handoff, e.sequence)
		          FROM filing.liability_handoff_entry e
		          JOIN filing.liability_handoff h ON h.reference = e.handoff
		          WHERE h."return" = $1), '') || '|' ||
		COALESCE((SELECT string_agg(event_id || ':' || event_type, ',' ORDER BY event_id)
		          FROM filing.outbox), '') || '|' ||
		COALESCE((SELECT string_agg(to_jsonb(r)::text, ',' ORDER BY r.reference)
		          FROM filing.filing_receipt r WHERE r."return" = $1), '') || '|' ||
		COALESCE((SELECT last_value::text || ':' || is_called::text
		          FROM filing.filing_receipt_reference_seq), '')`, ref).Scan(&state)
	if err != nil {
		t.Fatalf("read Filing return state: %v", err)
	}
	return state
}

func filingJ19Snapshot(t *testing.T, a *app, ref string) string {
	t.Helper()
	return fmt.Sprintf("%+v|%s", filingSnapshot(t, a), filingJ19DurableState(t, a, ref))
}

func filingJ19Amend(t *testing.T, a *app, ref, fields, reason string) {
	t.Helper()
	started := journeyCall(t, a, "start amendment", http.MethodPost,
		filingJ19ReturnPath(ref)+"/amendments", testTokenApplicant1,
		journeyBody(t, "start amendment", map[string]any{"reason": reason}))
	journeyStatus(t, "start amendment", started, http.StatusCreated)
	edited := journeyCall(t, a, "edit amendment draft", http.MethodPut,
		filingJ19ReturnPath(ref)+"/draft", testTokenApplicant1,
		`{"revision":1,"fields":`+fields+`}`)
	journeyStatus(t, "edit amendment draft", edited, http.StatusOK)
}

func filingJ19SubmitVersion(t *testing.T, a *app, ref, key string, want int) filing.ReturnVersionView {
	t.Helper()
	resp := a.filingSubmitCall(t, "owner submits return version", http.MethodPost,
		filingJ19ReturnPath(ref)+"/submission", testTokenApplicant1,
		filingJ19AmendBody, key)
	version := journeyDecodeResponse[filing.ReturnVersionView](t,
		"owner submits return version", resp, want)
	return version
}

// TestFilingJ19AmendmentWaitsForPriorThroughHTTP proves F2k and F2j on the
// production build: a version submitted while the earlier one is in flight
// waits in awaiting_prior with no handoff, a further submission is refused
// without changing state, and once Accounting recovers the waiting version is
// released, assessed and reverses the version that stood when it was handed
// over.
func TestFilingJ19AmendmentWaitsForPriorThroughHTTP(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "unavailable"), []byte("1"), 0o600); err != nil {
		t.Fatalf("write unavailable fixture: %v", err)
	}
	a := startAppWithDelivery(t, newTestDatabase(t, "filingj19").url, nil,
		deliveryStepped, map[string]string{accountingFixtureDir: dir})
	fx := registerAndApproveTaxpayer(t, a, registrationSetup{})
	vat := activateVAT(t, a, fx, "", "")
	a.dispatchPass(t)

	clk := newFilingClock(t, a)
	clk.atLocal("2027-01-05", "09:00:00")
	clk.runDailyWork()
	obligation := filingOpenObligation(t, a, testTokenApplicant1, vat.Reference)
	opened := filingSaveCleanDraft(t, a, testTokenApplicant1, obligation.Reference)
	ref := opened.Reference
	versionOne := a.filingSubmitCall(t, "owner files F1", http.MethodPost,
		filingJ19ReturnPath(ref)+"/submission", testTokenApplicant1,
		`{"acknowledged_warnings":[]}`, "j19-v1")
	if got := journeyDecodeResponse[filing.ReturnVersionView](t, "owner files F1",
		versionOne, http.StatusCreated); got.Version != 1 || got.Receipt == nil {
		t.Fatalf("version 1 reply = %+v", got)
	}
	filingJ19AssertFirstInFlight(t, a, ref)

	filingJ19Amend(t, a, ref, filingJ19Amended, filingJ19Reason)
	versionTwo := filingJ19SubmitVersion(t, a, ref, "j19-v2", http.StatusCreated)
	filingJ19AssertWaiting(t, a, ref, versionTwo)
	filingJ19AssertThirdRefused(t, a, ref)
	retry := filingJ19AssertNothingReceived(t, a, clk, ref)

	if err := os.Remove(filepath.Join(dir, "unavailable")); err != nil {
		t.Fatalf("remove unavailable fixture: %v", err)
	}
	a.clock.Set(retry)
	filingJ19RecoverAndPost(t, a, ref)
	filingJ19AssertJournal(t, a, ref)
	filingJ19AssertNotices(t, a, ref)
}

func filingJ19AssertFirstInFlight(t *testing.T, a *app, ref string) {
	t.Helper()
	a.dispatchWhileAccountingUnavailable(t)
	if got := filingJ19VersionState(t, a, ref, 1); got != filing.ReturnStateHandedOver {
		t.Fatalf("version 1 state = %q, want handed_over", got)
	}
	if got := readJSONString(t, a.filingStore,
		`SELECT state FROM filing.liability_handoff WHERE "return" = $1`, ref); got != filing.HandoffStateRequested {
		t.Fatalf("first handoff state = %q, want requested", got)
	}
	if got := readJSONCount(t, a.accountingStore, `SELECT count(*) FROM accounting.journal`); got != 0 {
		t.Fatalf("Accounting journal rows while unavailable = %d, want 0", got)
	}
}

func filingJ19AssertWaiting(t *testing.T, a *app, ref string,
	version filing.ReturnVersionView,
) {
	t.Helper()
	if version.Version != 2 || version.PriorVersion != 1 ||
		version.State != filing.ReturnStateAwaitingPrior || version.Receipt == nil ||
		version.Receipt.Version != 2 {
		t.Fatalf("version 2 reply = %+v, want awaiting_prior with its own receipt", version)
	}
	if got := filingJ19VersionState(t, a, ref, 2); got != filing.ReturnStateAwaitingPrior {
		t.Fatalf("stored version 2 state = %q, want awaiting_prior", got)
	}
	if got := readJSONCount(t, a.filingStore,
		`SELECT count(*) FROM filing.assessment WHERE "return" = $1`, ref); got != 1 {
		t.Fatalf("assessments after waiting submission = %d, want 1", got)
	}
	if got := readJSONCount(t, a.filingStore,
		`SELECT count(*) FROM filing.outbox WHERE event_type = $1`,
		filing.EventType(filing.ActionReturnAssessed)); got != 1 {
		t.Fatalf("return_assessed events after waiting submission = %d, want 1", got)
	}
	if got := readJSONCount(t, a.filingStore,
		`SELECT count(*) FROM filing.liability_handoff_entry e
		 JOIN filing.liability_handoff h ON h.reference = e.handoff
		 WHERE h."return" = $1 AND e.version_no = 2`, ref); got != 0 {
		t.Fatalf("handoff entries for waiting version 2 = %d, want 0", got)
	}
}

func filingJ19AssertThirdRefused(t *testing.T, a *app, ref string) {
	t.Helper()
	filingJ19Amend(t, a, ref, filingJ19ThirdFields, "Second amendment")
	before := filingJ19Snapshot(t, a, ref)
	resp := a.filingSubmitCall(t, "third submission while two versions in flight",
		http.MethodPost, filingJ19ReturnPath(ref)+"/submission", testTokenApplicant1,
		filingJ19AmendBody, "j19-v3")
	journeyConflict(t, "third submission while two versions in flight", resp,
		"/return", "version_in_flight")
	if after := filingJ19Snapshot(t, a, ref); after != before {
		t.Fatalf("refused third submission changed state:\nbefore=%s\nafter=%s", before, after)
	}
}

func filingJ19AssertNothingReceived(t *testing.T, a *app, clk *filingClock, ref string) time.Time {
	t.Helper()
	clk.atLocal("2027-01-05", "10:00:00")
	retry := a.dispatchWhileAccountingUnavailable(t)
	if got := readJSONCount(t, a.accountingStore, `SELECT count(*) FROM accounting.journal`); got != 0 {
		t.Fatalf("Accounting journal rows while unavailable = %d, want 0", got)
	}
	if got := filingJ19VersionState(t, a, ref, 1); got != filing.ReturnStateHandedOver {
		t.Fatalf("version 1 state while unavailable = %q, want handed_over", got)
	}
	if got := filingJ19VersionState(t, a, ref, 2); got != filing.ReturnStateAwaitingPrior {
		t.Fatalf("version 2 state while unavailable = %q, want awaiting_prior", got)
	}
	if got := readJSONCount(t, a.filingStore,
		`SELECT count(*) FROM filing.outbox WHERE event_type = $1`,
		filing.EventType(filing.ActionFilingAssessmentNotice)); got != 0 {
		t.Fatalf("assessment notices before acknowledgement = %d, want 0", got)
	}
	if got := readJSONCount(t, a.store,
		`SELECT count(*) FROM owner_notice WHERE family = 'filing_assessment_notice'`); got != 0 {
		t.Fatalf("assessment owner notices before acknowledgement = %d, want 0", got)
	}
	return retry
}

func filingJ19RecoverAndPost(t *testing.T, a *app, ref string) {
	t.Helper()
	filingJ19DispatchUntil(t, a, "version 1 posts", func() bool {
		return filingJ19VersionState(t, a, ref, 1) == filing.ReturnStatePosted
	})
	if got := filingJ19VersionState(t, a, ref, 2); got != filing.ReturnStateHandedOver {
		t.Fatalf("released version 2 state after version 1 posted = %q, want handed_over", got)
	}
	filingJ19DispatchUntil(t, a, "version 2 posts", func() bool {
		return filingJ19VersionState(t, a, ref, 2) == filing.ReturnStatePosted
	})
	if got := readJSONString(t, a.filingStore,
		`SELECT standing_version::text FROM filing.tax_return WHERE reference = $1`, ref); got != "2" {
		t.Fatalf("standing version = %s, want 2", got)
	}
	for range 3 {
		a.dispatchPass(t)
	}
}

func filingJ19DispatchUntil(t *testing.T, a *app, what string, done func() bool) {
	t.Helper()
	for range 8 {
		a.dispatchPass(t)
		if done() {
			return
		}
	}
	t.Fatalf("timed out waiting for %s", what)
}

func filingJ19AssertJournal(t *testing.T, a *app, ref string) {
	t.Helper()
	var journal string
	if err := a.accountingStore.QueryRow(t.Context(), `SELECT COALESCE(string_agg(
		kind || ':' || version_no::text || ':' || amount || ':' || currency || ':' || reverses,
		',' ORDER BY id), '') FROM accounting.journal WHERE return_reference = $1`, ref).
		Scan(&journal); err != nil {
		t.Fatalf("read Accounting journal: %v", err)
	}
	want := "post:1:15000.00:example:," +
		"reverse:1:15000.00:example:" + ref + "/v1/post/1," +
		"post:2:12000.00:example:"
	if journal != want {
		t.Fatalf("Accounting journal = %s, want %s", journal, want)
	}
}

func filingJ19AssertNotices(t *testing.T, a *app, ref string) {
	t.Helper()
	if got := readJSONCount(t, a.filingStore,
		`SELECT count(*) FROM filing.outbox WHERE event_type = $1`,
		filing.EventType(filing.ActionFilingAssessmentNotice)); got != 2 {
		t.Fatalf("assessment notice events = %d, want 2", got)
	}
	for version, wantNumber := range map[int]string{1: "notice-000003", 2: "notice-000004"} {
		eventID := fmt.Sprintf("filing-assessment-notice:%s:v%d", ref, version)
		if got := readJSONString(t, a.store,
			`SELECT notice_number FROM owner_notice WHERE event_id = $1
			   AND family = 'filing_assessment_notice'`, eventID); got != wantNumber {
			t.Fatalf("assessment notice for version %d = %q, want %s",
				version, got, wantNumber)
		}
	}
	if got := readJSONCount(t, a.store,
		`SELECT count(*) FROM owner_notice WHERE family = 'filing_assessment_notice'`); got != 2 {
		t.Fatalf("assessment notices = %d, want 2", got)
	}
}
