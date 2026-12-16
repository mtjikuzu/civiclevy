package auth

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/mtjikuzu/civiclevy/internal/domain"
)

func TestOfficeAssigned(t *testing.T) {
	t.Parallel()
	if t.Context().Err() != nil {
		t.Fatal("context cancelled")
	}
	tests := []struct {
		name string
		p    Principal
		want bool
	}{
		{name: "assigned active office", p: Principal{Office: "A", Offices: []Office{"A", "B"}}, want: true},
		{name: "unassigned active office", p: Principal{Office: "C", Offices: []Office{"A", "B"}}, want: false},
		{name: "staff without office", p: Principal{Roles: []Role{RoleMaker}}, want: false},
		{name: "self service without office", p: Principal{Roles: []Role{RoleApplicant}}, want: true},
		{name: "assigned staff", p: Principal{Roles: []Role{RoleMaker}, Office: "A", Offices: []Office{"A"}}, want: true},
		{name: "no roles with office", p: Principal{Office: "A", Offices: []Office{"A"}}, want: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			if got := tt.p.OfficeAssigned(); got != tt.want {
				t.Fatalf("OfficeAssigned() = %v, want %v", got, tt.want)
			}
		})
	}
}

func TestSyntheticResolver(t *testing.T) {
	t.Parallel()
	if t.Context().Err() != nil {
		t.Fatal("context cancelled")
	}
	p := testPrincipal()
	resolver := NewSyntheticResolver(map[string]Principal{"journey-owner": p})

	req := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/x", http.NoBody)
	req.Header.Set(SyntheticPrincipalHeader, "journey-owner")
	got, err := resolver.Resolve(t.Context(), req)
	if err != nil {
		t.Fatalf("Resolve = %v, want nil", err)
	}
	if got.ID != p.ID || got.Office != p.Office {
		t.Fatalf("resolved principal = %+v, want %+v", got, p)
	}

	missing := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/x", http.NoBody)
	if _, err := resolver.Resolve(t.Context(), missing); err == nil {
		t.Fatal("Resolve without header = nil, want error")
	}

	unknown := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/x", http.NoBody)
	unknown.Header.Set(SyntheticPrincipalHeader, "not-configured")
	if _, err := resolver.Resolve(t.Context(), unknown); err == nil {
		t.Fatal("Resolve unknown token = nil, want error")
	}
}

func TestMiddlewareRefusesUnassignedOffice(t *testing.T) {
	t.Parallel()
	if t.Context().Err() != nil {
		t.Fatal("context cancelled")
	}
	unassigned := Principal{
		ID:      domain.PrincipalID("staff-1"),
		Roles:   []Role{RoleMaker},
		Office:  "C",
		Offices: []Office{"A", "B"},
	}
	var called bool
	handler := Middleware(NewStaticResolver(unassigned))(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
		called = true
	}))
	req := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/x", http.NoBody)
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)

	if called {
		t.Fatal("downstream handler ran for an unassigned office")
	}
	if rec.Code != http.StatusForbidden {
		t.Fatalf("status = %d, want %d", rec.Code, http.StatusForbidden)
	}
	if ct := rec.Header().Get("Content-Type"); ct != "application/problem+json" {
		t.Fatalf("Content-Type = %q, want application/problem+json", ct)
	}
}
