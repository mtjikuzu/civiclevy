package party

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/mtjikuzu/civiclevy/internal/domain"
)

type partyConflictRouteCase struct {
	name    string
	pointer string
	reason  domain.Code
	run     func(t *testing.T) *httptest.ResponseRecorder
}

func TestPartyConflictProblemsNameRuleThroughRoutes(t *testing.T) {
	t.Parallel()
	cases := []partyConflictRouteCase{
		{"draft stale revision", "/revision", domain.ReasonStaleRevision, partyConflictStaleRevision},
		{"open full application", "/application", domain.ReasonApplicationAlreadyOpen, partyConflictApplicationOpen},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			assertPartyConflictRouteCase(t, tc)
		})
	}
}

func assertPartyConflictRouteCase(t *testing.T, tc partyConflictRouteCase) {
	t.Helper()
	rec := tc.run(t)
	assertStatus(t, rec, http.StatusConflict)
	problem := decodeProblem(t, rec)
	if strings.TrimSpace(problem.Detail) == "" || len(problem.Errors) != 1 {
		t.Fatalf("conflict problem = %+v", problem)
	}
	issue := problem.Errors[0]
	if issue.Pointer != tc.pointer || issue.Reason != string(tc.reason) || strings.TrimSpace(issue.Detail) == "" {
		t.Fatalf("conflict issue = %+v, want %s %s with safe detail", issue, tc.pointer, tc.reason)
	}
}

func partyConflictStaleRevision(t *testing.T) *httptest.ResponseRecorder {
	t.Helper()
	s := newTestServer(t)
	draft := createDraft(t, s, tokenOwner, "individual", "full", validIndividual())
	return s.request(t, tokenOwner, http.MethodPut, "/api/v1/parties/drafts/"+draft.Reference,
		reviseBody(t, 2, validIndividual()), "")
}

func partyConflictApplicationOpen(t *testing.T) *httptest.ResponseRecorder {
	t.Helper()
	s := newTestServer(t)
	createDraft(t, s, tokenOwner, "individual", "full", validIndividual())
	return s.request(t, tokenOwner, http.MethodPost, "/api/v1/parties/drafts",
		createBody(t, "individual", "full", validIndividual()), "")
}
