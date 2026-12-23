package registration

import (
	"encoding/json"
	"net/http"
	"testing"

	"github.com/mtjikuzu/civiclevy/internal/party"
)

const digitalPurpose = "digital_vat"

func digitalProfile(role string) map[string]any {
	p := validOrganisation()
	delete(p, "addresses")
	delete(p, "bank_reference")
	p["residence_status"] = "non_resident"
	p["residence_country"] = "AWAY"
	p["incorporation_country"] = "AWAY"
	details := map[string]any{"role": role, "service": "digital", "settlement_country": "AWAY", "settlement_bank_reference": "FOREIGN12345"}
	if role == "supplier" {
		details["home_tin"] = "TIN-12345"
	} else {
		p["lei"] = "TEST00SYNTHETICAAA22"
		details["service"] = "remote"
	}
	p[digitalPurpose] = details
	return p
}

func TestE13jOnlineSupplierHomeTINAndMarketplaceLEIWithoutDomesticDetails(t *testing.T) {
	t.Parallel()
	for _, role := range []string{"supplier", "deemed_marketplace"} {
		t.Run(role, func(t *testing.T) {
			t.Parallel()
			s := newTestServer(t)
			draft := createDraft(t, s, tokenOwner, "organisation", digitalPurpose, digitalProfile(role))
			assertDigitalComplete(t, s, draft.Reference)
			rec := submitDraft(t, s, tokenOwner, draft.Reference, 1, "")
			assertStatus(t, rec, http.StatusOK)
			app := decodeApp(t, rec)
			if app.Purpose != digitalPurpose || app.State != StateSubmitted {
				t.Fatalf("got %s %s", app.Purpose, app.State)
			}
			approval := s.request(t, tokenOwner, http.MethodPost, approvePath(draft.Reference), approveBody(t, 1), "")
			assertStatus(t, approval, http.StatusForbidden)
			// Stored outcome: submitted digital VAT application with the foreign settlement details and no
			// domestic address or bank in the stored revision, one submission history row and one outbox event.
			wantRows(t, "stored submitted digital application", scalarInt(t, s.store, `SELECT count(*) FROM party_application WHERE reference = $1 AND purpose = $2 AND state = 'submitted'`, draft.Reference, digitalPurpose), 1)
			wantRows(t, "domestic details stored", scalarInt(t, s.store, `SELECT count(*) FROM party_application_version WHERE application = $1 AND (profile ? 'addresses' OR profile ? 'bank_reference')`, draft.Reference), 0)
			wantRows(t, "foreign settlement stored", scalarInt(t, s.store, `SELECT count(*) FROM party_application_version WHERE application = $1 AND profile->'digital_vat'->>'settlement_bank_reference' = 'FOREIGN12345'`, draft.Reference), 1)
			wantRows(t, "submitted history", historyRows(t, s, draft.Reference, "application_submitted"), 1)
			wantRows(t, "submitted outbox", outboxRows(t, s, draft.Reference, "io.civiclevy.registry.application_submitted"), 1)
			wantRows(t, "owner approval refusal audit", auditRows(t, s, "registration-application", "refusal", "failed"), 1)
		})
	}
}

func TestE13jRequiredLocalRepresentativeDoesNotRequireDomesticBank(t *testing.T) {
	t.Parallel()
	s := newTestServer(t)
	s.pack.DigitalVATDomesticRequirements = []string{"fiscal_representative"}
	draft := createDraft(t, s, tokenOwner, "organisation", digitalPurpose, digitalProfile("supplier"))
	rec := submitDraft(t, s, tokenOwner, draft.Reference, 1, "")
	assertStatus(t, rec, http.StatusUnprocessableEntity)
	issues := decodeProblem(t, rec).Errors
	if len(issues) != 1 || issues[0].Pointer != "/profile/digital_vat/fiscal_representative_reference" || issues[0].Reason != "missing" {
		t.Fatalf("unexpected requirements %+v", issues)
	}
	// The refused submission is audited and leaves the draft unsubmitted: no history row, no event.
	wantRows(t, "validation refusal audit", auditRows(t, s, draft.Reference, "refusal", "failed"), 1)
	wantRows(t, "submitted history", historyRows(t, s, draft.Reference, "application_submitted"), 0)
	wantRows(t, "submitted outbox", outboxRows(t, s, draft.Reference, "io.civiclevy.registry.application_submitted"), 0)
	wantRows(t, "draft state", scalarInt(t, s.store, `SELECT count(*) FROM party_application WHERE reference = $1 AND state = 'draft'`, draft.Reference), 1)
}

func assertDigitalComplete(t *testing.T, s *testServer, reference string) {
	t.Helper()
	rec := s.request(t, tokenOwner, http.MethodGet, "/api/v1/parties/drafts/"+reference+"/completeness", "", "")
	assertStatus(t, rec, http.StatusOK)
	var result party.CompletenessResult
	if err := json.Unmarshal(rec.Body.Bytes(), &result); err != nil || !result.Complete {
		t.Fatalf("completeness: %+v, %v", result, err)
	}
}

func TestE13jOnlineOnly(t *testing.T) {
	t.Parallel()
	s := newTestServer(t)
	p := digitalProfile("supplier")
	rec := s.request(t, tokenMakerA, http.MethodPost, "/api/v1/parties/drafts", createBody(t, "organisation", digitalPurpose, p), "")
	assertStatus(t, rec, http.StatusUnprocessableEntity)
	draft := createDraft(t, s, tokenOwner, "organisation", digitalPurpose, p)
	assertStatus(t, submitDraft(t, s, tokenMakerA, draft.Reference, 1, ""), http.StatusNotFound)
	rec = s.request(t, tokenOwner, http.MethodPost, submitPath(draft.Reference), `{"revision":1,"walk_in":{}}`, "")
	assertStatus(t, rec, http.StatusUnprocessableEntity)
	if _, ok := findIssue(decodeProblem(t, rec).Errors, "/walk_in"); !ok {
		t.Fatal("walk-in not refused")
	}
}

func TestE13jMissingCorporateFactsIdentityAndSettlementBlockSubmission(t *testing.T) {
	t.Parallel()
	s := newTestServer(t)
	s.pack.DigitalVATDomesticRequirements = []string{"address", "bank"}
	p := digitalProfile("supplier")
	delete(p, digitalPurpose)
	delete(p, "company_number")
	draft := createDraft(t, s, tokenOwner, "organisation", digitalPurpose, p)
	rec := submitDraft(t, s, tokenOwner, draft.Reference, 1, "")
	assertStatus(t, rec, http.StatusUnprocessableEntity)
	issues := decodeProblem(t, rec).Errors
	for _, field := range []string{"company_number", "addresses", "bank_reference", "digital_vat/role", "digital_vat/service", "digital_vat/home_tin", "digital_vat/settlement_country", "digital_vat/settlement_bank_reference"} {
		if _, ok := findIssue(issues, "/profile/"+field); !ok {
			t.Errorf("missing %s: %+v", field, issues)
		}
	}
}
