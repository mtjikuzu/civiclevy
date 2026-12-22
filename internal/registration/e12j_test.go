package registration

import (
	"net/http"
	"strings"
	"testing"
)

func TestE12jRejectedApplicationCannotReopenAlongsideNewDraft(t *testing.T) {
	t.Parallel()
	s := newTestServer(t)
	ref := completeSubmittedIndividual(t, s)
	rejected := s.request(t, tokenCheckerA, http.MethodPost, rejectPath(ref), actionBody(t, 1, "identity needs correction"), "")
	assertStatus(t, rejected, http.StatusOK)
	createDraft(t, s, tokenOwner, "individual", purposeFull, validIndividual())
	rec := s.request(t, tokenOwner, http.MethodPost, revisePath(ref), mustJSON(t, map[string]any{"revision": 1, "reason": "correction", "profile": validIndividual()}), "")
	assertStatus(t, rec, http.StatusConflict)
	if state := scalarString(t, s.store, "SELECT state FROM party_application WHERE reference=$1", ref); state != StateRejected {
		t.Fatalf("state = %s", state)
	}
}

func TestE12jReturnedApplicationBlocksAnotherFullCreateWithOpenReference(t *testing.T) {
	t.Parallel()
	s := newTestServer(t)
	ref := completeSubmittedIndividual(t, s)
	returned := s.request(t, tokenCheckerA, http.MethodPost, returnPath(ref), actionBody(t, 1, "correct postal code"), "")
	assertStatus(t, returned, http.StatusOK)
	rec := s.request(t, tokenOwner, http.MethodPost, "/api/v1/parties/drafts", createBody(t, "individual", purposeFull, validIndividual()), "")
	assertStatus(t, rec, http.StatusConflict)
	if !strings.Contains(decodeProblem(t, rec).Detail, ref) {
		t.Fatalf("missing open reference %s", ref)
	}
	if count := scalarInt(t, s.store, "SELECT count(*) FROM audit_record WHERE action='refusal' AND reason='application_already_open'"); count != 1 {
		t.Fatalf("refusal count = %d", count)
	}
}
