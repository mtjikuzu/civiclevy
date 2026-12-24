package e2e

import (
	"net/http"
	"testing"
	"time"

	"github.com/mtjikuzu/civiclevy/internal/filing"
)

// TestFilingJ08ExtensionRequestThroughHTTP walks the request and withdrawal
// part of J8 on the production build: the owner proposes a pack-length
// extension without moving the obligation, a second request conflicts with an
// unchanged snapshot, and the shared request path reads and withdraws it.
func TestFilingJ08ExtensionRequestThroughHTTP(t *testing.T) {
	t.Parallel()
	a := startAppWithSteppedDelivery(t, newTestDatabase(t, "filingj08").url)
	fx := registerAndApproveTaxpayer(t, a, registrationSetup{})
	vat := activateVAT(t, a, fx, "", "")
	a.dispatchPass(t)
	c := newFilingClock(t, a)
	c.toDay("2027-01-05")

	registrationPath := "/api/v1/registrations/" + vat.Reference + "/obligations"
	listed := journeyCall(t, a, "owner lists obligations", http.MethodGet,
		registrationPath, testTokenApplicant1, "")
	journeyStatus(t, "owner lists obligations", listed, http.StatusOK)
	var page filing.ObligationPage
	journeyDecode(t, "owner lists obligations", listed, &page)
	obligation := filingJ08DecemberObligation(t, page, testInstant.Format(time.DateOnly))

	path := "/api/v1/obligations/" + obligation.Reference + "/extension-requests"
	before := filingSnapshot(t, a)
	missing := journeyCall(t, a, "extension request without reason", http.MethodPost,
		path, testTokenApplicant1, "{}")
	journeyAssertIssue(t, "extension request without reason", missing,
		"/reason", "reason_required", "")
	if got := filingSnapshot(t, a); got != before {
		t.Fatalf("refused extension request changed snapshot: before=%+v after=%+v", before, got)
	}

	created := journeyCall(t, a, "owner requests extension", http.MethodPost,
		path, testTokenApplicant1, `{"reason":"Additional time to gather invoices"}`)
	view := journeyDecodeResponse[filing.RequestView](t, "owner requests extension", created, http.StatusCreated)
	if view.State != "proposed" || view.RequestedDays != 30 ||
		view.CurrentDueDate != "2027-01-20" || view.ProposedDueDate != "2027-02-19" ||
		len(view.History) != 1 || view.History[0].ToState != "proposed" {
		t.Fatalf("created extension request = %+v", view)
	}
	assertFilingJ08DueDate(t, a, obligation.Reference, "2027-01-20", "open")

	before = filingSnapshot(t, a)
	second := journeyCall(t, a, "second extension request while pending", http.MethodPost,
		path, testTokenApplicant1, `{"reason":"Another request"}`)
	journeyConflict(t, "second extension request while pending", second,
		"/obligation", "extension_already_pending")
	if got := filingSnapshot(t, a); got != before {
		t.Fatalf("pending conflict changed snapshot: before=%+v after=%+v", before, got)
	}

	requestPath := "/api/v1/filing-requests/" + view.Reference
	read := journeyCall(t, a, "owner reads request", http.MethodGet,
		requestPath, testTokenApplicant1, "")
	readView := journeyDecodeResponse[filing.RequestView](t, "owner reads request", read, http.StatusOK)
	if readView.Reference != view.Reference || readView.State != "proposed" || len(readView.History) != 1 {
		t.Fatalf("read request = %+v", readView)
	}
	other := journeyCall(t, a, "another applicant reads request", http.MethodGet,
		requestPath, testTokenApplicant2, "")
	journeyProblem(t, "another applicant reads request", other, http.StatusNotFound)
	if got := filingSnapshot(t, a); got != before {
		t.Fatalf("refused request read changed snapshot: before=%+v after=%+v", before, got)
	}

	withdrawn := journeyCall(t, a, "owner withdraws request", http.MethodPost,
		requestPath+"/withdrawal", testTokenApplicant1, "")
	withdrawnView := journeyDecodeResponse[filing.RequestView](t, "owner withdraws request", withdrawn, http.StatusOK)
	if withdrawnView.State != "withdrawn" || withdrawnView.Revision != 2 ||
		len(withdrawnView.History) != 2 || withdrawnView.History[1].ToState != "withdrawn" {
		t.Fatalf("withdrawn request = %+v", withdrawnView)
	}
	assertFilingJ08DueDate(t, a, obligation.Reference, "2027-01-20", "open")
	if got := readJSONCount(t, a.filingStore, `SELECT count(*) FROM filing.request`); got != 1 {
		t.Fatalf("stored requests = %d, want 1", got)
	}
	if got := readJSONCount(t, a.filingStore, `SELECT count(*) FROM filing.request_history`); got != 2 {
		t.Fatalf("stored request history = %d, want 2", got)
	}
}

func filingJ08DecemberObligation(t *testing.T, page filing.ObligationPage,
	periodStart string,
) filing.ObligationView {
	t.Helper()
	for _, item := range page.Obligations {
		if item.PeriodStart == periodStart {
			return item
		}
	}
	t.Fatalf("obligation page has no period starting %s: %+v", periodStart, page.Obligations)
	return filing.ObligationView{}
}

func assertFilingJ08DueDate(t *testing.T, a *app, obligation, due, state string) {
	t.Helper()
	read := journeyCall(t, a, "owner reads obligation", http.MethodGet,
		"/api/v1/obligations/"+obligation, testTokenApplicant1, "")
	view := journeyDecodeResponse[filing.ObligationView](t, "owner reads obligation", read, http.StatusOK)
	if view.EffectiveDueDate != due || view.State != state || view.Extended {
		t.Fatalf("obligation = due %s state %s extended %v, want %s %s unextended",
			view.EffectiveDueDate, view.State, view.Extended, due, state)
	}
}
