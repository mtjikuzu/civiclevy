package auth

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/mtjikuzu/civiclevy/internal/domain"
)

func testPrincipal() Principal {
	return Principal{
		ID:      domain.PrincipalID("principal-1"),
		Roles:   []Role{RoleMaker, RoleChecker},
		Office:  Office("A"),
		Offices: []Office{"A", "B"},
	}
}

func TestPrincipalHasRole(t *testing.T) {
	t.Parallel()
	p := testPrincipal()

	tests := []struct {
		name string
		role Role
		want bool
	}{
		{name: "maker present", role: RoleMaker, want: true},
		{name: "checker present", role: RoleChecker, want: true},
		{name: "auditor absent", role: RoleAuditor, want: false},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			if got := p.HasRole(tt.role); got != tt.want {
				t.Fatalf("HasRole(%q) = %v, want %v", tt.role, got, tt.want)
			}
		})
	}
}

func TestPrincipalHasAnyRole(t *testing.T) {
	t.Parallel()
	p := testPrincipal()
	if !p.HasAnyRole(RoleAuditor, RoleMaker) {
		t.Fatal("HasAnyRole(auditor, maker) = false, want true")
	}
	if p.HasAnyRole(RoleAuditor, RoleApplicant) {
		t.Fatal("HasAnyRole(auditor, applicant) = true, want false")
	}
}

func TestPrincipalOfficeChecks(t *testing.T) {
	t.Parallel()
	p := testPrincipal()

	if !p.InOffice("A") {
		t.Fatal("InOffice(A) = false, want true")
	}
	if p.InOffice("B") {
		t.Fatal("InOffice(B) = true, want false (B is in scope but not active)")
	}
	if !p.OfficeScoped("A") || !p.OfficeScoped("B") {
		t.Fatal("OfficeScoped must accept both allowed offices")
	}
	if p.OfficeScoped("C") {
		t.Fatal("OfficeScoped(C) = true, want false")
	}
}

func TestPrincipalFieldScope(t *testing.T) {
	t.Parallel()
	p := testPrincipal()
	if p.HasFieldScope() {
		t.Fatal("HasFieldScope with no fields = true, want false")
	}
	if p.FieldScoped("/profile/contact/email") {
		t.Fatal("FieldScoped with no fields = true, want false")
	}

	p.Fields = []string{" ", "/profile/contact", "/profile/addresses/", "*"}
	if !p.HasFieldScope() {
		t.Fatal("HasFieldScope with fields = false, want true")
	}
	for _, path := range []string{"/profile/contact", "/profile/contact/email", "/profile/addresses/0/first_line", "/profile/identity/document_number"} {
		if !p.FieldScoped(path) {
			t.Fatalf("FieldScoped(%q) = false, want true", path)
		}
	}

	partial := Principal{Fields: []string{"/profile/contact"}}
	if partial.FieldScoped("/profile/contactual/email") {
		t.Fatal("FieldScoped matched a sibling path without a segment boundary")
	}
	if partial.FieldScoped("/profile/addresses/0/first_line") {
		t.Fatal("FieldScoped out-of-scope path = true, want false")
	}
	emptySlash := Principal{Fields: []string{"/"}}
	if emptySlash.FieldScoped("/profile/contact") {
		t.Fatal("FieldScoped with root slash = true, want false")
	}
}

func TestCheckSeparation(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name         string
		decider      domain.PrincipalID
		contributors []domain.PrincipalID
		wantErr      bool
	}{
		{name: "no overlap", decider: "checker-1", contributors: []domain.PrincipalID{"maker-1", "maker-2"}, wantErr: false},
		{name: "decider is contributor", decider: "maker-1", contributors: []domain.PrincipalID{"maker-1", "maker-2"}, wantErr: true},
		{name: "empty contributors", decider: "checker-1", contributors: nil, wantErr: false},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			err := CheckSeparation(tt.decider, tt.contributors)
			if tt.wantErr {
				if err == nil {
					t.Fatal("CheckSeparation = nil, want error")
				}
				if !errors.Is(err, domain.ErrForbidden) {
					t.Fatalf("CheckSeparation error = %v, want forbidden code", err)
				}
				return
			}
			if err != nil {
				t.Fatalf("CheckSeparation = %v, want nil", err)
			}
		})
	}
}

func TestPrincipalContextRoundTrip(t *testing.T) {
	t.Parallel()
	p := testPrincipal()
	ctx := WithPrincipal(t.Context(), p)

	got, ok := PrincipalFrom(ctx)
	if !ok {
		t.Fatal("PrincipalFrom = not present, want present")
	}
	if got.ID != p.ID {
		t.Fatalf("PrincipalFrom ID = %q, want %q", got.ID, p.ID)
	}
	if _, ok := PrincipalFrom(t.Context()); ok {
		t.Fatal("PrincipalFrom without value = present, want absent")
	}
}

func TestMiddlewareAttachesPrincipal(t *testing.T) {
	t.Parallel()
	p := testPrincipal()
	handler := Middleware(NewStaticResolver(p))(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got, ok := PrincipalFrom(r.Context())
		if !ok {
			t.Error("principal not attached to context")
			return
		}
		if got.ID != p.ID {
			t.Errorf("principal ID = %q, want %q", got.ID, p.ID)
		}
		w.WriteHeader(http.StatusNoContent)
	}))

	req := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/x", http.NoBody)
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)

	if rec.Code != http.StatusNoContent {
		t.Fatalf("status = %d, want %d", rec.Code, http.StatusNoContent)
	}
}

func TestMiddlewareUnauthorizedWritesProblem(t *testing.T) {
	t.Parallel()
	resolver := ResolverFunc(func(context.Context, *http.Request) (Principal, error) {
		return Principal{}, domain.ErrUnauthorized
	})
	var called bool
	handler := Middleware(resolver)(http.HandlerFunc(func(_ http.ResponseWriter, _ *http.Request) {
		called = true
	}))

	req := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/x", http.NoBody)
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)

	if called {
		t.Fatal("downstream handler ran for an unauthenticated request")
	}
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("status = %d, want %d", rec.Code, http.StatusUnauthorized)
	}
	if ct := rec.Header().Get("Content-Type"); ct != "application/problem+json" {
		t.Fatalf("Content-Type = %q, want application/problem+json", ct)
	}
}

func TestStaticResolverReturnsPrincipal(t *testing.T) {
	t.Parallel()
	p := testPrincipal()
	got, err := NewStaticResolver(p).Resolve(t.Context(), httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/x", http.NoBody))
	if err != nil {
		t.Fatalf("Resolve = error %v", err)
	}
	if got.ID != p.ID {
		t.Fatalf("Resolve ID = %q, want %q", got.ID, p.ID)
	}
}
