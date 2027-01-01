package e2e

import (
	"testing"

	"github.com/mtjikuzu/civiclevy/internal/filing"
	"github.com/mtjikuzu/civiclevy/internal/store"
)

// TestFilingF2bOverdueStageThroughDueWork proves the production daily route
// runs Filing's claimed overdue stage: the December obligation stays open on
// its due date, becomes overdue on the next statutory local day with one
// history row and one obligation_overdue event, and a repeat run changes
// nothing.
func TestFilingF2bOverdueStageThroughDueWork(t *testing.T) {
	t.Parallel()
	a := startAppWithSteppedDelivery(t, newTestDatabase(t, "filingf2b").url)
	fx := registerAndApproveTaxpayer(t, a, registrationSetup{})
	vat := activateVAT(t, a, fx, "", "")
	a.dispatchPass(t)

	c := newFilingClock(t, a)
	c.toDay("2027-01-01")
	c.toDay("2027-01-20")
	assertF2bE2EState(t, a.filingStore, vat.Reference, filing.ObligationOpen, 2)

	c.toDay("2027-01-21")
	assertF2bE2EState(t, a.filingStore, vat.Reference, filing.ObligationOverdue, 3)
	before := readF2bE2ECounts(t, a.filingStore, vat.Reference)
	if before.obligations != 13 || before.history != 15 || before.events != 1 {
		t.Fatalf("after overdue = %+v, want 13 obligations, 15 history rows and one overdue event", before)
	}
	c.assertRunIsQuiet()
	if after := readF2bE2ECounts(t, a.filingStore, vat.Reference); after != before {
		t.Fatalf("repeat daily work on same local day changed state: before=%+v after=%+v", before, after)
	}
	a.finishDelivery(t)
}

func assertF2bE2EState(t *testing.T, st *store.Store, ref, wantState string, wantRevision int) {
	t.Helper()
	var state string
	var revision int
	if err := st.QueryRow(t.Context(),
		`SELECT state, revision FROM obligation
		 WHERE registration_reference = $1 ORDER BY period_start LIMIT 1`, ref).
		Scan(&state, &revision); err != nil {
		t.Fatalf("read first obligation: %v", err)
	}
	if state != wantState || revision != wantRevision {
		t.Fatalf("first obligation = %s rev %d, want %s rev %d", state, revision, wantState, wantRevision)
	}
}

type f2bE2ECounts struct {
	obligations, history, events int
}

func readF2bE2ECounts(t *testing.T, st *store.Store, ref string) f2bE2ECounts {
	t.Helper()
	var counts f2bE2ECounts
	if err := st.QueryRow(t.Context(),
		`SELECT (SELECT count(*) FROM obligation WHERE registration_reference = $1),
		        (SELECT count(*) FROM obligation_history h
		         JOIN obligation o ON o.reference = h.obligation
		         WHERE o.registration_reference = $1),
		        (SELECT count(*) FROM filing.outbox WHERE event_type = $2 AND subject = $1)`,
		ref, filing.EventType(filing.ActionObligationOverdue)).Scan(
		&counts.obligations, &counts.history, &counts.events); err != nil {
		t.Fatalf("read overdue counts: %v", err)
	}
	return counts
}
