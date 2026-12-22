package registration

import (
	"net/http"
	"strings"
	"testing"
)

func (f frequencyFixture) refusedProposal(t *testing.T, reason string) string {
	t.Helper()
	before := scalarInt(t, f.store, "SELECT count(*) FROM vat_frequency_change")
	rec := f.request(t, tokenOwner, http.MethodPost, frequencyPath, f.proposal, "")
	assertStatus(t, rec, 422)
	issues := decodeProblem(t, rec).Errors
	if len(issues) == 0 || issues[0].Pointer != "/frequency" || issues[0].Reason != reason || scalarInt(t, f.store, "SELECT count(*) FROM vat_frequency_change") != before {
		t.Fatalf("expected %s without a new case, got %s", reason, rec.Body)
	}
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
	if detail := f.refusedProposal(t, "frequency_interval"); !strings.Contains(detail, "2027-06-18") {
		t.Fatal(detail)
	}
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
	g := proposeFrequency(t, tokenOwner)
	rec = g.request(t, tokenOwner, http.MethodGet, g.path, "", "")
	assertStatus(t, rec, 200)
	if !strings.Contains(rec.Body.String(), `"warning":"more_frequent"`) {
		t.Fatal(rec.Body)
	}
}
