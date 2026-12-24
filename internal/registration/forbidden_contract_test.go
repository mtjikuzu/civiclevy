package registration

import (
	"net/http"
	"testing"

	"github.com/mtjikuzu/civiclevy/internal/domain"
)

func TestRegistryForbiddenProblemContract(t *testing.T) {
	t.Parallel()
	s := newTestServer(t)

	plain := s.request(t, tokenOwner, http.MethodGet, "/api/v1/registrations/review-queue", "", "")
	assertStatus(t, plain, http.StatusForbidden)
	problem := decodeProblem(t, plain)
	if problem.Status != http.StatusForbidden || problem.Detail != "forbidden" || len(problem.Errors) != 0 {
		t.Fatalf("plain registry forbidden problem = %+v, want generic problem without errors", problem)
	}

	unassigned := s.request(t, tokenMakerUnassigned, http.MethodGet,
		"/api/v1/registrations/review-queue", "", "")
	assertStatus(t, unassigned, http.StatusForbidden)
	office := decodeProblem(t, unassigned)
	if office.Status != http.StatusForbidden ||
		office.Detail != "principal has no assigned active office" ||
		len(office.Errors) != 1 ||
		office.Errors[0].Pointer != "/office" ||
		office.Errors[0].Reason != string(domain.ReasonOfficeScope) ||
		office.Errors[0].Detail != "principal has no assigned active office" {
		t.Fatalf("unassigned-office forbidden problem = %+v, want office_scope issue", office)
	}
}
