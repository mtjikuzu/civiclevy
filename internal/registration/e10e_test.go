package registration

import (
	"encoding/json"
	"net/http"
	"testing"
)

func TestE10eSeasonalRecommendationAwaitsSeparateCommissionerDecision(t *testing.T) {
	t.Parallel()
	f := proposeException(t, tokenOwner, "paye", "non_regular", "2026-06-01")
	f.act(t, tokenSupervisor, "recommend", 1, 200)
	f.act(t, "dual", "approve", 2, 403)
	rec := f.request(t, commissionerToken, http.MethodGet, frequencyPath, "", "")
	assertStatus(t, rec, 200)
	var cases []frequencyChange
	if err := json.Unmarshal(rec.Body.Bytes(), &cases); err != nil || len(cases) != 1 {
		t.Fatal(rec.Body)
	}
	c := cases[0]
	if c.Registration != f.reg.Reference || c.State != frequencyEscalated || c.Start != "2026-06-01" || c.Frequency != "non_regular" || c.Previous != "monthly" || c.Effective != "" {
		t.Fatal(rec.Body)
	}
	if scalarInt(t, f.store, "SELECT count(*) FROM filing_frequency_instruction") != 0 {
		t.Fatal("premature Filing instruction")
	}
}

func TestE10eJuneApprovalPreservesProposedStartAndAppliesInJuly(t *testing.T) {
	t.Parallel()
	f := proposeException(t, tokenMakerA, "paye", "non_regular", "2026-06-01")
	f.openPeriod(t, "2026-06")
	f.act(t, tokenSupervisor, "recommend", 1, 200)
	f.act(t, commissionerToken, "approve", 2, 200)
	rec := f.request(t, tokenMakerA, http.MethodGet, f.path, "", "")
	assertStatus(t, rec, 200)
	var c frequencyChange
	if err := json.Unmarshal(rec.Body.Bytes(), &c); err != nil || c.Start != "2026-06-01" || c.Effective != "2026-07-01" || c.State != frequencyApproved {
		t.Fatal(rec.Body)
	}
	if scalarString(t, f.store, "SELECT period FROM filing_schedule_projection WHERE registration=$1", f.reg.Reference) != "2026-06" {
		t.Fatal("June changed")
	}
	for day, want := range map[string]string{"2026-06-30": f.reg.Frequency, "2026-07-01": "non_regular"} {
		got := decodeTypeRegistrations(t, f.request(t, tokenOwner, http.MethodGet, laterTaxTypesPath(f.tin)+"?date="+day, "", ""))
		if len(got) != 1 || got[0].Frequency != want {
			t.Fatalf("%s schedule = %+v, want %s", day, got, want)
		}
	}
}
