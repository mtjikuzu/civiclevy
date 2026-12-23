package registration

import (
	"encoding/json"
	"net/http"
	"strings"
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
	// One case waits for the commissioner. The supervisor recommended it, the
	// refused approval left it undecided and the registration kept its frequency.
	requireRows(t, f.testServer, "escalated case", 1, `SELECT count(*) FROM vat_frequency_change WHERE reference=$1 AND state='commissioner_escalation' AND recommended_by='principal-supervisor-a' AND decided_by IS NULL AND frequency='non_regular' AND previous_frequency='monthly' AND proposed_start='2026-06-01'`, strings.TrimPrefix(f.path, frequencyPath+"/"))
	requireRows(t, f.testServer, "stored cases", 1, `SELECT count(*) FROM vat_frequency_change`)
	requireRows(t, f.testServer, "registration frequency", 1, `SELECT count(*) FROM type_registration WHERE reference=$1 AND frequency='monthly'`, f.reg.Reference)
	// Proposal is history only. Recommendation also publishes an event. The
	// approval has not happened, so it has neither.
	for action, want := range map[string][2]int64{"frequency_propose": {1, 0}, "frequency_recommend": {1, 1}, "frequency_approve": {0, 0}} {
		requireRows(t, f.testServer, action+" history", want[0], `SELECT count(*) FROM history_record WHERE action=$1 AND target=$2`, action, strings.TrimPrefix(f.path, frequencyPath+"/"))
		requireRows(t, f.testServer, action+" events", want[1], `SELECT count(*) FROM domain_events_outbox WHERE event_type='io.civiclevy.registry.'||$1 AND subject=$2`, action, strings.TrimPrefix(f.path, frequencyPath+"/"))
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
	// The commissioner's approval kept the proposed June start on the case and
	// stored one July instruction for Filing, with history and an event for it.
	ref := strings.TrimPrefix(f.path, frequencyPath+"/")
	requireRows(t, f.testServer, "approved case", 1, `SELECT count(*) FROM vat_frequency_change WHERE reference=$1 AND state='approved' AND decided_by='principal-commissioner' AND proposed_start='2026-06-01'`, ref)
	requireRows(t, f.testServer, "Filing instruction", 1, `SELECT count(*) FROM filing_frequency_instruction WHERE change_ref=$1 AND frequency='non_regular' AND effective_start='2026-07-01'`, ref)
	requireRows(t, f.testServer, "approval history", 1, `SELECT count(*) FROM history_record WHERE action='frequency_approve' AND target=$1 AND actor='principal-commissioner' AND next_state='approved'`, ref)
	requireRows(t, f.testServer, "approval events", 1, `SELECT count(*) FROM domain_events_outbox WHERE event_type='io.civiclevy.registry.frequency_approve' AND subject=$1`, ref)
}
