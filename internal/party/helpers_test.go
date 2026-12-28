package party

import (
	"context"
	"encoding/json"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/mtjikuzu/civiclevy/internal/api"
	"github.com/mtjikuzu/civiclevy/internal/audit"
	"github.com/mtjikuzu/civiclevy/internal/auth"
	"github.com/mtjikuzu/civiclevy/internal/clock"
	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/domain"
	"github.com/mtjikuzu/civiclevy/internal/idempotency"
	"github.com/mtjikuzu/civiclevy/internal/server"
	"github.com/mtjikuzu/civiclevy/internal/store"
	"github.com/mtjikuzu/civiclevy/internal/store/storetest"
)

const (
	tokenOwner           = "owner"
	tokenOther           = "other"
	tokenMakerA          = "maker-a"
	tokenMakerB          = "maker-b"
	tokenCheckerA        = "checker-a"
	tokenAuditorA        = "auditor-a"
	tokenMakerUnassigned = "maker-unassigned"
	tokenMakerBadOffice  = "maker-bad-office"
)

var fixedInstant = time.Date(2026, 12, 15, 12, 0, 0, 0, time.UTC)

type testServer struct {
	store        *store.Store
	svc          *Service
	handler      http.Handler
	partyHandler http.Handler
	clock        clock.FixedClock
}

func testResolver() auth.Resolver {
	return auth.NewSyntheticResolver(map[string]auth.Principal{
		tokenOwner: {
			ID:    domain.PrincipalID("principal-owner"),
			Roles: []auth.Role{auth.RoleApplicant},
		},
		tokenOther: {
			ID:    domain.PrincipalID("principal-other"),
			Roles: []auth.Role{auth.RoleApplicant},
		},
		tokenMakerA: {
			ID:      domain.PrincipalID("principal-maker-a"),
			Roles:   []auth.Role{auth.RoleMaker},
			Office:  auth.Office("A"),
			Offices: []auth.Office{"A"},
		},
		tokenMakerB: {
			ID:      domain.PrincipalID("principal-maker-b"),
			Roles:   []auth.Role{auth.RoleMaker},
			Office:  auth.Office("B"),
			Offices: []auth.Office{"B"},
		},
		tokenCheckerA: {
			ID:      domain.PrincipalID("principal-checker-a"),
			Roles:   []auth.Role{auth.RoleChecker},
			Office:  auth.Office("A"),
			Offices: []auth.Office{"A"},
		},
		tokenAuditorA: {
			ID:      domain.PrincipalID("principal-auditor-a"),
			Roles:   []auth.Role{auth.RoleAuditor},
			Office:  auth.Office("A"),
			Offices: []auth.Office{"A"},
		},
		tokenMakerUnassigned: {
			ID:      domain.PrincipalID("principal-maker-unassigned"),
			Roles:   []auth.Role{auth.RoleMaker},
			Office:  auth.Office("C"),
			Offices: []auth.Office{"A"},
		},
		tokenMakerBadOffice: {
			ID:      domain.PrincipalID("principal-maker-bad-office"),
			Roles:   []auth.Role{auth.RoleMaker},
			Office:  auth.Office("Z"),
			Offices: []auth.Office{"Z"},
		},
	})
}

func newTestServer(t *testing.T) *testServer {
	t.Helper()
	c := clock.NewFixedClock(fixedInstant)
	pack, err := countrypack.Default(c)
	if err != nil {
		t.Fatalf("load pack: %v", err)
	}
	st := storetest.NewRegistryAdmin(t)
	svc := NewService(st, pack, audit.NewWriter(c), c)
	partyHandler := NewHandler(svc)
	handler := server.New(
		c,
		server.ReadinessFunc(func(context.Context) error { return nil }),
		slog.New(slog.DiscardHandler),
		testResolver(),
		server.WithRoute("/api/v1/parties/", partyHandler),
	)
	return &testServer{store: st, svc: svc, handler: handler, partyHandler: partyHandler, clock: c}
}

func (s *testServer) request(t *testing.T, token, method, path, body, key string) *httptest.ResponseRecorder {
	t.Helper()
	return sendRequest(t, s.handler, token, method, path, body, key)
}

func sendRequest(t *testing.T, handler http.Handler, token, method, path, body, key string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequestWithContext(t.Context(), method, path, strings.NewReader(body))
	if token != "" {
		req.Header.Set(auth.SyntheticPrincipalHeader, token)
	}
	if key != "" {
		req.Header.Set(idempotency.HeaderKey, key)
	}
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	return rec
}

func mustJSON(t *testing.T, value any) string {
	t.Helper()
	data, err := json.Marshal(value)
	if err != nil {
		t.Fatalf("marshal JSON: %v", err)
	}
	return string(data)
}

func decodeDraft(t *testing.T, rec *httptest.ResponseRecorder) Draft {
	t.Helper()
	var d Draft
	if err := json.Unmarshal(rec.Body.Bytes(), &d); err != nil {
		t.Fatalf("decode draft body %q: %v", rec.Body.String(), err)
	}
	return d
}

