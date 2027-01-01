package e2e

import (
	"net/http"
	"testing"

	"github.com/mtjikuzu/civiclevy/internal/filing"
)

// TestFilingJ02DraftOpenSaveAndRefuseThroughHTTP proves F1i on the production
// build: the owner opens a return for an open obligation, saves two boxes and
// reads them back at revision 2, bad money precision is refused at its box
// pointer without writing, a scheduled obligation cannot be opened, another
// taxpayer cannot read or save the draft, and discarding removes the draft
// while the obligation stays open.
func TestFilingJ02DraftOpenSaveAndRefuseThroughHTTP(t *testing.T) {
	t.Parallel()
	a := startAppWithSteppedDelivery(t, newTestDatabase(t, "filingj02draft").url)
	fx := registerAndApproveTaxpayer(t, a, registrationSetup{})
	vat := activateVAT(t, a, fx, "", "")
	a.dispatchPass(t)

	clk := newFilingClock(t, a)
	clk.atLocal("2027-01-05", "09:00:00")
	clk.runDailyWork()

	list := journeyCall(t, a, "owner lists obligations", http.MethodGet,
		"/api/v1/registrations/"+vat.Reference+"/obligations", testTokenApplicant1, "")
	journeyStatus(t, "owner lists obligations", list, http.StatusOK)
	var page filing.ObligationPage
	journeyDecode(t, "owner lists obligations", list, &page)
	if len(page.Obligations) < 2 {
		t.Fatalf("obligations = %d, want at least two", len(page.Obligations))
	}
	openObligation, scheduledObligation := page.Obligations[0], page.Obligations[1]
	if openObligation.State != "open" || scheduledObligation.State != "scheduled" {
		t.Fatalf("obligation states = %s, %s; want open then scheduled",
			openObligation.State, scheduledObligation.State)
	}

	openedResp := journeyCall(t, a, "owner opens return", http.MethodPost,
		"/api/v1/obligations/"+openObligation.Reference+"/returns", testTokenApplicant1, "")
	journeyStatus(t, "owner opens return", openedResp, http.StatusCreated)
	var opened filing.ReturnView
	journeyDecode(t, "owner opens return", openedResp, &opened)
	if opened.Reference == "" || opened.Obligation != openObligation.Reference ||
		opened.DefinitionVersion != 1 || opened.State != filing.ReturnStateDraft ||
		opened.Revision != 1 || opened.Currency != "example" || len(opened.Fields) != 0 {
		t.Fatalf("opened return = %+v", opened)
	}
	returnPath := "/api/v1/returns/" + opened.Reference
	draftPath := returnPath + "/draft"

	savedResp := journeyCall(t, a, "owner saves two boxes", http.MethodPut, draftPath, testTokenApplicant1,
		journeyBody(t, "save two boxes", map[string]any{
			"revision": 1,
			"fields": map[string]any{
				"box_01_std_sales": "250000.00", "box_03_input_vat": "9000.00",
			},
		}))
	journeyStatus(t, "owner saves two boxes", savedResp, http.StatusOK)
	var saved filing.ReturnView
	journeyDecode(t, "owner saves two boxes", savedResp, &saved)
	if saved.Revision != 2 || string(saved.Fields["box_01_std_sales"]) != `"250000.00"` ||
		string(saved.Fields["box_03_input_vat"]) != `"9000.00"` {
		t.Fatalf("saved return = %+v", saved)
	}
	freshResp := journeyCall(t, a, "owner reads draft", http.MethodGet, returnPath, testTokenApplicant1, "")
	fresh := journeyDecodeT(t, "owner reads draft", freshResp, http.StatusOK)
	freshBody := snapshotBody(freshResp)
	if fresh.Revision != 2 || string(fresh.Fields["box_01_std_sales"]) != `"250000.00"` ||
		string(fresh.Fields["box_03_input_vat"]) != `"9000.00"` {
		t.Fatalf("fresh read = %+v", fresh)
	}

	returnsBefore, draftsBefore := f1iReturnTableCounts(t, a)
	badPrecision := journeyCall(t, a, "save excess precision", http.MethodPut, draftPath, testTokenApplicant1,
		journeyBody(t, "save excess precision", map[string]any{
			"revision": 2,
			"fields":   map[string]any{"box_01_std_sales": "10.005"},
		}))
	journeyAssertIssue(t, "save excess precision", badPrecision,
		"/fields/box_01_std_sales", "excess_precision", "")
	f1iAssertDraftUnchanged(t, a, returnPath, freshBody, returnsBefore, draftsBefore)

	for _, refusal := range []struct {
		name   string
		token  string
		method string
		path   string
		body   string
	}{
		{"another taxpayer reads draft", testTokenApplicant2, http.MethodGet, returnPath, ""},
		{"another taxpayer saves draft", testTokenApplicant2, http.MethodPut, draftPath,
			journeyBody(t, "other save", map[string]any{"revision": 2, "fields": map[string]any{"box_01_std_sales": "1.00"}})},
	} {
		resp := journeyCall(t, a, refusal.name, refusal.method, refusal.path, refusal.token, refusal.body)
		journeyProblem(t, refusal.name, resp, http.StatusNotFound)
		f1iAssertDraftUnchanged(t, a, returnPath, freshBody, returnsBefore, draftsBefore)
	}

	notOpen := journeyCall(t, a, "open scheduled return", http.MethodPost,
		"/api/v1/obligations/"+scheduledObligation.Reference+"/returns", testTokenApplicant1, "")
	journeyConflict(t, "open scheduled return", notOpen, "/obligation", "obligation_not_open")
	f1iAssertDraftUnchanged(t, a, returnPath, freshBody, returnsBefore, draftsBefore)

	discardedResp := journeyCall(t, a, "owner discards draft", http.MethodDelete, draftPath, testTokenApplicant1, "")
	journeyStatus(t, "owner discards draft", discardedResp, http.StatusOK)
	var discarded filing.ReturnView
	journeyDecode(t, "owner discards draft", discardedResp, &discarded)
	if discarded.State != filing.ReturnStateWithdrawn {
		t.Fatalf("discarded return = %+v, want withdrawn", discarded)
	}
	gone := journeyCall(t, a, "read discarded return", http.MethodGet, returnPath, testTokenApplicant1, "")
	journeyProblem(t, "read discarded return", gone, http.StatusNotFound)

	obligationResp := journeyCall(t, a, "owner reads open obligation", http.MethodGet,
		"/api/v1/obligations/"+openObligation.Reference, testTokenApplicant1, "")
	journeyStatus(t, "owner reads open obligation", obligationResp, http.StatusOK)
	var obligation filing.ObligationView
	journeyDecode(t, "owner reads open obligation", obligationResp, &obligation)
	if obligation.State != "open" {
		t.Fatalf("obligation after discarding draft = %+v, want open", obligation)
	}
	a.finishDelivery(t)
}

