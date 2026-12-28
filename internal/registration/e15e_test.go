package registration

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/testpack"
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
	// Stored outcome: both versions exist (nothing deleted), the old one superseded and the new one attached
	// with no reviewer; the upload, replacement and one verification are in history, and both stale retries
	// are audited against the draft.
	wantRows(t, "evidence versions", scalarInt(t, s.store, `SELECT count(*) FROM application_evidence WHERE application = $1 AND reference = $2`, id, bankLetter), 2)
	wantRows(t, "superseded v1", scalarInt(t, s.store, `SELECT count(*) FROM application_evidence WHERE application = $1 AND version = 1 AND review_state = 'superseded'`, id), 1)
	wantRows(t, "attached v2", scalarInt(t, s.store, `SELECT count(*) FROM application_evidence WHERE application = $1 AND version = 2 AND review_state = 'attached' AND reviewed_by IS NULL`, id), 1)
	wantRows(t, "upload history", historyRows(t, s, id, "evidence_uploaded"), 2)
	wantRows(t, "verify history", historyRows(t, s, id, "evidence_verify"), 1)
	wantRows(t, "stale retry audits", auditRows(t, s, id, "refusal", "failed"), 2)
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
	wantRows(t, "blocked approval audit", auditRows(t, s, id, "refusal", "failed"), 1)
	wantRows(t, "approved history before approval", historyRows(t, s, id, "application_approved"), 0)
	approve(200)
	// Stored outcome: both mandatory items verified by the reviewer, the paper receipt recorded, and approval in history.
	wantRows(t, "verified items", scalarInt(t, s.store, `SELECT count(*) FROM application_evidence WHERE application = $1 AND review_state = 'verified' AND reviewed_by = 'principal-checker-a'`, id), 2)
	wantRows(t, "paper receipt", scalarInt(t, s.store, `SELECT count(*) FROM application_evidence WHERE application = $1 AND reference = 'INCORPORATION' AND paper_received_at IS NOT NULL`, id), 1)
	wantRows(t, "verify history", historyRows(t, s, id, "evidence_verify"), 2)
	wantRows(t, "receipt history", historyRows(t, s, id, "evidence_receipt"), 1)
	wantRows(t, "approved history", historyRows(t, s, id, "application_approved"), 1)
}

func TestE15eDeleteRefusedAndExpiredDownloadAudited(t *testing.T) {
	t.Parallel()
	c := &mutableClock{at: fixedInstant}
	p, err := testpack.Default(c)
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
	// Durable trail: the item is still stored and readable, the link issue and the one good download are
	// audited as reads, and every denial (four deletes refused earlier return 405 and write nothing; five
	// bad or foreign link uses) is audited with its actor.
	wantRows(t, "stored item", scalarInt(t, s.store, `SELECT count(*) FROM application_evidence WHERE application = $1 AND reference = $2 AND review_state = 'attached'`, id, bankLetter), 1)
	reason := func(r string) int64 {
		return scalarInt(t, s.store, `SELECT count(*) FROM audit_record WHERE reason = $1`, r)
	}
	wantRows(t, "link issue audit", reason("evidence_link"), 1)
	wantRows(t, "download audit", reason("evidence_download"), 1)
	wantRows(t, "access denial audits", reason("evidence_access_denied"), 5)
	wantRows(t, "expiry denial history", scalarInt(t, s.store, `SELECT count(*) FROM history_record WHERE reason = 'evidence_link_expired' AND outcome = 'denied'`), 1)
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
	// Stored outcome: the item is rejected with the reviewer and reason, the blank-reason attempt was
	// audited and changed nothing, and one rejection is in history.
	wantRows(t, "rejected item", scalarInt(t, s.store, `SELECT count(*) FROM application_evidence WHERE application = $1 AND review_state = 'rejected' AND rejection_reason = 'illegible' AND reviewed_by = 'principal-checker-a'`, id), 1)
	wantRows(t, "blank reason refusal audit", auditRows(t, s, id, "refusal", "failed"), 1)
	wantRows(t, "reject history", historyRows(t, s, id, "evidence_reject"), 1)
}
