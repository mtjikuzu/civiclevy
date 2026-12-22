package registration

import (
	"net/http"
	"testing"

	"github.com/mtjikuzu/civiclevy/internal/outbox"
)

func mandatoryCompany(profile map[string]any) map[string]any {
	profile["subtype"] = "private_company"
	profile["legal_form"] = "private_company"
	profile["financial_year_end"] = "12-31"
	profile["employee_count"] = 3
	return profile
}

func TestE13vCompanyApprovalReplayActivatesTwoDistinctAccounts(t *testing.T) {
	t.Parallel()
	s := newTestServer(t)
	draft := createDraft(t, s, tokenOwner, "organisation", "full", mandatoryCompany(validOrganisation()))
	assertStatus(t, submitDraft(t, s, tokenOwner, draft.Reference, 1, ""), http.StatusOK)
	for range 2 {
		assertStatus(t, s.request(t, tokenCheckerA, http.MethodPost, approvePath(draft.Reference), reviewApproveBody(t, 1), "company-approval"), http.StatusOK)
	}
	if got := scalarString(t, s.store, "SELECT coalesce(string_agg(type || '=' || frequency, ',' ORDER BY type),'') FROM type_registration WHERE state='active'"); got != "income_tax=annual,paye=monthly" {
		t.Fatalf("active accounts = %q", got)
	}
	if scalarInt(t, s.store, "SELECT count(*) FROM type_registration") != 2 || e6aOutboxCount(t, s, outbox.ActionFilingRegistrationStart) != 2 ||
		scalarInt(t, s.store, "SELECT count(DISTINCT envelope->'data'->>'tax_type') FROM domain_events_outbox WHERE event_type=$1", outbox.EventType(outbox.ActionFilingRegistrationStart)) != 2 {
		t.Fatal("expected two accounts and two distinct Filing activations")
	}
}

func TestE13vDigitalSupplierOverridesCompanyMatrix(t *testing.T) {
	t.Parallel()
	s := newTestServer(t)
	draft := createDraft(t, s, tokenOwner, "organisation", digitalPurpose, mandatoryCompany(digitalProfile("supplier")))
	uploadProof(t, s, tokenOwner, draft.Reference, 1, "PROOF12345", samplePDF)
	assertStatus(t, submitDraft(t, s, tokenOwner, draft.Reference, 1, ""), http.StatusOK)
	rec := s.request(t, tokenCheckerA, http.MethodPost, approvePath(draft.Reference), approveBody(t, 1), "")
	assertStatus(t, rec, http.StatusOK)
	assertDigitalObligations(t, s, decodeApp(t, rec).Taxpayer.TIN)
	if e6aOutboxCount(t, s, outbox.ActionFilingRegistrationStart) != 1 {
		t.Fatal("expected one Filing activation")
	}
}

func TestE13vMandatoryOverlapPreservesDeclarationAndLeavesElectivePending(t *testing.T) {
	t.Parallel()
	s := newTestServer(t)
	startPolicy(t, s, "paye").StartAlignment = "first_of_month"
	e2cApproveOrg(t, s, mandatoryCompany(validOrganisation()), []any{
		map[string]any{"type": "income_tax", "requested_start": "2026-12-18", "details": map[string]any{"category": "ordinary"}},
		map[string]any{"type": "customs_excise"},
	})
	if got := scalarString(t, s.store, `SELECT string_agg(type || '=' || state, ',' ORDER BY type) FROM type_registration`); got != "customs_excise=pending,income_tax=active,paye=approved" {
		t.Fatal(got)
	}
	if scalarInt(t, s.store, `SELECT count(*) FROM type_registration WHERE mandatory AND provisional AND effective_start='2026-12-15'`) != 1 ||
		e6aOutboxCount(t, s, outbox.ActionFilingRegistrationStart) != 1 {
		t.Fatal("expected only provisional income on approval")
	}
	if got := r7cRunDueWork(t, s, "2027-01-01"); got.ActivatedCount != 1 {
		t.Fatal(got)
	}
	if got := r7cRunDueWork(t, s, "2027-01-01"); got.ActivatedCount != 0 {
		t.Fatal(got)
	}
	if e6aOutboxCount(t, s, outbox.ActionFilingRegistrationStart) != 2 {
		t.Fatal("missing scheduled PAYE start")
	}
}

func TestE13vAccreditationSuppressesMandatoryIncome(t *testing.T) {
	t.Parallel()
	s := newTestServer(t)
	for i, sub := range s.pack.Subtypes {
		if sub.Code == "mission" {
			s.pack.Subtypes[i].MandatoryTaxTypes = []string{"income_tax", "paye", "vat"}
		}
	}
	profile := e10aMissionProfile()
	profile["accreditation_valid_until"] = "2027-01-01"
	e7bApproveOrganisation(t, s, profile)
	if scalarInt(t, s.store, "SELECT count(*) FROM type_registration") != 0 {
		t.Fatal("exempt income, no employees and voluntary VAT should not create accounts")
	}
}
