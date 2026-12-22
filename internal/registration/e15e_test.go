package registration

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/mtjikuzu/civiclevy/internal/countrypack"
)

const bankLetter = "BANKLETTER"

func evidenceAction(t *testing.T, s *testServer, id, ref, action, reason string, status int) string {
	t.Helper()
	body := mustJSON(t, map[string]any{"revision": 1, "version": 1, "action": action, "reason": reason})
	rec := s.request(t, tokenCheckerA, http.MethodPost, draftBase+id+"/evidence/"+ref, body, "")
	assertStatus(t, rec, status)
	return rec.Body.String()
}

func TestE15eVerifiedBankLetterReplacementResetsReview(t *testing.T) {
	t.Parallel()
	s := newTestServer(t)
	setCompanyCatalogue(s)
	s.pack.Evidence.Catalogues[0].Entries = []countrypack.EvidenceRule{companyRule(bankLetter)}
	id := createDraft(t, s, tokenOwner, "organisation", "full", validOrganisation()).Reference
	uploadProof(t, s, tokenOwner, id, 1, bankLetter, samplePDF)
	evidenceAction(t, s, id, bankLetter, "verify", "", 200)
	path := draftBase + id + "/evidence"
	body := strings.Replace(evidenceBody(t, 1, bankLetter, samplePDF+"2"), "{", `{"replaces":1,`, 1)
	rec := s.request(t, tokenOwner, http.MethodPost, path, body, "")
	assertStatus(t, rec, 201)
	if !strings.Contains(rec.Body.String(), `"review_state":"attached"`) || scalarInt(t, s.store, "SELECT count(*) FROM application_evidence WHERE review_state='superseded' AND version=1") != 1 {
		t.Fatal(rec.Body)
	}
	assertStatus(t, s.request(t, tokenOwner, http.MethodPost, path, body, ""), 409)
	evidenceAction(t, s, id, bankLetter, "verify", "", 409)
	if readChecklist(t, s, id).Completeness != "pending_review" {
		t.Fatal("replacement needs fresh review")
	}
}

func TestE15eApprovalRequiresBothMandatoryReviews(t *testing.T) {
	t.Parallel()
	s := newTestServer(t)
	setCompanyCatalogue(s)
	s.pack.Evidence.Catalogues[0].Entries[1] = companyRule(bankLetter)
	id := createDraft(t, s, tokenOwner, "organisation", "full", validOrganisation()).Reference
	for _, ref := range []string{bankLetter, "INCORPORATION"} {
		uploadProof(t, s, tokenOwner, id, 1, ref, samplePDF)
	}
	assertStatus(t, submitDraft(t, s, tokenOwner, id, 1, ""), 200)
	evidenceAction(t, s, id, bankLetter, "verify", "", 200)
	evidenceAction(t, s, id, "INCORPORATION", "receipt", "", 200)
	approve := func(status int) {
		t.Helper()
		assertStatus(t, s.request(t, tokenCheckerA, http.MethodPost, approvePath(id), reviewApproveBody(t, 1), ""), status)
	}
	s.pack.Evidence.Catalogues[0].Entries = nil
	approve(422)
	evidenceAction(t, s, id, "INCORPORATION", "verify", "", 200)
	if readChecklist(t, s, id).Completeness != "complete" {
		t.Fatal("expected completed review")
	}
	approve(200)
}

func TestE15eDeleteRefusedAndExpiredDownloadAudited(t *testing.T) {
	t.Parallel()
	c := &mutableClock{at: fixedInstant}
	p, err := countrypack.Default(c)
	if err != nil {
		t.Fatal(err)
	}
	s := newTestServerAt(t, p, c)
	id := createDraft(t, s, tokenOwner, "organisation", "full", validOrganisation()).Reference
	uploadProof(t, s, tokenOwner, id, 1, bankLetter, samplePDF)
	path := draftBase + id + "/evidence/" + bankLetter
	for _, role := range []string{tokenOwner, tokenMakerA, tokenCheckerA, tokenAuditorA} {
		assertStatus(t, s.request(t, role, http.MethodDelete, path, "", ""), 405)
	}
	if _, err := s.store.Exec(t.Context(), "DELETE FROM application_evidence"); err == nil {
		t.Fatal("physical delete allowed")
	}
	var link struct {
		URL     string
		Expires time.Time `json:"expires_at"`
	}
	if err := json.Unmarshal([]byte(evidenceAction(t, s, id, bankLetter, "link", "", 200)), &link); err != nil {
		t.Fatal(err)
	}
	if !link.Expires.Equal(fixedInstant.Add(time.Duration(p.Evidence.LinkMinutes) * time.Minute)) {
		t.Fatal("wrong link lifetime")
	}
	for _, token := range []string{tokenMakerA, tokenCheckerA} {
		assertStatus(t, s.request(t, token, http.MethodGet, path+"?link=invalid!", "", ""), 403)
	}
	assertStatus(t, s.request(t, tokenMakerA, http.MethodGet, link.URL, "", ""), 403)
	assertStatus(t, s.request(t, tokenMakerB, http.MethodGet, link.URL, "", ""), 404)
	assertStatus(t, s.request(t, tokenOwner, http.MethodGet, link.URL, "", ""), 403)
	rec := s.request(t, tokenCheckerA, http.MethodGet, link.URL, "", "")
	assertStatus(t, rec, 200)
	if rec.Body.String() != samplePDF {
		t.Fatal("wrong bytes")
	}
	c.Set(link.Expires)
	assertStatus(t, s.request(t, tokenCheckerA, http.MethodGet, link.URL, "", ""), 403)
	if scalarInt(t, s.store, "SELECT count(*) FROM audit_record WHERE reason='evidence_link_expired'") != 1 {
		t.Fatal("missing expiry audit")
	}
}

func TestE15eRejectionOutranksMissingAndPending(t *testing.T) {
	t.Parallel()
	s := newTestServer(t)
	setCompanyCatalogue(s)
	id := createDraft(t, s, tokenOwner, "organisation", "full", validOrganisation()).Reference
	uploadProof(t, s, tokenOwner, id, 1, bankLetter, samplePDF)
	if readChecklist(t, s, id).Completeness != "missing_mandatory" {
		t.Fatal("missing before pending")
	}
	evidenceAction(t, s, id, bankLetter, "reject", " ", 422)
	evidenceAction(t, s, id, bankLetter, "reject", "illegible", 200)
	if readChecklist(t, s, id).Completeness != "rejected" {
		t.Fatal("rejection must rank first")
	}
}
