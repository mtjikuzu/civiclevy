package e2e

import (
	"net/http"
	"testing"

	"github.com/mtjikuzu/civiclevy/internal/filing"
	"github.com/mtjikuzu/civiclevy/internal/registration"
)

type f2pPrepareSnapshot struct {
	Obligations string
	History     int64
	Events      int64
}

func f2pE2EPrepareSnapshot(t *testing.T, a *app) f2pPrepareSnapshot {
	t.Helper()
	return f2pPrepareSnapshot{
		Obligations: readJSONString(t, a.filingStore,
			`SELECT COALESCE(string_agg(concat_ws(':', reference, registration_reference,
			            period_start, period_end, state, revision), ','
			            ORDER BY registration_reference, period_start), '')
			 FROM obligation`),
		History: readJSONCount(t, a.filingStore, `SELECT count(*) FROM obligation_history`),
		Events: readJSONCount(t, a.filingStore,
			`SELECT count(*) FROM outbox WHERE event_type = $1`,
			filing.EventType(filing.ActionObligationCreated)),
	}
}

func f2pObligationsPage(t *testing.T, a *app, registration string) filing.ObligationPage {
	t.Helper()
	resp := journeyCall(t, a, "list F2p obligations", http.MethodGet,
		"/api/v1/registrations/"+registration+"/obligations", testTokenApplicant1, "")
	journeyStatus(t, "list F2p obligations", resp, http.StatusOK)
	var page filing.ObligationPage
	journeyDecode(t, "list F2p obligations", resp, &page)
	return page
}

func f2pObligationsBody(t *testing.T, a *app, registration string) string {
	t.Helper()
	resp := journeyCall(t, a, "list F2p obligations", http.MethodGet,
		"/api/v1/registrations/"+registration+"/obligations", testTokenApplicant1, "")
	journeyStatus(t, "list F2p obligations", resp, http.StatusOK)
	return string(resp.Body)
}

type f2pProposedSuspension struct {
	Reference          string                           `json:"reference"`
	OutstandingReturns []registration.OutstandingReturn `json:"outstanding_returns"`
}

func f2pProposeSuspension(t *testing.T, a *app, tin, registration string) f2pProposedSuspension {
	t.Helper()
	resp := journeyCall(t, a, "propose F2p suspension", http.MethodPost,
		"/api/v1/taxpayers/"+tin+"/tax-types/"+registration+"/status-requests",
		testTokenApplicant1, journeyBody(t, "propose F2p suspension", map[string]any{
			"revision": 1, "proposed_state": "suspended",
			"reason": "real Filing prepare returns", "event_date": "2028-02-15",
		}))
	journeyStatus(t, "propose F2p suspension", resp, http.StatusOK)
	var proposed f2pProposedSuspension
	journeyDecode(t, "propose F2p suspension", resp, &proposed)
	return proposed
}

