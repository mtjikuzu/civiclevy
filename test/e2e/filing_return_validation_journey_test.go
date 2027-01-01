package e2e

import (
	"net/http"
	"testing"

	"github.com/mtjikuzu/civiclevy/internal/filing"
)

// TestFilingJ02ValidationThroughHTTP proves F1j on the production build: a
// saved draft with a missing required box and a wrong total returns both
// issues with pointers and reasons, a clean draft returns no issues and the
// computed values as money strings, and neither call changes the draft or its
// revision.
func TestFilingJ02ValidationThroughHTTP(t *testing.T) {
	t.Parallel()
	a := startAppWithSteppedDelivery(t, newTestDatabase(t, "filingj02validation").url)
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
	if len(page.Obligations) == 0 {
		t.Fatal("no obligations opened for the active registration")
	}
	openedResp := journeyCall(t, a, "owner opens return", http.MethodPost,
		"/api/v1/obligations/"+page.Obligations[0].Reference+"/returns", testTokenApplicant1, "")
	journeyStatus(t, "owner opens return", openedResp, http.StatusCreated)
	var opened filing.ReturnView
	journeyDecode(t, "owner opens return", openedResp, &opened)
	returnPath := "/api/v1/returns/" + opened.Reference
	draftPath := returnPath + "/draft"
	validationPath := returnPath + "/validation"

	savedResp := journeyCall(t, a, "owner saves incomplete draft", http.MethodPut, draftPath,
		testTokenApplicant1, journeyBody(t, "save incomplete draft", map[string]any{
			"revision": 1,
			"fields": map[string]any{
				"box_01_std_sales": "250000.00", "box_03_input_vat": "9000.00",
				"box_04_import_vat": "1000.00", "box_05_net_tax_due": "14000.00",
			},
		}))
	journeyStatus(t, "owner saves incomplete draft", savedResp, http.StatusOK)
	draftBody := snapshotBody(readDraftResponse(t, a, returnPath))
	returnsBefore, draftsBefore := f1iReturnTableCounts(t, a)

	invalidResp := journeyCall(t, a, "validate incomplete draft", http.MethodPost,
		validationPath, testTokenApplicant1, "")
	journeyStatus(t, "validate incomplete draft", invalidResp, http.StatusOK)
	invalid := decodeReturnValidation(t, invalidResp)
	assertValidationIssue(t, invalid, "/fields/box_02_output_vat", "required")
	assertValidationIssue(t, invalid, "/fields/box_05_net_tax_due", "total_mismatch")
	if len(invalid.Issues) != 2 || len(invalid.Warnings) != 0 ||
		invalid.Computed["box_02_output_vat"] != "25000.00" ||
		invalid.Computed["box_05_net_tax_due"] != "15000.00" {
		t.Fatalf("invalid validation = %+v, want two issues and computed money strings", invalid)
	}
	f1iAssertDraftUnchanged(t, a, returnPath, draftBody, returnsBefore, draftsBefore)

	cleanResp := journeyCall(t, a, "owner saves clean draft", http.MethodPut, draftPath,
		testTokenApplicant1, journeyBody(t, "save clean draft", map[string]any{
			"revision": 2,
			"fields": map[string]any{
				"box_01_std_sales": "250000.00", "box_02_output_vat": "25000.00",
				"box_03_input_vat": "9000.00", "box_04_import_vat": "1000.00",
				"box_05_net_tax_due": "15000.00",
			},
		}))
	journeyStatus(t, "owner saves clean draft", cleanResp, http.StatusOK)
	draftBody = snapshotBody(readDraftResponse(t, a, returnPath))
	returnsBefore, draftsBefore = f1iReturnTableCounts(t, a)

	cleanValidation := journeyCall(t, a, "validate clean draft", http.MethodPost,
		validationPath, testTokenApplicant1, "{}")
	journeyStatus(t, "validate clean draft", cleanValidation, http.StatusOK)
	clean := decodeReturnValidation(t, cleanValidation)
	if len(clean.Issues) != 0 || len(clean.Warnings) != 0 ||
		clean.Computed["box_02_output_vat"] != "25000.00" ||
		clean.Computed["box_05_net_tax_due"] != "15000.00" {
		t.Fatalf("clean validation = %+v, want no issues and computed money strings", clean)
	}
	f1iAssertDraftUnchanged(t, a, returnPath, draftBody, returnsBefore, draftsBefore)

	refused := journeyCall(t, a, "another taxpayer validates draft", http.MethodPost,
		validationPath, testTokenApplicant2, "")
	journeyProblem(t, "another taxpayer validates draft", refused, http.StatusNotFound)
	f1iAssertDraftUnchanged(t, a, returnPath, draftBody, returnsBefore, draftsBefore)
	a.finishDelivery(t)
}

func readDraftResponse(t *testing.T, a *app, returnPath string) httpResult {
	t.Helper()
	resp := journeyCall(t, a, "owner reads draft", http.MethodGet, returnPath, testTokenApplicant1, "")
	journeyStatus(t, "owner reads draft", resp, http.StatusOK)
	return resp
}

func decodeReturnValidation(t *testing.T, resp httpResult) filing.ReturnValidation {
	t.Helper()
	var result filing.ReturnValidation
	journeyDecode(t, "decode validation", resp, &result)
	return result
}

func assertValidationIssue(t *testing.T, result filing.ReturnValidation, pointer, reason string) {
	t.Helper()
	for _, issue := range result.Issues {
		if issue.Pointer == pointer && issue.Reason == reason && issue.Detail != "" {
			return
		}
	}
	t.Fatalf("issues = %+v, want %s %s with detail", result.Issues, pointer, reason)
}
