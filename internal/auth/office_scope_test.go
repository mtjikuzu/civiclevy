package auth

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/mtjikuzu/civiclevy/internal/api"
)

func TestMiddlewareRefusalNamesOfficeScopeReason(t *testing.T) {
	t.Parallel()
	unassigned := Principal{
		ID: "staff-1", Roles: []Role{RoleMaker}, Office: "C", Offices: []Office{"A"},
	}
	handler := Middleware(NewStaticResolver(unassigned))(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
		t.Fatal("downstream handler ran for an unassigned office")
	}))
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/x", http.NoBody))
	if rec.Code != http.StatusForbidden {
		t.Fatalf("status = %d, want 403", rec.Code)
	}
	var problem api.Problem
	if err := json.Unmarshal(rec.Body.Bytes(), &problem); err != nil {
		t.Fatalf("decode problem: %v", err)
	}
	if problem.Detail != "principal has no assigned active office" || len(problem.Errors) != 1 ||
		problem.Errors[0].Pointer != "/office" || problem.Errors[0].Reason != "office_scope" ||
		problem.Errors[0].Detail == "" {
		t.Fatalf("problem = %+v, want office_scope error", problem)
	}
}