func decodeProblem(t *testing.T, rec *httptest.ResponseRecorder) api.Problem {
	t.Helper()
	var p api.Problem
	if err := json.Unmarshal(rec.Body.Bytes(), &p); err != nil {
		t.Fatalf("decode problem body %q: %v", rec.Body.String(), err)
	}
	return p
}

func decodeCompleteness(t *testing.T, rec *httptest.ResponseRecorder) CompletenessResult {
	t.Helper()
	var result CompletenessResult
	if err := json.Unmarshal(rec.Body.Bytes(), &result); err != nil {
		t.Fatalf("decode completeness body %q: %v", rec.Body.String(), err)
	}
	return result
}

func assertStatus(t *testing.T, rec *httptest.ResponseRecorder, want int) {
	t.Helper()
	if rec.Code != want {
		t.Fatalf("status = %d, want %d; body=%s", rec.Code, want, rec.Body.String())
	}
}

func findIssue(issues []api.FieldError, pointer string) (api.FieldError, bool) {
	for _, issue := range issues {
		if issue.Pointer == pointer {
			return issue, true
		}
	}
	return api.FieldError{}, false
}

func findFieldIssue(issues []FieldIssue, pointer string) (FieldIssue, bool) {
	for _, issue := range issues {
		if issue.Pointer == pointer {
			return issue, true
		}
	}
	return FieldIssue{}, false
}

func scalarInt(t *testing.T, s *store.Store, query string, args ...any) int64 {
	t.Helper()
	var n int64
	if err := s.QueryRow(t.Context(), query, args...).Scan(&n); err != nil {
		t.Fatalf("scalarInt %q: %v", query, err)
	}
	return n
}

func scalarString(t *testing.T, s *store.Store, query string, args ...any) string {
	t.Helper()
	var v string
	if err := s.QueryRow(t.Context(), query, args...).Scan(&v); err != nil {
		t.Fatalf("scalarString %q: %v", query, err)
	}
	return v
}

func validIndividual() map[string]any {
	return map[string]any{
		"given_names":       "Ada",
		"family_name":       "Lovelace",
		"birth_date":        "1990-01-01",
		"residence_status":  "resident",
		"residence_country": "HOME",
		"identity": map[string]any{
			"document_kind":   "card",
			"issuing_country": "HOME",
			"document_number": "000000001",
		},
		"evidence": map[string]any{"reference": "PROOF12345"},
		"addresses": []any{
			map[string]any{
				"use":         "physical",
				"first_line":  "1 Main St",
				"locality":    "Town",
				"region":      "NORTH",
				"postal_code": "12345",
				"country":     "HOME",
			},
		},
		"contact": map[string]any{
			"email": "ada@example.test",
			"phone": "+12345678",
		},
		"economic_activity": true,
		"primary_sector":    "6201",
		"annual_turnover":   "100000.00",
		"employee_count":    3,
		"import_intent":     false,
		"export_intent":     true,
		"expected_refund":   "0.00",
	}
}

func validOrganisation() map[string]any {
	return map[string]any{
		"registered_name":       "Example Holdings Ltd",
		"trading_name":          "Exco",
		"legal_form":            "company",
		"incorporation_country": "HOME",
		"company_number":        "00001234",
		"incorporation_date":    "2020-01-01",
		"residence_status":      "resident",
		"residence_country":     "HOME",
		"evidence":              map[string]any{"reference": "PROOF12345"},
		"addresses": []any{
			map[string]any{
				"use":         "physical",
				"first_line":  "1 Main St",
				"locality":    "Town",
				"region":      "NORTH",
				"postal_code": "12345",
				"country":     "HOME",
			},
		},
		"contact": map[string]any{
			"email": "office@example.test",
			"phone": "+12345678",
		},
		"economic_activity": true,
		"primary_sector":    "4690",
		"annual_turnover":   "100000.00",
		"employee_count":    0,
		"import_intent":     true,
		"export_intent":     false,
		"expected_refund":   "0.00",
	}
}

func createBody(t *testing.T, kind, purpose string, profile map[string]any) string {
	t.Helper()
	return mustJSON(t, map[string]any{
		"kind":    kind,
		"purpose": purpose,
		"profile": profile,
	})
}

func reviseBody(t *testing.T, revision int, profile map[string]any) string {
	t.Helper()
	return mustJSON(t, map[string]any{
		"revision": revision,
		"profile":  profile,
	})
}

func createDraft(t *testing.T, s *testServer, token, kind, purpose string, profile map[string]any) Draft {
	t.Helper()
	rec := s.request(t, token, http.MethodPost, "/api/v1/parties/drafts", createBody(t, kind, purpose, profile), "")
	assertStatus(t, rec, http.StatusCreated)
	return decodeDraft(t, rec)
}
