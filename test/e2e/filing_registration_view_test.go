package e2e

import (
	"testing"

	"github.com/mtjikuzu/civiclevy/internal/filing"
)

// TestFilingF1bRegistrationViewFromSnapshotThroughWiring proves the first
// F1b done criterion on the production build: a newly activated monthly VAT
// registration delivered through the dispatcher reads the registry snapshot
// through the wired port and stores Filing's own ready view with its dated
// facts.
func TestFilingF1bRegistrationViewFromSnapshotThroughWiring(t *testing.T) {
	t.Parallel()
	a := startAppWithSteppedDelivery(t, newTestDatabase(t, "filingf1b").url)
	fx := registerAndApproveTaxpayer(t, a, registrationSetup{})
	vat := activateVAT(t, a, fx, "", "")
	a.dispatchPass(t)

	var (
		taxpayer, tin, taxType, office, segment, owner string
		parentState, state, frequency, yearEnd         string
		effectiveStart                                 string
		dormant, exempt                                bool
		detailsVersion, sourceRevision                 int
		viewState                                      string
	)
	err := a.filingStore.QueryRow(t.Context(),
		`SELECT taxpayer_reference, tin, tax_type, office, segment, owner_principal,
		        parent_state, state, frequency, fiscal_year_end, effective_start,
		        dormant, exempt, details_version, source_revision, view_state
		 FROM registration_view WHERE registration_reference = $1`, vat.Reference).
		Scan(&taxpayer, &tin, &taxType, &office, &segment, &owner,
			&parentState, &state, &frequency, &yearEnd, &effectiveStart,
			&dormant, &exempt, &detailsVersion, &sourceRevision, &viewState)
	if err != nil {
		t.Fatalf("read Filing registration view: %v", err)
	}
	today := a.clock.Now().UTC().Format("2006-01-02")
	if viewState != filing.ViewReady || taxType != "vat" || office != "A" ||
		segment == "" || owner != "principal-applicant-1" || taxpayer == "" ||
		tin != fx.TIN || parentState != "active" || state != "active" ||
		frequency != "monthly" || yearEnd != "12-31" ||
		effectiveStart != today || dormant || exempt ||
		detailsVersion < 1 || sourceRevision < 1 {
		t.Fatalf("ready registration view = taxpayer %q tin %q tax %q office %q segment %q owner %q parent %q state %q frequency %q year end %q start %q dormant %v exempt %v details %d source %d state %q",
			taxpayer, tin, taxType, office, segment, owner, parentState, state,
			frequency, yearEnd, effectiveStart, dormant, exempt,
			detailsVersion, sourceRevision, viewState)
	}
	var inboxRows int
	if err := a.filingStore.QueryRow(t.Context(), `SELECT count(*) FROM inbox_event`).Scan(&inboxRows); err != nil {
		t.Fatalf("count Filing inbox rows: %v", err)
	}
	if inboxRows != 2 {
		t.Fatalf("Filing inbox rows = %d, want the activation and segmentation deliveries", inboxRows)
	}
	var facts, assignmentFacts int
	if err := a.filingStore.QueryRow(t.Context(),
		`SELECT count(*), count(*) FILTER (WHERE kind = 'assignment')
		 FROM registration_view_fact WHERE registration_reference = $1`, vat.Reference).
		Scan(&facts, &assignmentFacts); err != nil {
		t.Fatalf("count Filing view facts: %v", err)
	}
	if facts != 5 || assignmentFacts != 1 {
		t.Fatalf("Filing view facts = %d (%d assignment), want 5 with one assignment", facts, assignmentFacts)
	}
}
