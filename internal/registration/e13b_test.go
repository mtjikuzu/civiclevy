package registration

import (
	"net/http"
	"strings"
	"testing"

	"github.com/mtjikuzu/civiclevy/internal/duplicate"
)

func assertExactHold(t *testing.T, s *testServer, token, ref, winner string) string {
	t.Helper()
	path := "/api/v1/registrations/" + ref
	owner := s.request(t, token, http.MethodGet, path, "", "")
	assertStatus(t, owner, http.StatusOK)
	app := decodeApp(t, owner)
	if app.State != StateHeld || !hasHold(app, HoldPossibleMatch) || len(app.Candidates) != 0 || strings.Contains(owner.Body.String(), winner) {
		t.Fatalf("expected private duplicate hold, got %s", owner.Body.String())
	}
	review := s.request(t, tokenCheckerA, http.MethodGet, path, "", "")
	assertStatus(t, review, http.StatusOK)
	cases := decodeApp(t, review).Candidates
	var exact []duplicate.Candidate
	for _, c := range cases {
		if c.Criterion == duplicate.CriterionExactIdentity {
			exact = append(exact, c)
		}
	}
	if len(exact) != 1 || exact[0].CandidateApplication != winner || exact[0].Resolution != duplicate.ResolutionOpen || !exact[0].Blocks() {
		t.Fatalf("expected one open exact case, got %+v", cases)
	}
	return exact[0].CandidateReference
}

func TestE13bActiveNationalIDAndDormantPassportBlockIssue(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		profile map[string]any
		dormant bool
	}{
		{"active national ID", withAddress(individualWith("000000001", "Ada", "Lovelace"), "1 Main St"), false},
		{"dormant passport and issuer", e2dPassportProfile(), true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			s := newTestServer(t)
			winner := e2dApproveProfile(t, s, tokenOwner, tc.profile)
			if tc.dormant {
				if _, err := s.store.Exec(t.Context(), `UPDATE taxpayer SET status='dormant' WHERE reference=$1`, winner.TaxpayerRef); err != nil {
					t.Fatal(err)
				}
			}
			draft := createDraft(t, s, tokenOwner, "individual", purposeFull, tc.profile)
			rec := submitDraft(t, s, tokenOwner, draft.Reference, 1, "")
			assertStatus(t, rec, http.StatusOK)
			candidate := assertExactHold(t, s, tokenOwner, draft.Reference, winner.Reference)
			path := "/api/v1/registrations/" + draft.Reference + "/candidates/" + candidate + "/resolve"
			assertStatus(t, s.request(t, tokenCheckerA, http.MethodPost, path, `{"revision":1,"resolution":"distinct","reason":"reviewed"}`, ""), http.StatusConflict)
			assertStatus(t, s.request(t, tokenCheckerA, http.MethodPost, approvePath(draft.Reference), approveBody(t, 1), ""), http.StatusConflict)
			assertExactHold(t, s, tokenOwner, draft.Reference, winner.Reference)
			assertStatus(t, s.request(t, tokenCheckerA, http.MethodPost, rejectPath(draft.Reference),
				actionBody(t, 1, "duplicate identity"), ""), http.StatusOK)
			if got := scalarInt(t, s.store, `SELECT count(*) FROM taxpayer`); got != 1 {
				t.Fatalf("taxpayers = %d, want 1", got)
			}
		})
	}
}

func TestE13bDistinctClearanceClaimsReleasedKey(t *testing.T) {
	t.Parallel()
	s := newTestServer(t)
	profile := individualWith("000000011", "Katherine", "Johnson")
	first := createDraft(t, s, tokenOwner, "individual", purposeFull, profile)
	second := createDraft(t, s, tokenOther, "individual", purposeFull, profile)
	assertStatus(t, submitDraft(t, s, tokenOwner, first.Reference, 1, ""), http.StatusOK)
	assertStatus(t, submitDraft(t, s, tokenOther, second.Reference, 1, ""), http.StatusOK)
	candidate := assertExactHold(t, s, tokenOther, second.Reference, first.Reference)
	assertStatus(t, s.request(t, tokenOwner, http.MethodPost, withdrawPath(first.Reference), actionBody(t, 1, "withdraw"), ""), http.StatusOK)
	cleared := e12cResolve(t, s, second.Reference, candidate, "winner withdrawn")
	if cleared.State != StateSubmitted || hasHold(cleared, HoldPossibleMatch) {
		t.Fatalf("after clearance: %s %v", cleared.State, cleared.Holds)
	}
	if got := scalarString(t, s.store, `SELECT application FROM identity_record WHERE state='pending'`); got != second.Reference {
		t.Fatalf("pending reservation = %q", got)
	}
}
