package registration

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"github.com/mtjikuzu/civiclevy/internal/countrypack"
)

func TestE14dSupervisorTracesHighAssessmentToScoredRevision(t *testing.T) {
	t.Parallel()
	s := newTestServer(t)
	linked := approveNewProfile(t, s, "organisation", controlCompany(t, s, "00001234", "Amber Textiles", false))
	p := controlCompany(t, s, "00004321", "Quartz Mining", true)
	p["bank_reference"] = "BANK00001234"
	p["annual_turnover"] = "500000.00"
	d := e2cDraft(t, s, "full", p, []any{map[string]any{"type": "vat"}})
	verifiedTurnoverProof(t, s, d.Reference)
	key := s.svc.protectedKey.BlindIndex("ownership-person", "SHARED01")
	if _, err := s.store.Exec(t.Context(), "INSERT INTO risk_person_fact(person_key, liquidated_debtors) VALUES ($1,2)", key); err != nil {
		t.Fatal(err)
	}
	assertStatus(t, submitDraft(t, s, tokenOwner, d.Reference, 1, ""), http.StatusOK)
	path := "/api/v1/registrations/" + d.Reference + "/risk-assessments"
	for i, step := range []struct {
		actor, suffix string
		status        int
		reads         int64
	}{
		{tokenOwner, "", 403, 0}, {tokenCheckerA, "?format=html", 403, 0}, {tokenSupervisorB, "", 404, 0},
		{tokenSupervisor, "", 200, 1}, {tokenSupervisor, "?format=html", 200, 2},
	} {
		t.Log(step.actor, step.suffix)
		rec := s.request(t, step.actor, http.MethodGet, path+step.suffix, "", "")
		assertStatus(t, rec, step.status)
		body := rec.Body.String()
		r13aAssertNoText(t, body, key, "BANK00001234", "Amber Textiles", linked.Reference, "SHARED01")
		requireEqual(t, "protected reads", scalarInt(t, s.store, `SELECT count(*) FROM audit_record WHERE action='protected_read' AND target=$1 AND reason='risk_review'`, d.Reference), step.reads)
		requireEqual(t, "audited refusals", scalarInt(t, s.store, `SELECT count(*) FROM audit_record WHERE action='refusal' AND target='risk_assessment'`), int64(i+1)-step.reads)
		if step.status != 200 {
			r13aAssertNoText(t, body, "repeat_debtor_director", "HIGH")
			continue
		}
		requireEqual(t, "private response", rec.Header().Get("Cache-Control"), "no-store")
		for _, fact := range []string{d.Reference, "submission", "HIGH", countrypack.RuleRisk, s.svc.pack.Edition, "70", "40", "30"} {
			requireTrue(t, fact, strings.Contains(body, fact))
		}
		if step.suffix != "" {
			requireTrue(t, "review page", strings.HasPrefix(rec.Header().Get("Content-Type"), "text/html"))
			for _, label := range []string{"Revision 1", "Liquidated debtors linked to one director", "Shared bank reference"} {
				requireTrue(t, label, strings.Contains(body, label))
			}
			continue
		}
		var rows []struct {
			Revision      int `json:"application_revision"`
			Tier          string
			Total         int
			Stage         string
			Contributions []countrypack.Contribution
		}
		if err := json.Unmarshal(rec.Body.Bytes(), &rows); err != nil {
			t.Fatal(err)
		}
		requireEqual(t, "one score", len(rows), 1)
		requireEqual(t, "scored revision", rows[0].Revision, 1)
		requireEqual(t, "outcome", rows[0].Tier, "HIGH")
		requireEqual(t, "stage", rows[0].Stage, "submission")
		requireEqual(t, "total points", rows[0].Total, 70)
		requireEqual(t, "matched facts", len(rows[0].Contributions), 2)
		requireEqual(t, "bank", rows[0].Contributions[0], countrypack.Contribution{Factor: "shared_bank_reference", Value: 1, Weight: 30})
		requireEqual(t, "debtor links", rows[0].Contributions[1], countrypack.Contribution{Factor: "repeat_debtor_director", Value: 2, Weight: 40})
	}
	// Stored decision: one immutable score row for the scored revision, with the pack rule and both contributions.
	wantRows(t, "stored HIGH score", scalarInt(t, s.store, `SELECT count(*) FROM application_risk_score WHERE application = $1 AND application_revision = 1 AND stage = 'submission' AND tier = 'HIGH' AND total = 70 AND rule_id = $2 AND jsonb_array_length(contributions) = 2`, d.Reference, countrypack.RuleRisk), 1)
	if _, err := s.store.Exec(t.Context(), `UPDATE application_risk_score SET total = 0 WHERE application = $1`, d.Reference); err == nil {
		t.Fatal("stored decision was mutable")
	}
	wantRows(t, "stored score after mutation attempt", scalarInt(t, s.store, `SELECT count(*) FROM application_risk_score WHERE application = $1 AND total = 70`, d.Reference), 1)
}

