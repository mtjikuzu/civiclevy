package registration

import (
	"errors"
	"net/http"
	"strings"
	"testing"

	"github.com/mtjikuzu/civiclevy/internal/domain"
)

const dossierURL = "/api/v1/taxpayers/"

func TestE14lRegionalOfficerDeniedLargeDossierReadAndWrite(t *testing.T) {
	t.Parallel()
	s := newTestServer(t)
	app := approveIndividual(t, s)
	if _, err := s.store.Exec(t.Context(), "UPDATE party SET service_group='large' WHERE reference=$1", app.Party); err != nil {
		t.Fatal(err)
	}
	before := scalarInt(t, s.store, "SELECT count(*) FROM audit_record WHERE actor='principal-maker-a' AND action='refusal'")
	read := s.request(t, tokenMakerA, http.MethodGet, dossierURL+app.Taxpayer.TIN, "", "")
	body := mustJSON(t, map[string]any{"kind": "individual", "purpose": "profile_amendment", "subject_party": app.Party, "profile": validIndividual()})
	write := s.request(t, tokenMakerA, http.MethodPost, "/api/v1/parties/drafts", body, "")
	assertStatus(t, read, http.StatusNotFound)
	assertStatus(t, write, http.StatusNotFound)
	if got := scalarInt(t, s.store, "SELECT count(*) FROM audit_record WHERE actor='principal-maker-a' AND action='refusal'"); got != before+2 {
		t.Fatalf("refusals added = %d", got-before)
	}
}

func TestE14lCompletedTransferRemovesFormerOfficeSearchAndDetail(t *testing.T) {
	t.Parallel()
	fx, c := e5cFixture(t)
	assertStatus(t, fx.s.request(t, tokenSupervisorB, http.MethodPost, e5cAcceptPath(c.Reference), "", ""), http.StatusOK)
	for _, path := range []string{dossierURL + fx.tin, "/api/v1/registrations/" + fx.app.Reference} {
		assertStatus(t, fx.s.request(t, tokenCheckerA, http.MethodGet, path, "", ""), http.StatusNotFound)
	}
	assertStatus(t, fx.s.request(t, tokenCheckerB, http.MethodGet, dossierURL+fx.tin, "", ""), http.StatusOK)
}

func TestE14lStaffApplicationListMasksEveryIdentity(t *testing.T) {
	t.Parallel()
	s := newTestServer(t)
	for i, number := range []string{"123456789", "987656789"} {
		d := createDraft(t, s, []string{tokenOwner, tokenOther}[i], "individual", "full", individualWith(number, "Ada", "Lovelace"))
		assertStatus(t, submitDraft(t, s, []string{tokenOwner, tokenOther}[i], d.Reference, 1, ""), http.StatusOK)
	}
	rec := s.request(t, tokenCheckerA, http.MethodGet, "/api/v1/registrations/review-queue", "", "")
	assertStatus(t, rec, http.StatusOK)
	raw := rec.Body.String()
	if strings.Count(raw, "*****6789") < 2 || strings.Contains(raw, "123456789") || strings.Contains(raw, "987656789") {
		t.Fatal("expected masked identities only")
	}
}

func TestE14lSupervisorRevealsOneBankReferenceWithPurpose(t *testing.T) {
	t.Parallel()
	s := newTestServer(t)
	app := approveIndividual(t, s)
	path := dossierURL + app.Taxpayer.TIN
	rec := s.request(t, tokenSupervisor, http.MethodPost, path+"/reveal", `{"field":"bank_reference","purpose":"verify_refund"}`, "")
	assertStatus(t, rec, http.StatusOK)
	if strings.TrimSpace(rec.Body.String()) != `{"value":"BANKREF12345"}` {
		t.Fatal("expected just the requested value")
	}
	if got := scalarInt(t, s.store, "SELECT count(*) FROM audit_record WHERE actor='principal-supervisor-a' AND action='protected_read' AND purpose='verify_refund'"); got != 1 {
		t.Fatalf("protected reads = %d", got)
	}
	rec = s.request(t, tokenCheckerA, http.MethodGet, path, "", "")
	assertStatus(t, rec, http.StatusOK)
	for _, value := range []string{"BANKREF12345", "Lovelace", "ada@example.test", "+12345678", "000000001"} {
		if strings.Contains(rec.Body.String(), value) {
			t.Fatal("unmasked detail")
		}
	}
}

func TestE14lRevealsCheckPurposeRoleAndFieldOnEachRequest(t *testing.T) {
	t.Parallel()
	s := newTestServer(t)
	app := approveIndividual(t, s)
	path := dossierURL + app.Taxpayer.TIN + "/reveal"
	for _, tc := range []struct {
		token, field, purpose, key string
		status                     int
	}{
		{tokenSupervisor, "bank_reference", "   ", "", http.StatusNotFound},
		{tokenSupervisor, "unknown", "review", "", http.StatusNotFound},
		{tokenSupervisorB, "bank_reference", "review", "", http.StatusNotFound},
		{tokenCheckerA, "bank_reference", "review", "", http.StatusNotFound},
		{tokenSupervisor, "bank_reference", "review", "replay", http.StatusConflict},
	} {
		body := mustJSON(t, map[string]string{"field": tc.field, "purpose": tc.purpose})
		rec := s.request(t, tc.token, http.MethodPost, path, body, tc.key)
		assertStatus(t, rec, tc.status)
		if strings.Contains(rec.Body.String(), "BANKREF12345") {
			t.Fatal("denial leaked a protected value")
		}
	}
	for field, want := range map[string]string{"phone": "+12345678", "email": "ada@example.test", "identity": "000000001", "name": "Ada Lovelace"} {
		body := mustJSON(t, map[string]string{"field": field, "purpose": "review"})
		rec := s.request(t, tokenSupervisor, http.MethodPost, path, body, "")
		assertStatus(t, rec, http.StatusOK)
		if rec.Header().Get("Cache-Control") != "no-store" || strings.TrimSpace(rec.Body.String()) != mustJSON(t, map[string]string{"value": want}) {
			t.Errorf("unexpected %s response", field)
		}
	}
}

func TestE14lAssignmentRequiresBothDistrictAndSegment(t *testing.T) {
	t.Parallel()
	s := newTestServer(t)
	app := approveIndividual(t, s)
	actor := testPrincipal(t, tokenCheckerA)
	actor.Districts = []string{"DIST-B"}
	actor.Segments = []string{"small"}
	_, err := s.svc.LookupByTIN(t.Context(), actor, "district-denied", app.Taxpayer.TIN)
	if !errors.Is(err, domain.ErrNotFound) {
		t.Fatalf("district mismatch: %v", err)
	}
	actor.Districts = []string{"DIST-A"}
	actor.Segments = []string{"large"}
	_, err = s.svc.Get(t.Context(), actor, "segment-denied", app.Reference)
	if !errors.Is(err, domain.ErrNotFound) {
		t.Fatalf("segment mismatch: %v", err)
	}
	actor.Segments = []string{"small"}
	view, err := s.svc.LookupByTIN(t.Context(), actor, "allowed", app.Taxpayer.TIN)
	if err != nil || view.DisplayName != "Ada L." || *view.Profile.Contact.Email != "a***@example.test" || *view.Profile.Contact.Phone != "*****5678" {
		t.Fatalf("scoped masked read: %v", err)
	}
}
