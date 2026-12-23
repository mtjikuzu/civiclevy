package registration

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"reflect"
	"strings"
	"testing"

	"github.com/mtjikuzu/civiclevy/internal/party"
)

const samplePDF = "%PDF-1.7\nscan\n%%EOF"
const draftBase = "/api/v1/parties/drafts/"

func evidenceBody(t *testing.T, revision int, ref, data string) string {
	t.Helper()
	return mustJSON(t, map[string]any{"revision": revision, "reference": ref, "media_type": "application/pdf", "content": []byte(data)})
}

func uploadProof(t *testing.T, s *testServer, token, id string, revision int, ref, data string) {
	t.Helper()
	rec := s.request(t, token, http.MethodPost, draftBase+id+"/evidence", evidenceBody(t, revision, ref, data), "")
	assertStatus(t, rec, 201)
}

func TestE13oOfficerResumesPartialBusinessWithTwoVerifiedScans(t *testing.T) {
	t.Parallel()
	s := newTestServer(t)
	profile := validOrganisation()
	delete(profile, "addresses")
	d := createDraft(t, s, tokenMakerA, "organisation", "full", profile)
	files := map[string]string{"SCANNED01": samplePDF, "SCANNED02": samplePDF + "2"}
	for ref, data := range files {
		uploadProof(t, s, tokenMakerA, d.Reference, 1, ref, data)
	}
	rec := s.request(t, tokenMakerA, http.MethodGet, draftBase+d.Reference, "", "")
	assertStatus(t, rec, 200)
	var got struct {
		Profile  party.Profile
		Evidence []struct {
			Reference, SHA256 string
			Verified          bool
		}
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil || !reflect.DeepEqual(d.Profile, got.Profile) || len(got.Evidence) != 2 {
		t.Fatalf("resume failed: %v %s", err, rec.Body)
	}
	for _, item := range got.Evidence {
		if !item.Verified || item.SHA256 != fmt.Sprintf("%x", sha256.Sum256([]byte(files[item.Reference]))) {
			t.Fatal(item)
		}
	}
	// Stored outcome: two clean rows bound to revision 1 with the SHA-256 digests, content sealed (the
	// plaintext is not stored), and one upload history row per scan.
	wantRows(t, "stored clean evidence", scalarInt(t, s.store, `SELECT count(*) FROM application_evidence WHERE application = $1 AND revision = 1 AND scan = 'clean' AND digest ~ '^[0-9a-f]{64}$'`, d.Reference), 2)
	for ref, data := range files {
		wantRows(t, "digest for "+ref, scalarInt(t, s.store, `SELECT count(*) FROM application_evidence WHERE application = $1 AND reference = $2 AND digest = $3 AND position($4::bytea in sealed_content) = 0`, d.Reference, ref, fmt.Sprintf("%x", sha256.Sum256([]byte(data))), data), 1)
	}
	wantRows(t, "evidence_uploaded history", historyRows(t, s, d.Reference, "evidence_uploaded"), 2)
}

func TestE13oOversizedEmptyAndDisguisedImagesRejectedWithoutStorage(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct{ data, reason string }{
		{samplePDF + strings.Repeat("x", (6<<20)-len(samplePDF)), "5 MB"},
		{"", "empty"},
		{"\x89PNG\r\n\x1a\n", "signature"},
	} {
		t.Run(tc.reason, func(t *testing.T) {
			t.Parallel()
			s := newTestServer(t)
			d := createDraft(t, s, tokenOwner, "individual", "full", map[string]any{})

			rec := s.request(t, tokenOwner, http.MethodPost, draftBase+d.Reference+"/evidence", evidenceBody(t, 1, "FILE12345", tc.data), "upload"+tc.reason)
			assertStatus(t, rec, 422)
			if !strings.Contains(rec.Body.String(), tc.reason) {
				t.Fatal(rec.Body)
			}
			if scalarInt(t, s.store, "SELECT count(*) FROM application_evidence") != 0 {
				t.Fatal("stored refused file")
			}
			// The refusal is audited against the draft and no upload was recorded.
			wantRows(t, "refusal audit", auditRows(t, s, d.Reference, "refusal", "failed"), 1)
			wantRows(t, "evidence_uploaded history", historyRows(t, s, d.Reference, "evidence_uploaded"), 0)
		})
	}
}

func TestE13oChangedAttorneyProofBlocksWalkIn(t *testing.T) {
	t.Parallel()
	f := bankClient(t, true)
	id := f.captureBank(t, true, 201)
	wantRows(t, "evidence_uploaded history", historyRows(t, f.testServer, id, "evidence_uploaded"), 3)
	if _, err := f.store.Exec(t.Context(), "UPDATE application_evidence SET digest=repeat('0',64) WHERE application=$1 AND reference='POA12345678'", id); err != nil {
		t.Fatal(err)
	}
	rec := f.request(t, tokenMakerA, http.MethodPost, submitPath(id), bankSubmitBody(t, f.mandate.Reference), "")
	assertStatus(t, rec, 422)
	if !strings.Contains(rec.Body.String(), "unverified_evidence") {
		t.Fatal(rec.Body)
	}
	// The blocked submission is audited and the application never leaves draft.
	wantRows(t, "refusal audit", auditRows(t, f.testServer, id, "refusal", "failed"), 1)
	wantRows(t, "submitted history", historyRows(t, f.testServer, id, "application_submitted"), 0)
}

func TestE13oScannerOutageLeavesNoRow(t *testing.T) {
	t.Parallel()
	s := newTestServer(t)
	d := createDraft(t, s, tokenOwner, "individual", "full", map[string]any{})
	s.partySvc.SetEvidenceScanner(func(context.Context, []byte) (string, error) {
		return "", errors.New("private diagnostic")
	})
	rec := s.request(t, tokenOwner, http.MethodPost, draftBase+d.Reference+"/evidence", evidenceBody(t, 1, "FILE12345", samplePDF), "")
	assertStatus(t, rec, 503)
	if scalarInt(t, s.store, "SELECT count(*) FROM application_evidence") != 0 || strings.Contains(rec.Body.String(), "private") {
		t.Fatal(rec.Body)
	}
	wantRows(t, "evidence_uploaded history", historyRows(t, s, d.Reference, "evidence_uploaded"), 0)
}

func TestE13oInfectedOrPendingIsMissing(t *testing.T) {
	t.Parallel()
	for _, status := range []string{"pending", "infected"} {
		t.Run(status, func(t *testing.T) {
			t.Parallel()
			s := newTestServer(t)
			d := createDraft(t, s, tokenOwner, "individual", "full", individualWith("000000001", "Ada", "Lovelace"))
			path := draftBase + d.Reference
			s.partySvc.SetEvidenceScanner(func(context.Context, []byte) (string, error) { return status, nil })
			rec := s.request(t, tokenOwner, http.MethodPost, path+"/evidence", evidenceBody(t, 1, "FILE12345", samplePDF), "")
			assertStatus(t, rec, 422)
			check := s.request(t, tokenOwner, http.MethodGet, path+"/completeness", "", "")
			assertStatus(t, check, 200)
			if !strings.Contains(check.Body.String(), "unverified_evidence") || !strings.Contains(check.Body.String(), `"complete":false`) {
				t.Fatal(check.Body)
			}
			assertStatus(t, submitDraft(t, s, tokenOwner, d.Reference, 1, ""), 422)
			// Nothing counted: no clean row, no upload history, the completeness read and both refusals are
			// audited, and the draft was never submitted.
			wantRows(t, "clean evidence", scalarInt(t, s.store, `SELECT count(*) FROM application_evidence WHERE application = $1 AND scan = 'clean'`, d.Reference), 0)
			wantRows(t, "evidence_uploaded history", historyRows(t, s, d.Reference, "evidence_uploaded"), 0)
			wantRows(t, "refusal audits", auditRows(t, s, d.Reference, "refusal", "failed"), 2)
			wantRows(t, "completeness read audit", scalarInt(t, s.store, `SELECT count(*) FROM audit_record WHERE target = $1 AND action = 'protected_read' AND reason = 'party_completeness'`, d.Reference), 1)
			wantRows(t, "submitted history", historyRows(t, s, d.Reference, "application_submitted"), 0)
		})
	}
}

func uploadWalkProofs(t *testing.T, s *testServer, id string) {
	t.Helper()
	for _, ref := range []string{"REPIDENT001", "REPIDENT002", "POA12345678"} {
		uploadProof(t, s, tokenMakerA, id, 1, ref, samplePDF+ref)
	}
}

func uploadContributorProofs(t *testing.T, s *testServer, id string) {
	t.Helper()
	for _, ref := range []string{"IDPROOF01", "IDPROOF02", "POA0000001"} {
		uploadProof(t, s, tokenMakerCheckerA, id, 1, ref, samplePDF+ref)
	}
}
