package e2e

import (
	"net/http"
	"testing"

	"github.com/mtjikuzu/civiclevy/internal/store/storetest"
)

// TestFilingBoundaryOnProductionBuild runs the same role and schema probe as
// the package boundary test, but against the database and credentials the
// production wiring gives the Filing and registry modules. It then drives one
// full production Filing path through those grants, so the boundary cannot be
// satisfied by disabling the feature.
func TestFilingBoundaryOnProductionBuild(t *testing.T) {
	t.Parallel()
	a := startAppWithSteppedDelivery(t, newTestDatabase(t, "filingboundary").url)

	// The running app must actually use the Filing schema store and role.
	if a.services == nil || a.services.FilingStore == nil || a.services.FilingStore != a.filingStore {
		t.Fatal("production wiring does not use the Filing schema store opened by the harness")
	}
	assertProductionStoreSession(t, a, "filing")
	assertProductionStoreSession(t, a, "registry")
	storetest.AssertRuntimeRoleBoundary(t, a.dbURL)

	// Positive control through the live production path: a new VAT
	// registration is delivered to Filing, derives its view and obligations,
	// the daily route runs, and the officer route reads comparisons.
	fx := registerAndApproveTaxpayer(t, a, registrationSetup{})
	vat := activateVAT(t, a, fx, "", "")
	a.dispatchPass(t)

	var viewState string
	var obligations int
	if err := a.filingStore.QueryRow(t.Context(),
		`SELECT (SELECT view_state FROM registration_view WHERE registration_reference = $1),
		        (SELECT count(*) FROM obligation WHERE registration_reference = $1)`,
		vat.Reference).Scan(&viewState, &obligations); err != nil {
		t.Fatalf("read Filing state through production grants: %v", err)
	}
	if viewState != "ready" || obligations == 0 {
		t.Fatalf("Filing production state = view %q, %d obligations; want ready with derived obligations", viewState, obligations)
	}

	due := journeyCall(t, a, "daily work", http.MethodPost, "/api/v1/due-work", testTokenService, "{}")
	journeyStatus(t, "daily work", due, http.StatusOK)
	comparisons := journeyCall(t, a, "list derivation comparisons", http.MethodGet,
		"/api/v1/filing-derivation-comparisons", testTokenCheckerA, "")
	journeyStatus(t, "list derivation comparisons", comparisons, http.StatusOK)
	a.finishDelivery(t)
}

func assertProductionStoreSession(t *testing.T, a *app, module string) {
	t.Helper()
	store, role := a.store, "civiclevy_runtime"
	if module == "filing" {
		store, role = a.filingStore, "civiclevy_filing_runtime"
	}
	var currentUser, currentSchema, path string
	if err := store.QueryRow(t.Context(),
		`SELECT current_user, current_schema(), current_setting('search_path')`,
	).Scan(&currentUser, &currentSchema, &path); err != nil {
		t.Fatalf("read %s production session: %v", module, err)
	}
	if currentUser != role || currentSchema != module || path != module+", core" {
		t.Fatalf("%s production session = %s/%s/%s, want %s/%s/%s",
			module, currentUser, currentSchema, path, role, module, module+", core")
	}
}