// TestFilingF2pPrepareReturnsExtendsThroughRegistryThroughHTTP proves F2p on
// the production build: proposing a suspension beyond the registration's
// current horizon has the registry ask real Filing to prepare returns through
// that day, creating exactly the missing obligations and none twice.
func TestFilingF2pPrepareReturnsExtendsThroughRegistryThroughHTTP(t *testing.T) {
	t.Parallel()
	a := startRealFilingApp(t, "filingf2pprepare")
	fx := registerAndApproveTaxpayer(t, a, registrationSetup{})
	vat := activateVAT(t, a, fx, "", "")
	a.dispatchPass(t)

	initial := f2pObligationsPage(t, a, vat.Reference)
	if len(initial.Obligations) != 12 ||
		initial.Obligations[11].PeriodStart != "2027-11-01" {
		t.Fatalf("initial obligations = %d last %q, want 12 through 2027-11-01",
			len(initial.Obligations), initial.Obligations[11].PeriodStart)
	}

	proposed := f2pProposeSuspension(t, a, fx.TIN, vat.Reference)
	if len(proposed.OutstandingReturns) != 13 {
		t.Fatalf("outstanding returns = %+v, want 13 due through 2028-02-15",
			proposed.OutstandingReturns)
	}
	last := proposed.OutstandingReturns[12]
	if last.PeriodStart != "2027-12-01" || last.PeriodEnd != "2028-01-01" ||
		last.DueDate != "2028-01-20" ||
		last.Obligation != filing.ObligationReference(vat.Reference, "vat_monthly", "2027-12-01") {
		t.Fatalf("last outstanding return = %+v, want December 2027 due 2028-01-20", last)
	}

	extended := f2pObligationsPage(t, a, vat.Reference)
	if len(extended.Obligations) != 15 {
		t.Fatalf("extended obligations = %d, want 15", len(extended.Obligations))
	}
	wantNew := []struct{ start, end string }{
		{"2027-12-01", "2028-01-01"},
		{"2028-01-01", "2028-02-01"},
		{"2028-02-01", "2028-03-01"},
	}
	for i, period := range wantNew {
		item := extended.Obligations[12+i]
		if item.PeriodStart != period.start || item.PeriodEnd != period.end ||
			item.State != filing.ObligationScheduled ||
			item.Reference != filing.ObligationReference(vat.Reference, "vat_monthly", period.start) {
			t.Fatalf("prepared obligation %d = %+v, want %s..%s scheduled",
				i, item, period.start, period.end)
		}
	}
	afterFirst := f2pE2EPrepareSnapshot(t, a)

	withdraw := journeyCall(t, a, "withdraw F2p suspension", http.MethodPost,
		"/api/v1/taxpayers/"+fx.TIN+"/tax-types/"+vat.Reference+
			"/status-requests/"+proposed.Reference+"/withdraw",
		testTokenApplicant1, journeyBody(t, "withdraw F2p suspension", map[string]any{
			"reason": "prepare again",
		}))
	journeyStatus(t, "withdraw F2p suspension", withdraw, http.StatusOK)

	repeated := f2pProposeSuspension(t, a, fx.TIN, vat.Reference)
	if len(repeated.OutstandingReturns) != len(proposed.OutstandingReturns) {
		t.Fatalf("repeat outstanding returns = %+v, want %+v",
			repeated.OutstandingReturns, proposed.OutstandingReturns)
	}
	for i := range proposed.OutstandingReturns {
		if repeated.OutstandingReturns[i] != proposed.OutstandingReturns[i] {
			t.Fatalf("repeat outstanding return %d = %+v, want %+v",
				i, repeated.OutstandingReturns[i], proposed.OutstandingReturns[i])
		}
	}
	if got := f2pE2EPrepareSnapshot(t, a); got != afterFirst {
		t.Fatalf("second prepare changed obligations: got=%+v want=%+v", got, afterFirst)
	}
	a.finishDelivery(t)
}

// TestFilingF2pStaleViewRefusesRegistryPrepareThroughHTTP proves a stale Filing
// view makes the registry's preparation operation refuse with its published
// conflict reason and leaves every snapshot unchanged.
func TestFilingF2pStaleViewRefusesRegistryPrepareThroughHTTP(t *testing.T) {
	t.Parallel()
	a := startRealFilingApp(t, "filingf2pstale")
	fx := registerAndApproveTaxpayer(t, a, registrationSetup{})
	vat := activateVAT(t, a, fx, "", "")
	a.dispatchPass(t)

	if _, err := a.filingStore.Exec(t.Context(),
		`UPDATE registration_view SET view_state = $2, revision = revision + 1
		 WHERE registration_reference = $1`, vat.Reference, filing.ViewStale); err != nil {
		t.Fatalf("mark registration view stale: %v", err)
	}
	beforeSnapshot := filingSnapshot(t, a)
	beforeObligations := f2pE2EPrepareSnapshot(t, a)
	beforeBody := f2pObligationsBody(t, a, vat.Reference)
	beforeRequests := readJSONCount(t, a.store,
		`SELECT count(*) FROM type_registration_status_request`)

	resp := journeyCall(t, a, "propose F2p suspension with stale view", http.MethodPost,
		"/api/v1/taxpayers/"+fx.TIN+"/tax-types/"+vat.Reference+"/status-requests",
		testTokenApplicant1, journeyBody(t, "propose F2p suspension with stale view", map[string]any{
			"revision": 1, "proposed_state": "suspended",
			"reason": "stale Filing view", "event_date": "2028-02-15",
		}))
	journeyConflict(t, "propose F2p suspension with stale view", resp,
		"/registration_reference", "registration_view_not_ready")

	if got := filingSnapshot(t, a); got != beforeSnapshot {
		t.Fatalf("stale refusal changed Filing snapshot: got=%+v want=%+v", got, beforeSnapshot)
	}
	if got := f2pE2EPrepareSnapshot(t, a); got != beforeObligations {
		t.Fatalf("stale refusal changed obligations: got=%+v want=%+v", got, beforeObligations)
	}
	if got := f2pObligationsBody(t, a, vat.Reference); got != beforeBody {
		t.Fatalf("stale refusal changed obligations response:\ngot=%s\nwant=%s", got, beforeBody)
	}
	if got := readJSONCount(t, a.store,
		`SELECT count(*) FROM type_registration_status_request`); got != beforeRequests {
		t.Fatalf("stale refusal created a status request: got=%d want=%d", got, beforeRequests)
	}
	a.finishDelivery(t)
}
