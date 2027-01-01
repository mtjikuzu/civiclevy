package e2e

import (
	"testing"

	"github.com/mtjikuzu/civiclevy/internal/filing"
	"github.com/mtjikuzu/civiclevy/internal/store"
)

// TestFilingF2aDailyStagesThroughDueWork proves the production daily route
// runs Filing's claimed horizon and open stages: a month's move adds one
// obligation without touching the existing ones, opens the ended period, and
// a second run on the same statutory local day changes nothing.
func TestFilingF2aDailyStagesThroughDueWork(t *testing.T) {
	t.Parallel()
	a := startAppWithSteppedDelivery(t, newTestDatabase(t, "filingf2a").url)
	fx := registerAndApproveTaxpayer(t, a, registrationSetup{})
	vat := activateVAT(t, a, fx, "", "")
	a.dispatchPass(t)

	eventType := filing.EventType(filing.ActionObligationCreated)
	initial := readDailyCounts(t, a.filingStore, `SELECT (SELECT count(*) FROM obligation),
		(SELECT count(*) FROM obligation_history),
		(SELECT count(*) FROM filing.outbox WHERE event_type = $1)`, eventType)
	if initial.obligations != 12 || initial.history != 12 || initial.events != 12 {
		t.Fatalf("initial daily counts = %+v, want 12 obligations, history rows and events", initial)
	}

	c := newFilingClock(t, a)
	c.atLocal("2027-01-01", "03:30:00")
	if result := c.runDailyWork(); result.Date != "2027-01-01" {
		t.Fatalf("daily work date = %q, want 2027-01-01", result.Date)
	}
	after := readDailyCounts(t, a.filingStore, `SELECT
		(SELECT count(*) FROM obligation WHERE registration_reference = $2),
		(SELECT count(*) FROM obligation_history),
		(SELECT count(*) FROM filing.outbox WHERE event_type = $1)`,
		eventType, vat.Reference)
	if after.obligations != 13 || after.history != 14 || after.events != 13 {
		t.Fatalf("daily counts after run = %+v, want 13 obligations, 14 history rows and 13 events", after)
	}
	var state, periodStart string
	var revision int
	if err := a.filingStore.QueryRow(t.Context(),
		`SELECT state, revision, period_start FROM obligation
		 WHERE registration_reference = $1 ORDER BY period_start LIMIT 1`,
		vat.Reference).Scan(&state, &revision, &periodStart); err != nil {
		t.Fatalf("read opened obligation: %v", err)
	}
	if periodStart != "2026-12-15" || state != filing.ObligationOpen || revision != 2 {
		t.Fatalf("first obligation = %s %s rev %d, want 2026-12-15 open rev 2",
			periodStart, state, revision)
	}
	var newest string
	if err := a.filingStore.QueryRow(t.Context(),
		`SELECT period_start FROM obligation ORDER BY period_start DESC LIMIT 1`).Scan(&newest); err != nil {
		t.Fatalf("read extended obligation: %v", err)
	}
	if newest != "2027-12-01" {
		t.Fatalf("newest obligation period = %s, want 2027-12-01", newest)
	}

	before := readDailyCounts(t, a.filingStore, `SELECT (SELECT count(*) FROM obligation),
		(SELECT count(*) FROM obligation_history),
		(SELECT count(*) FROM filing.outbox WHERE event_type = $1)`, eventType)
	c.atLocal("2027-01-01", "14:00:00")
	c.runDailyWork()
	if got := readDailyCounts(t, a.filingStore, `SELECT (SELECT count(*) FROM obligation),
		(SELECT count(*) FROM obligation_history),
		(SELECT count(*) FROM filing.outbox WHERE event_type = $1)`, eventType); got != before {
		t.Fatalf("second run on same local day changed state: before=%+v after=%+v", before, got)
	}
	a.finishDelivery(t)
}

type dailyCounts struct {
	obligations, history, events int
}

func readDailyCounts(t *testing.T, st *store.Store, query string, args ...any) dailyCounts {
	t.Helper()
	var counts dailyCounts
	if err := st.QueryRow(t.Context(), query, args...).Scan(
		&counts.obligations, &counts.history, &counts.events); err != nil {
		t.Fatalf("read daily counts: %v", err)
	}
	return counts
}
