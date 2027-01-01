package e2e

import (
	"testing"
	"time"

	"github.com/mtjikuzu/civiclevy/internal/filing"
)

// TestFilingF1dObligationsFromVATRegistrationThroughWiring proves F1d on the
// production build: the activation event delivered through the dispatcher
// creates the registration's view and its monthly obligations through the
// pack horizon in one transaction, with history and outbox events.
func TestFilingF1dObligationsFromVATRegistrationThroughWiring(t *testing.T) {
	t.Parallel()
	a := startAppWithSteppedDelivery(t, newTestDatabase(t, "filingf1d").url)
	fx := registerAndApproveTaxpayer(t, a, registrationSetup{})
	vat := activateVAT(t, a, fx, "", "")
	a.dispatchPass(t)

	var count int
	if err := a.filingStore.QueryRow(t.Context(),
		`SELECT count(*) FROM obligation WHERE registration_reference = $1`, vat.Reference).
		Scan(&count); err != nil {
		t.Fatalf("count Filing obligations: %v", err)
	}
	if count != 12 {
		t.Fatalf("Filing obligations = %d, want the 12 monthly periods through the pack horizon", count)
	}

	var reference, returnType, periodStart, periodEnd, opensOn, statutory, effective, state string
	var revision int
	if err := a.filingStore.QueryRow(t.Context(),
		`SELECT reference, return_type, period_start, period_end, opens_on,
		        statutory_due_date, effective_due_date, state, revision
		 FROM obligation WHERE registration_reference = $1 ORDER BY period_start LIMIT 1`,
		vat.Reference).Scan(&reference, &returnType, &periodStart, &periodEnd,
		&opensOn, &statutory, &effective, &state, &revision); err != nil {
		t.Fatalf("read first Filing obligation: %v", err)
	}
	today := a.clock.Now().In(time.UTC).Format(time.DateOnly)
	if returnType != "vat_monthly" || periodStart != today || periodEnd != "2027-01-01" ||
		opensOn != "2027-01-01" || statutory != "2027-01-20" || effective != "2027-01-20" ||
		state != filing.ObligationScheduled || revision != 1 ||
		reference != filing.ObligationReference(vat.Reference, "vat_monthly", today) {
		t.Fatalf("first obligation = %s/%s %s..%s opens %s due %s/%s %s rev %d",
			reference, returnType, periodStart, periodEnd, opensOn, statutory, effective, state, revision)
	}

	var history, events int
	if err := a.filingStore.QueryRow(t.Context(),
		`SELECT (SELECT count(*) FROM obligation_history h
		         JOIN obligation o ON o.reference = h.obligation
		         WHERE o.registration_reference = $1),
		        (SELECT count(*) FROM filing.outbox WHERE event_type = $2)`,
		vat.Reference, filing.EventType(filing.ActionObligationCreated)).
		Scan(&history, &events); err != nil {
		t.Fatalf("count obligation history and events: %v", err)
	}
	if history != 12 || events != 12 {
		t.Fatalf("obligation history=%d outbox events=%d, want 12 each", history, events)
	}
	a.finishDelivery(t)
}