func journeyDecodeT(t *testing.T, step string, resp httpResult, want int) filing.ReturnView {
	t.Helper()
	journeyStatus(t, step, resp, want)
	var view filing.ReturnView
	journeyDecode(t, step, resp, &view)
	return view
}

func f1iReturnTableCounts(t *testing.T, a *app) (int64, int64) {
	t.Helper()
	return readJSONCount(t, a.filingStore, `SELECT count(*) FROM filing.tax_return`),
		readJSONCount(t, a.filingStore, `SELECT count(*) FROM filing.return_draft`)
}

func f1iAssertDraftUnchanged(t *testing.T, a *app, returnPath, wantBody string,
	returns, drafts int64,
) {
	t.Helper()
	resp := journeyCall(t, a, "read draft after refusal", http.MethodGet, returnPath, testTokenApplicant1, "")
	journeyStatus(t, "read draft after refusal", resp, http.StatusOK)
	if snapshotBody(resp) != wantBody {
		t.Fatalf("refusal changed the draft: got=%s want=%s", snapshotBody(resp), wantBody)
	}
	gotReturns, gotDrafts := f1iReturnTableCounts(t, a)
	if gotReturns != returns || gotDrafts != drafts {
		t.Fatalf("refusal changed return rows: returns %d->%d drafts %d->%d",
			returns, gotReturns, drafts, gotDrafts)
	}
}
