package registration

import (
	"net/http"
	"strings"
	"testing"
)

func TestE14rAttachmentVersionsFollowFieldAndOfficerScope(t *testing.T) {
	t.Parallel()
	s := newTestServer(t)
	e2bApproveProfile(t, s, e2bRichProfile())
	p := e2bRichProfile()
	setProfileAddressLine(p, "2 Main St")
	p["contact"].(map[string]any)["email"] = "updated@example.test"
	draft := createAmendment(t, s, p)
	for _, ref := range []string{"PROOF12345", "UNRELATED01"} {
		uploadProof(t, s, tokenOwner, draft.Reference, 1, ref, samplePDF)
	}
	assertStatus(t, submitDraft(t, s, tokenOwner, draft.Reference, 1, ""), http.StatusOK)
	for _, tc := range []struct {
		token               string
		fields, attachments int
	}{
		{tokenCheckerContact, 1, 1},
		{tokenCheckerIdentity, 0, 0},
		{tokenAuditorFields, 2, 0},
	} {
		rec := s.request(t, tc.token, http.MethodGet, changesPath(draft.Reference), "", "")
		assertStatus(t, rec, http.StatusOK)
		review := decodeChangeReview(t, rec)
		if rec.Header().Get("Cache-Control") != "no-store" || strings.Contains(rec.Body.String(), "UNRELATED01") || len(review.Changes) != tc.fields {
			t.Fatalf("incorrect protected response for %s", tc.token)
		}
		for _, field := range review.Changes {
			if len(field.Attachments) != tc.attachments {
				t.Fatalf("unexpected attachments for %s %s", tc.token, field.FieldPath)
			}
		}
	}
}
