package registration

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/mtjikuzu/civiclevy/internal/credential"
)

func TestE13pConcurrentSubmissionIssuesOneVerifiableOriginal(t *testing.T) {
	t.Parallel()
	s := newTestServer(t)
	draft := createDraft(t, s, tokenOwner, "individual", "full", individualWith("000000001", "Ada", "Lovelace"))
	type attempt struct {
		key string
		rec *httptest.ResponseRecorder
	}
	results := make(chan attempt, 2)
	start := make(chan struct{})
	for _, key := range []string{"first-submit", "second-submit"} {
		go func() { <-start; results <- attempt{key, submitDraft(t, s, tokenOwner, draft.Reference, 1, key)} }()
	}
	close(start)
	winner, loser := <-results, <-results
	if winner.rec.Code != http.StatusOK {
		winner, loser = loser, winner
	}
	assertStatus(t, winner.rec, http.StatusOK)
	assertStatus(t, loser.rec, http.StatusConflict)
	original := decodeApp(t, winner.rec).Receipt
	signer, err := credential.NewSigner(s.pack)
	if err != nil {
		t.Fatal(err)
	}
	if original == nil || !original.Verify(signer.PublicKey()) || original.Reference != draft.Reference || original.Revision != draft.Revision || original.Watermark != "" {
		t.Fatalf("invalid original %+v", original)
	}
	if scalarInt(t, s.store, "SELECT count(*) FROM application_receipt WHERE application=$1", draft.Reference) != 1 {
		t.Fatal("expected one original")
	}
	replay := submitDraft(t, s, tokenOwner, draft.Reference, 1, winner.key)
	assertStatus(t, replay, http.StatusOK)
	if replay.Body.String() != winner.rec.Body.String() {
		t.Fatal("transport replay changed original")
	}
	changed := *original
	changed.Revision++
	if changed.Verify(signer.PublicKey()) {
		t.Fatal("accepted altered revision")
	}
	changed = *original
	changed.Digest = "changed"
	if changed.Verify(signer.PublicKey()) {
		t.Fatal("accepted altered content")
	}
}

func TestE13pHeldReceiptReprintsAreWatermarkedAndAttributed(t *testing.T) {
	t.Parallel()
	s := newTestServer(t)
	first := createDraft(t, s, tokenOwner, "individual", "full", individualWith("000000001", "Ada", "Lovelace"))
	r6aAssertUniqueSubmission(t, s, first.Reference)
	draft := createDraft(t, s, tokenOther, "individual", "full", individualWith("000000002", "Ada", "Lovelace"))
	path := "/api/v1/registrations/" + draft.Reference + "/receipt/reprint"
	printCopy := func(token, key string) *httptest.ResponseRecorder {
		return s.request(t, token, http.MethodPost, path, `{"revision":1}`, key)
	}
	assertStatus(t, printCopy(tokenOther, ""), http.StatusNotFound)
	rec := submitDraft(t, s, tokenOther, draft.Reference, 1, "held-submit")
	assertStatus(t, rec, http.StatusOK)
	app := decodeApp(t, rec)
	if app.State != StateHeld || app.Receipt == nil {
		t.Fatal("missing held receipt")
	}
	assertStatus(t, printCopy(tokenOwner, ""), http.StatusNotFound)
	assertStatus(t, s.request(t, tokenOther, http.MethodPost, path, `{"revision":2}`, ""), http.StatusConflict)
	signer, err := credential.NewSigner(s.pack)
	if err != nil {
		t.Fatal(err)
	}
	for _, key := range []string{"copy-one", "copy-one", "copy-two"} {
		response := printCopy(tokenOther, key)
		assertStatus(t, response, http.StatusOK)
		var copyDoc credential.Acknowledgement
		if err := json.Unmarshal(response.Body.Bytes(), &copyDoc); err != nil {
			t.Fatal(err)
		}
		if copyDoc.Watermark != "DUPLICATE COPY" || !copyDoc.Verify(signer.PublicKey()) || copyDoc.Digest != app.Receipt.Digest {
			t.Fatalf("invalid copy %+v", copyDoc)
		}
		copyDoc.Watermark = ""
		if copyDoc.Verify(signer.PublicKey()) {
			t.Fatal("accepted stripped watermark")
		}
	}
	if scalarInt(t, s.store, `SELECT count(*) FROM history_record WHERE target=$1 AND action='receipt_reprinted' AND actor=$2`, draft.Reference, draft.Owner) != 2 {
		t.Fatal("expected two attributed reprints")
	}
}

func TestE13pCorrectionRetainsFirstReceipt(t *testing.T) {
	t.Parallel()
	s := newTestServer(t)
	profile := individualWith("000000001", "Ada", "Lovelace")
	ref := createDraft(t, s, tokenOwner, "individual", "full", profile).Reference
	first := submitDraft(t, s, tokenOwner, ref, 1, "")
	assertStatus(t, first, http.StatusOK)
	original := decodeApp(t, first).Receipt
	assertStatus(t, s.request(t, tokenCheckerA, http.MethodPost, returnPath(ref), actionBody(t, 1, "correct address"), ""), http.StatusOK)
	profile["addresses"] = []any{map[string]any{"use": "physical", "first_line": "3 North Road", "locality": "Town", "region": "NORTH", "postal_code": "54321", "country": "HOME"}}
	assertStatus(t, s.request(t, tokenOwner, http.MethodPost, revisePath(ref), mustJSON(t, map[string]any{"revision": 1, "profile": profile}), ""), http.StatusOK)
	second := submitDraft(t, s, tokenOwner, ref, 2, "")
	assertStatus(t, second, http.StatusOK)
	if decodeApp(t, second).Receipt != nil {
		t.Fatal("correction issued another original")
	}
	stored, err := loadReceipt(t.Context(), s.store, ref)
	if err != nil || mustJSON(t, stored) != mustJSON(t, original) {
		t.Fatalf("first receipt changed: %v", err)
	}
}

func TestE13pSigningFailureRollsBackSubmission(t *testing.T) {
	t.Parallel()
	s := newTestServer(t)
	ref := createDraft(t, s, tokenOwner, "individual", "full", individualWith("000000001", "Ada", "Lovelace")).Reference
	s.pack.Credential.SigningSeed = ""
	assertStatus(t, submitDraft(t, s, tokenOwner, ref, 1, ""), http.StatusInternalServerError)
	if scalarString(t, s.store, "SELECT state FROM party_application WHERE reference=$1", ref) != StateDraft {
		t.Fatal("submission committed without a receipt")
	}
}
