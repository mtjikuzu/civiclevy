package registration

import (
	"net/http"
	"strings"
	"testing"
)

func newFrequencyFixture(t *testing.T, current, requested, turnover string) frequencyFixture {
	t.Helper()
	return exceptionFixture(t, "vat", current, requested, turnover, "2026-07-01")
}

func (f frequencyFixture) refusedProposal(t *testing.T, reason string) string {
	t.Helper()
	before := scalarInt(t, f.store, "SELECT count(*) FROM vat_frequency_change")
	const proposals = `SELECT count(*) FROM history_record WHERE action='frequency_propose'`
	const events = `SELECT count(*) FROM domain_events_outbox WHERE event_type LIKE 'io.civiclevy.registry.frequency_%'`
	const refusals = `SELECT count(*) FROM history_record WHERE action='refusal' AND actor='principal-owner'`
	beforeProposals, beforeEvents, beforeRefusals := scalarInt(t, f.store, proposals), scalarInt(t, f.store, events), scalarInt(t, f.store, refusals)
	rec := f.request(t, tokenOwner, http.MethodPost, frequencyPath, f.proposal, "")
	assertStatus(t, rec, 422)
	issues := decodeProblem(t, rec).Errors
	if len(issues) == 0 || issues[0].Pointer != "/frequency" || issues[0].Reason != reason || scalarInt(t, f.store, "SELECT count(*) FROM vat_frequency_change") != before {
		t.Fatalf("expected %s without a new case, got %s", reason, rec.Body)
	}
	// The refusal is recorded once, and no proposal history or event exists.
	requireRows(t, f.testServer, "refusal history", beforeRefusals+1, refusals)
	requireRows(t, f.testServer, "proposal history", beforeProposals, proposals)
	requireRows(t, f.testServer, "frequency events", beforeEvents, events)
	return issues[0].Detail
}

func TestE10hSameQuarterlyFrequencyCreatesNoCase(t *testing.T) {
	t.Parallel()
	newFrequencyFixture(t, "quarterly", "quarterly", "500000.00").refusedProposal(t, "same_frequency")
}

func approvedMonthly(t *testing.T, days int) frequencyFixture {
	t.Helper()
	f := proposeFrequency(t, tokenOwner)
	f.act(t, tokenSupervisor, "recommend", 1, 200)
	f.act(t, commissionerToken, "approve", 2, 200)
	clk := f.svc.clock.(*mutableClock)
	clk.Set(clk.Now().AddDate(0, 0, days))
	f.proposal = strings.Replace(f.proposal, "monthly", "quarterly", 1)
	return f
}

func TestE10hAfter200DaysReturnsNextPermittedApprovalAnniversary(t *testing.T) {
	t.Parallel()
	f := approvedMonthly(t, 200)
	f.proposal = strings.Replace(f.proposal, "quarterly", "non_regular", 1)
	if detail := f.refusedProposal(t, "frequency_interval"); !strings.Contains(detail, "2027-06-18") {
		t.Fatal(detail)
	}
	clk := f.svc.clock.(*mutableClock)
	clk.Set(clk.Now().AddDate(0, 0, 165))
	assertStatus(t, f.request(t, tokenOwner, http.MethodPost, frequencyPath, f.proposal, ""), 200)
	// The refused attempt left only the earlier approved case. The accepted one
	// after the interval is a second, pending case.
	requireRows(t, f.testServer, "approved cases", 1, `SELECT count(*) FROM vat_frequency_change WHERE state='approved'`)
	requireRows(t, f.testServer, "pending cases", 1, `SELECT count(*) FROM vat_frequency_change WHERE state='pending' AND previous_frequency='monthly' AND frequency='non_regular'`)
}

func TestE10hMonthlyCannotRevertToQuarterlyEvenAfterInterval(t *testing.T) {
	t.Parallel()
	f := approvedMonthly(t, 365)
	f.refusedProposal(t, "frequency_reversion")
}

func TestE10hRequestedTurnoverBandAndDirection(t *testing.T) {
	t.Parallel()
	newFrequencyFixture(t, "monthly", "quarterly", "1000000.00").refusedProposal(t, "frequency_turnover")
	f := newFrequencyFixture(t, "monthly", "quarterly", "500000.00")
	rec := f.request(t, tokenOwner, http.MethodPost, frequencyPath, f.proposal, "")
	assertStatus(t, rec, 200)
	if !strings.Contains(rec.Body.String(), `"warning":"less_frequent"`) {
		t.Fatal(rec.Body)
	}
	requireRows(t, f.testServer, "stored warning", 1, `SELECT count(*) FROM vat_frequency_change WHERE state='pending' AND guard::text LIKE '%less_frequent%'`)
	g := proposeFrequency(t, tokenOwner)
	rec = g.request(t, tokenOwner, http.MethodGet, g.path, "", "")
	assertStatus(t, rec, 200)
	if !strings.Contains(rec.Body.String(), `"warning":"more_frequent"`) {
		t.Fatal(rec.Body)
	}
	requireRows(t, g.testServer, "stored warning", 1, `SELECT count(*) FROM vat_frequency_change WHERE state='pending' AND guard::text LIKE '%more_frequent%'`)
}

func TestE10hSeasonalReversionHasSpecificReasonEvenWithoutReverseRoute(t *testing.T) {
	t.Parallel()
	f := proposeException(t, tokenOwner, "paye", "non_regular", "2026-07-01")
	f.act(t, tokenSupervisor, "recommend", 1, 200)
	f.act(t, commissionerToken, "approve", 2, 200)
	clk := f.svc.clock.(*mutableClock)
	clk.Set(clk.Now().AddDate(1, 0, 0))
	f.proposal = strings.Replace(f.proposal, "non_regular", "monthly", 1)
	f.refusedProposal(t, "frequency_reversion")
}
