package e2e

import (
	"net/http"
	"testing"

	"github.com/mtjikuzu/civiclevy/internal/filing"
	"github.com/mtjikuzu/civiclevy/internal/registration"
)

// TestFilingF2qAcceptedFilingCountsAsRegistryActivityThroughHTTP proves the
// J20 dormancy leg for F2q on the production build: an accepted non-nil return
// delivered to the registry keeps its taxpayer active at a boundary where an
// otherwise identical unfiled taxpayer becomes dormant.
func TestFilingF2qAcceptedFilingCountsAsRegistryActivityThroughHTTP(t *testing.T) {
	t.Parallel()
	a := startAppWithSteppedDelivery(t, newTestDatabase(t, "filingf2qactivity").url)
	filingTaxpayer := registerAndApproveTaxpayer(t, a, registrationSetup{})
	idleProfile := validOrganisationProfile()
	idleProfile["contact"] = map[string]any{"email": "idle@example.test", "phone": "+12345679"}
	idle := registerAndApproveTaxpayer(t, a, registrationSetup{
		Kind: "organisation", Applicant: testTokenApplicant2, Profile: idleProfile,
	})
	vat := activateVAT(t, a, filingTaxpayer, "", "")
	a.dispatchPass(t)

	clk := newFilingClock(t, a)
	clk.toDay("2027-01-05")
	obligation := filingOpenObligation(t, a, testTokenApplicant1, vat.Reference)
	opened := filingSaveCleanDraft(t, a, testTokenApplicant1, obligation.Reference)
	version := journeyDecodeResponse[filing.ReturnVersionView](t, "owner submits return",
		a.filingSubmitCall(t, "owner submits return", http.MethodPost,
			"/api/v1/returns/"+opened.Reference+"/submission",
			testTokenApplicant1, `{"acknowledged_warnings":[]}`, "submit-f2q"), http.StatusCreated)
	if version.Nil || version.FiledOn != "2027-01-05" ||
		version.State != filing.ReturnStateSubmitted {
		t.Fatalf("accepted non-nil version = %+v", version)
	}
	taxpayerRef := filingTaxpayer.Application.TaxpayerRef
	if got := readJSONCount(t, a.store,
		`SELECT count(*) FROM taxpayer_activity WHERE taxpayer = $1 AND kind = $2`,
		taxpayerRef, registration.ActivityVATFiling); got != 0 {
		t.Fatalf("vat filing activity rows before delivery = %d, want 0", got)
	}

	a.dispatchPass(t)
	eventID := "return-submitted:" + opened.Reference + ":v1"
	if got := readJSONCount(t, a.filingStore,
		`SELECT count(*) FROM filing.event_delivery
		 WHERE destination = $1 AND event_id = $2 AND state = 'acknowledged'`,
		registration.FilingActivityDestination, eventID); got != 1 {
		t.Fatalf("acknowledged filing activity deliveries = %d, want 1", got)
	}
	if got := readJSONCount(t, a.store,
		`SELECT count(*) FROM taxpayer_activity WHERE taxpayer = $1 AND kind = $2`,
		taxpayerRef, registration.ActivityVATFiling); got != 1 {
		t.Fatalf("vat filing activity rows after delivery = %d, want 1", got)
	}
	if got := readJSONString(t, a.store,
		`SELECT to_char(activity_date, 'YYYY-MM-DD') FROM taxpayer_activity
		 WHERE taxpayer = $1 AND kind = $2`, taxpayerRef, registration.ActivityVATFiling); got != "2027-01-05" {
		t.Fatalf("vat filing activity date = %q, want 2027-01-05", got)
	}
	if got := readJSONCount(t, a.store,
		`SELECT count(*) FROM filing_return_activity WHERE event_id = $1 AND counts_as_activity`,
		eventID); got != 1 {
		t.Fatalf("qualifying filing activity projection rows = %d, want 1", got)
	}

	clk.toDay("2028-01-04")
	activeRef := filingTaxpayer.Application.TaxpayerRef
	idleRef := idle.Application.TaxpayerRef
	if got := readJSONString(t, a.store,
		`SELECT status FROM taxpayer WHERE reference = $1`, activeRef); got != "active" {
		t.Fatalf("filing taxpayer status = %q, want active", got)
	}
	if got := readJSONString(t, a.store,
		`SELECT status FROM taxpayer WHERE reference = $1`, idleRef); got != "dormant" {
		t.Fatalf("idle taxpayer status = %q, want dormant", got)
	}
	if got := readJSONCount(t, a.store,
		`SELECT count(*) FROM history_record WHERE target = $1 AND action = 'taxpayer_dormant'`,
		activeRef); got != 0 {
		t.Fatalf("filing taxpayer dormancy history rows = %d, want 0", got)
	}
	if got := readJSONCount(t, a.store,
		`SELECT count(*) FROM history_record WHERE target = $1 AND action = 'taxpayer_dormant'`,
		idleRef); got != 1 {
		t.Fatalf("idle taxpayer dormancy history rows = %d, want 1", got)
	}
	a.finishDelivery(t)
}