func TestE14dSupersedingApprovalPreservesAmendmentSubmission(t *testing.T) {
	t.Parallel()
	s := newTestServer(t)
	p := validOrganisation()
	e2cApproveOrg(t, s, p, nil)
	key := s.svc.protectedKey.BlindIndex("ownership-person", "YOUNG01")
	if _, err := s.store.Exec(t.Context(), "INSERT INTO risk_person_fact(person_key,birth_date) VALUES ($1,$2)", key, fixedInstant.AddDate(-19, 0, 0)); err != nil {
		t.Fatal(err)
	}
	p["ownership"] = append(p["ownership"].([]map[string]any), map[string]any{"role": "director", "full_name": "Synthetic Controller", "identifier": "YOUNG01", "voting_percent": "30"})
	ref := e2gCompanyAmendment(t, s, p)
	var original string
	for _, step := range []struct {
		name  string
		count int
	}{{"submitted", 1}, {"approved after correction", 2}} {
		t.Log(step.name)
		if step.count == 2 {
			if _, err := s.store.Exec(t.Context(), "DELETE FROM risk_person_fact WHERE person_key=$1", key); err != nil {
				t.Fatal(err)
			}
			assertStatus(t, s.request(t, tokenCheckerA, http.MethodPost, approvePath(ref), reviewApproveBody(t, 1), ""), http.StatusOK)
		}
		rec := s.request(t, tokenSupervisor, http.MethodGet, "/api/v1/registrations/"+ref+"/risk-assessments", "", "")
		assertStatus(t, rec, http.StatusOK)
		var rows []json.RawMessage
		if err := json.Unmarshal(rec.Body.Bytes(), &rows); err != nil {
			t.Fatal(err)
		}
		requireEqual(t, "decision count", len(rows), step.count)
		if step.count == 1 {
			wantRows(t, "stored submission score", scalarInt(t, s.store, `SELECT count(*) FROM application_risk_score WHERE application = $1 AND stage = 'submission' AND total = 30`, ref), 1)
			original = string(rows[0])
			requireTrue(t, "original age and weight", strings.Contains(original, `"factor":"young_owner","value":19,"weight":30`))
			requireTrue(t, "submission points", strings.Contains(original, `"total":30`))
		} else {
			requireTrue(t, "approval score", strings.Contains(string(rows[0]), `"total":0`))
			requireEqual(t, "original decision", string(rows[1]), original)
			// Stored: the superseding approval row sits beside the untouched submission row.
			wantRows(t, "stored submission score", scalarInt(t, s.store, `SELECT count(*) FROM application_risk_score WHERE application = $1 AND stage = 'submission' AND total = 30 AND tier <> 'HIGH' AND contributions @> '[{"factor":"young_owner","value":19,"weight":30}]'`, ref), 1)
			wantRows(t, "stored approval score", scalarInt(t, s.store, `SELECT count(*) FROM application_risk_score WHERE application = $1 AND stage = 'approval' AND total = 0`, ref), 1)
		}
	}
}

func TestE14dReviewFactLabels(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct{ factor, label string }{
		{"shared_bank_reference", "Shared bank reference"},
		{"shared_physical_address", "Shared physical address"},
		{"repeat_debtor_director", "Liquidated debtors linked to one director"},
		{"disqualified_director", "Disqualified director"},
		{"high_risk_owner", "High-risk beneficial owner"},
		{"young_owner", "Youngest controlling owner (years)"},
		{"rapid_vat_entry", "VAT entry in a refund sector (days since incorporation)"},
		{"new_importer_expected_refund", "New importer expecting a refund"},
		{"possible_shell_company", "Possible shell company"},
		{"historic_factor", "historic_factor"},
	} {
		requireEqual(t, tc.factor, riskFactLabel(tc.factor), tc.label)
	}
}
