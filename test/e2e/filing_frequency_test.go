package e2e

import (
	"net/http"
	"testing"

	"github.com/mtjikuzu/civiclevy/internal/filing"
)

// TestF3fFrequencyChangeThroughProductionWiring proves the registry's real
// opened-periods port and the Filing frequency fact work together on the
// production build: monthly VAT periods before the change stay monthly, the
// monthly rows from the effective day are cancelled, and quarterly periods
// exist from that day.
func TestF3fFrequencyChangeThroughProductionWiring(t *testing.T) {
	t.Parallel()
	a := startAppWithSteppedDelivery(t, newTestDatabase(t, "filingf3f").url)
	fx := registerTaxpayerWithVAT(t, a, registrationSetup{})
	a.dispatchPass(t)
	c := newFilingClock(t, a)
	c.toDay("2027-02-02")

	proposal := journeyBody(t, "propose quarterly VAT", map[string]any{
		"registration":      fx.VAT.Reference,
		"expected_revision": fx.VAT.Revision,
		"frequency":         "quarterly",
		"start":             "2027-04-01",
	})
	proposed := journeyCall(t, a, "propose quarterly VAT", http.MethodPost,
		"/api/v1/frequency-changes", testTokenApplicant1, proposal)
	proposedView := journeyDecodeResponse[struct {
		Reference string `json:"reference"`
	}](t, "propose quarterly VAT", proposed, http.StatusOK)
	actions := "/api/v1/frequency-changes/" + proposedView.Reference + "/actions"
	recommend := journeyBody(t, "recommend quarterly VAT", map[string]any{
		"action": "recommend", "expected_revision": 1,
	})
	journeyStatus(t, "recommend quarterly VAT", journeyCall(t, a, "recommend quarterly VAT",
		http.MethodPost, actions, "supervisor-a", recommend), http.StatusOK)
	approve := journeyBody(t, "approve quarterly VAT", map[string]any{
		"action": "approve", "expected_revision": 2,
	})
	journeyStatus(t, "approve quarterly VAT", journeyCall(t, a, "approve quarterly VAT",
		http.MethodPost, actions, "commissioner-a", approve), http.StatusOK)
	a.dispatchPass(t)

	path := "/api/v1/registrations/" + fx.VAT.Reference + "/obligations"
	listed := journeyCall(t, a, "list changed obligations", http.MethodGet, path, testTokenApplicant1, "")
	page := journeyDecodeResponse[filing.ObligationPage](t, "list changed obligations", listed, http.StatusOK)
	byKey := map[string]filing.ObligationView{}
	for _, item := range page.Obligations {
		byKey[item.ReturnType+":"+item.PeriodStart] = item
	}
	for _, start := range []string{"2027-01-01", "2027-02-01", "2027-03-01"} {
		item, ok := byKey["vat_monthly:"+start]
		if !ok || item.State == filing.ObligationCancelled {
			t.Fatalf("monthly %s after change = %+v found=%v, want live monthly", start, item, ok)
		}
	}
	cancelled, ok := byKey["vat_monthly:2027-04-01"]
	if !ok || cancelled.State != filing.ObligationCancelled {
		t.Fatalf("monthly April after change = %+v found=%v, want cancelled", cancelled, ok)
	}
	quarter, ok := byKey["vat_quarterly:2027-04-01"]
	if !ok || quarter.PeriodEnd != "2027-07-01" || quarter.StatutoryDueDate != "2027-07-20" {
		t.Fatalf("quarterly April after change = %+v found=%v, want April to July due 2027-07-20", quarter, ok)
	}
}
