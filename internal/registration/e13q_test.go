package registration

import (
	"encoding/json"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/mtjikuzu/civiclevy/internal/api"
	"github.com/mtjikuzu/civiclevy/internal/countrypack"
)

func TestE13qPayrollRequiresActiveOrSameBatchIncome(t *testing.T) {
	t.Parallel()
	s := newTestServer(t)
	for i, tax := range s.pack.Taxes.Types {
		if tax.Code == "paye" {
			s.pack.Taxes.Types[i].Prerequisites = []string{"income_tax"}
		}
	}
	app := approveBusiness(t, s, "000000971", "June", "Hill", "500000.00", []any{})
	tin := app.Taxpayer.TIN
	payroll := map[string]any{"type": "paye"}
	rec := s.request(t, tokenOwner, http.MethodPost, laterTaxTypesPath(tin), requestTaxTypesBody(t, []any{payroll}), "")
	assertStatus(t, rec, http.StatusUnprocessableEntity)
	if !strings.Contains(rec.Body.String(), `"reason":"prerequisite_missing"`) || scalarInt(t, s.store, "SELECT count(*) FROM type_registration") != 0 {
		t.Fatal(rec.Body)
	}
	activateTypes(t, s, tin, fixedInstant.Format(time.DateOnly), "paye", "income_tax")
}

func policyAccount(code string) countrypack.TaxType {
	return countrypack.TaxType{Code: code, Label: code, Eligibility: countrypack.GuardEconomicActivity, Prerequisites: []string{}, Companions: []string{}, IndependentMoves: []string{TypeStatusProposalSuspended, TypeStatusProposalReactivate, TypeStatusProposalClose}}
}

func TestE13qWithholdingCannotBeSuspended(t *testing.T) {
	t.Parallel()
	s := newTestServer(t)
	tax := policyAccount("withholding")
	tax.IndependentMoves = []string{TypeStatusProposalClose}
	s.pack.Taxes.Types = append(s.pack.Taxes.Types, tax)
	tin := approveBusiness(t, s, "000000972", "Jo", "Lane", "500000.00", []any{}).Taxpayer.TIN
	reg := activateTypes(t, s, tin, fixedInstant.Format(time.DateOnly), tax.Code)[tax.Code]
	const events = "SELECT count(*) FROM domain_events_outbox"
	before := scalarInt(t, s.store, events)
	rec := s.request(t, tokenOwner, http.MethodPost, typeStatusRequestsPath(tin, reg.Reference), proposeStatusBody(t, 1, TypeStatusProposalSuspended, "temporary suspension", nil), "")
	assertStatus(t, rec, http.StatusForbidden)
	_, err := s.svc.OpenSuspensionCase(t.Context(), e3bSupervisor, "direct-suspension", tin, reg.Reference, SuspensionCaseRequest{Reason: e3bStringPtr("temporary suspension")})
	if api.Status(err) != http.StatusForbidden {
		t.Fatalf("direct suspension: %v", err)
	}
	if scalarInt(t, s.store, events) != before || scalarInt(t, s.store, "SELECT count(*) FROM suspension_case") != 0 || scalarInt(t, s.store, "SELECT count(*) FROM type_registration_status_request") != 0 || scalarInt(t, s.store, "SELECT count(*) FROM registration_reservation") != 0 {
		t.Fatal("forbidden proposal created work")
	}
}

func TestE13qMissingPolicyBlocksReinstatementApproval(t *testing.T) {
	t.Parallel()
	s := newTestServer(t)
	clk := useMutableClock(t, s)
	tin := approveBusiness(t, s, "000000973", "Sue", "Lake", "500000.00", []any{}).Taxpayer.TIN
	reg := activateTypes(t, s, tin, fixedInstant.Format(time.DateOnly), "vat")["vat"]
	proposeAndApproveStatus(t, s, tin, reg.Reference, TypeStatusProposalSuspended, "temporary suspension", nil)
	clk.Set(fixedInstant.AddDate(0, 0, 2))
	rec := s.request(t, tokenMakerA, http.MethodPost, typeStatusRequestsPath(tin, reg.Reference), proposeStatusBody(t, 1, TypeStatusProposalReactivate, "cure", map[string]any{"supporting_reference": "CURE-01", "event_date": fixedInstant.AddDate(0, 0, 1).Format(time.DateOnly)}), "")
	assertStatus(t, rec, http.StatusOK)
	req := decodeTypeStatusRequest(t, rec)
	s.pack.Taxes.Types = slices.DeleteFunc(s.pack.Taxes.Types, func(tax countrypack.TaxType) bool { return tax.Code == reg.Type })
	approve := s.request(t, tokenCheckerA, http.MethodPost, typeStatusDecisionPath(tin, reg.Reference, req.Reference, "approve"), actionBody(t, 1, "verified"), "")
	assertStatus(t, approve, http.StatusForbidden)
	if got := loadTypeRegistrationByRef(t, s, tin, reg.Reference); got.State != TypeRegistrationStateSuspended {
		t.Fatal(got)
	}
}

func TestE13qTurnoverAmendmentAndClosurePreserveCarbon(t *testing.T) {
	t.Parallel()
	s := newTestServer(t)
	clk := useMutableClock(t, s)
	clk.Set(time.Date(2026, 6, 1, 0, 0, 0, 0, time.UTC))
	turnover := policyAccount("turnover")
	turnover.Provisional = true
	payroll, _ := s.pack.TaxDefinition("paye")
	turnover.FrequencyGuard = payroll.FrequencyGuard
	carbon := policyAccount("carbon")
	s.pack.Taxes.Types = append(s.pack.Taxes.Types, turnover, carbon)
	tin := approveBusiness(t, s, "000000974", "May", "Hill", "500000.00", []any{}).Taxpayer.TIN
	active := activateTypes(t, s, tin, "2026-06-01", turnover.Code, carbon.Code)
	reg := active[turnover.Code]
	if !reg.Provisional || active[carbon.Code].Provisional {
		t.Fatal(active)
	}
	clk.Set(time.Date(2026, 6, 18, 0, 0, 0, 0, time.UTC))
	body := mustJSON(t, map[string]any{"registration": reg.Reference, "expected_revision": reg.Revision, "frequency": "non_regular", "start": "2026-07-01"})
	rec := s.request(t, tokenOwner, http.MethodPost, frequencyPath, body, "")
	assertStatus(t, rec, http.StatusOK)
	var change frequencyChange
	if err := json.Unmarshal(rec.Body.Bytes(), &change); err != nil {
		t.Fatal(err)
	}
	f := frequencyFixture{testServer: s, reg: reg, path: frequencyPath + "/" + change.Reference, tin: tin}
	f.act(t, tokenSupervisor, "recommend", 1, 200)
	f.act(t, commissionerToken, "approve", 2, 200)
	clk.Set(time.Date(2026, 7, 2, 0, 0, 0, 0, time.UTC))
	if got := loadTypeRegistrationByRef(t, s, tin, reg.Reference); got.Frequency != "non_regular" {
		t.Fatal(got)
	}
	closed := proposeAndApproveStatus(t, s, tin, reg.Reference, TypeStatusProposalClose, "cessation", map[string]any{"supporting_reference": "CEASE-01", "event_date": "2026-07-02"})
	sibling := loadTypeRegistrationByRef(t, s, tin, active[carbon.Code].Reference)
	if closed.State != TypeRegistrationStateClosed || !closed.Provisional || sibling.Taxpayer != closed.Taxpayer || sibling.State != TypeRegistrationStateActive {
		t.Fatal(closed, sibling)
	}
}
