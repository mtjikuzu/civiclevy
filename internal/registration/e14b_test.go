package registration

import (
	"net/http"
	"testing"
)

func TestE14bVATSharedAccountAndRepeatDebtorDirectorScoreHigh(t *testing.T) {
	t.Parallel()
	s := newTestServer(t)
	approveNewProfile(t, s, "organisation", controlCompany(t, s, "00001234", "Amber Textiles", false))
	p := controlCompany(t, s, "00004321", "Quartz Mining", true)
	p["bank_reference"] = "BANK00001234"
	p["annual_turnover"] = "500000.00"
	d := e2cDraft(t, s, "organisation", "full", p, []any{map[string]any{"type": "vat"}})
	verifiedTurnoverProof(t, s, d.Reference)
	key := s.svc.protectedKey.BlindIndex("ownership-person", "SHARED01")
	if _, err := s.store.Exec(t.Context(), "INSERT INTO risk_person_fact(person_key, liquidated_debtors) VALUES ($1,2)", key); err != nil {
		t.Fatal(err)
	}
	for _, step := range []struct {
		name  string
		count int64
	}{{"draft", 0}, {"submitted", 1}} {
		t.Log(step.name)
		if step.count == 1 {
			rec := submitDraft(t, s, tokenOwner, d.Reference, 1, "")
			assertStatus(t, rec, http.StatusOK)
			r13aAssertNoText(t, rec.Body.String(), "repeat_debtor_director", key)
			assertLinkedSignal(t, s, d.Reference, riskSignalSharedBankType)
		}
		requireEqual(t, "assessment count", scalarInt(t, s.store,
			`SELECT count(*) FROM application_risk_score WHERE application=$1`, d.Reference), step.count)
		requireEqual(t, "HIGH before registration", scalarInt(t, s.store,
			`SELECT count(*) FROM application_risk_score
			 WHERE application=$1 AND application_revision=1 AND stage='submission'
			 AND tier='HIGH' AND total=70 AND jsonb_array_length(contributions)=2
			 AND contributions @> '[{"factor":"shared_bank_reference","weight":30},{"factor":"repeat_debtor_director","value":2,"weight":40}]'`, d.Reference), step.count)
	}
}

func TestE14bYoungControllerAmendmentPreservesPriorAssessment(t *testing.T) {
	t.Parallel()
	s := newTestServer(t)
	p := validOrganisation()
	app := e2cApproveOrg(t, s, p, nil)
	key := s.svc.protectedKey.BlindIndex("ownership-person", "YOUNG01")
	if _, err := s.store.Exec(t.Context(), "INSERT INTO risk_person_fact(person_key,birth_date) VALUES ($1,$2)", key, fixedInstant.AddDate(-19, 0, 0)); err != nil {
		t.Fatal(err)
	}
	for _, step := range []struct {
		name  string
		amend bool
	}{{"registered", false}, {"ownership submitted", true}} {
		t.Log(step.name)
		if step.amend {
			p["ownership"] = append(p["ownership"].([]map[string]any), map[string]any{"role": "director", "full_name": "Synthetic Controller", "identifier": "YOUNG01", "voting_percent": "30"})
			ref := e2gCompanyAmendment(t, s, p)
			requireEqual(t, "new assessment", scalarInt(t, s.store,
				`SELECT count(*) FROM application_risk_score
			 WHERE application=$1 AND application_revision=1 AND stage='submission' AND total=30
			 AND contributions @> '[{"factor":"young_owner","value":19}]'`, ref), 1)
		}
		requireEqual(t, "unchanged prior assessment", scalarInt(t, s.store,
			`SELECT count(*) FROM application_risk_score
			 WHERE application=$1 AND total=0 AND contributions='[]'`, app.Reference), 2)
	}
}
