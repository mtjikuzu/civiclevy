package registration

import (
	"net/http"
	"strings"
	"testing"
)

func TestE15fPartnershipCannotRequestIncomeWithOnePartner(t *testing.T) {
	t.Parallel()
	s := newTestServer(t)
	profile := validOrganisation()
	profile["legal_form"] = "partnership"
	partners := []OwnershipParty{
		{Role: "partner", FullName: "One", Identifier: "ONE", OwnershipPercent: "50"},
		{Role: "partner", FullName: "Two", Identifier: "TWO", OwnershipPercent: "50"},
	}
	profile["ownership"] = partners
	s.svc.simulations[ownershipProvider] = simulation{match: func(fields map[string]string) bool {
		return fields[fieldCompanyNumber] == profile["company_number"] && matchesDeclaration(fields[fieldOwnershipDigest], partners)
	}}
	choice := map[string]any{"type": "income_tax", "details": map[string]any{"category": "partnership", "partner_count": 1}}
	rec := s.request(t, tokenOwner, http.MethodPost, "/api/v1/parties/drafts", selectionDraftBody(t, "organisation", "full", profile, []any{choice}), "")
	assertStatus(t, rec, http.StatusUnprocessableEntity)
	if !strings.Contains(rec.Body.String(), "/selections/0/details/partner_count") || scalarInt(t, s.store, "SELECT count(*) FROM type_registration") != 0 {
		t.Fatal(rec.Body)
	}
	tin := e7bApproveOrganisation(t, s, profile).Taxpayer.TIN
	rejectDetails(t, s, tin, choice, "partner_count")
	choice["details"] = map[string]any{"category": "partnership", "partner_count": 2}
	createLaterTypeBatch(t, s, tokenOwner, tin, choice)
}

func rejectDetails(t *testing.T, s *testServer, tin string, choice map[string]any, field string) {
	t.Helper()
	rec := s.request(t, tokenOwner, http.MethodPost, laterTaxTypesPath(tin), requestTaxTypesBody(t, []any{choice}), "")
	assertStatus(t, rec, http.StatusUnprocessableEntity)
	if !strings.Contains(rec.Body.String(), "/selections/0/details/"+field) || scalarInt(t, s.store, "SELECT count(*) FROM type_registration WHERE state='pending'") != 0 {
		t.Fatal(rec.Body)
	}
}

func TestE15fPayrollRejectsOvercountAndStoresOneRecordAtTotal(t *testing.T) {
	t.Parallel()
	s := newTestServer(t)
	tin := approveBusiness(t, s, "000000981", "Jo", "Hill", "500000.00", []any{}).Taxpayer.TIN
	d := map[string]any{"permanent": 10, "temporary": 5, "total": 12, "pay_day": 31}
	choice := map[string]any{"type": "paye", "details": d}
	rejectDetails(t, s, tin, choice, "total")
	d["temporary"], d["total"] = 7, 17
	createLaterTypeBatch(t, s, tokenOwner, tin, choice)
	if scalarInt(t, s.store, "SELECT count(*) FROM type_registration_details WHERE details->>'total'='17'") != 1 {
		t.Fatal("expected one payroll record")
	}
}

func TestE15fPersonalActivationRefinesProfile(t *testing.T) {
	t.Parallel()
	s := newTestServer(t)
	choice := map[string]any{"type": "income_tax", "details": map[string]any{"category": "business", "income_sources": []string{"business", "rental"}}}
	app := approveBusiness(t, s, "000000982", "Jay", "Lane", "500000.00", []any{choice})
	if scalarInt(t, s.store, "SELECT count(*) FROM type_registration WHERE provisional AND NOT dormant AND NOT exempt") != 1 {
		t.Fatal("income flags")
	}
	ref := scalarString(t, s.store, "SELECT reference FROM type_registration WHERE state='pending'")
	rec := s.request(t, tokenCheckerA, http.MethodPost, typeActionPath(app.Taxpayer.TIN, ref, "approve"), approveBody(t, 1), "")
	assertStatus(t, rec, http.StatusOK)
	reg := decodeTypeRegistration(t, rec)
	if reg.Details == nil || len(reg.Details.IncomeSources) != 2 || reg.State != TypeRegistrationStateActive {
		t.Fatal(rec.Body)
	}
	profile, found, err := loadPartyProfile(t.Context(), s.store, app.Party, 2)
	if err != nil || !found || stringValue(profile.Subtype) != "sole_proprietor" {
		t.Fatalf("subtype %v, found %v: %v", profile.Subtype, found, err)
	}
}

func TestE15fCorporateFlagsSurviveRead(t *testing.T) {
	t.Parallel()
	for _, category := range []string{"dormant", "non_profit"} {
		t.Run(category, func(t *testing.T) {
			t.Parallel()
			s := newTestServer(t)
			tin := e7bApproveOrganisation(t, s, validOrganisation()).Taxpayer.TIN
			details := map[string]any{"category": category}
			if category == "non_profit" {
				details["exemption_evidence"] = "EX-123"
			}
			choice := map[string]any{"type": "income_tax", "details": details}
			batch := createLaterTypeBatch(t, s, tokenOwner, tin, choice)
			reg := loadTypeRegistrationByRef(t, s, tin, batch.Registrations[0].Reference)
			if reg.Details == nil || reg.Details.Category != category || reg.Exempt != (category == "non_profit") || reg.Dormant != (category == "dormant") {
				t.Fatal(reg)
			}
		})
	}
}
