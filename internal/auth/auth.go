// Package auth carries the signed-in principal on the request context and
// provides role, office and separation-of-duty checks. Authentication itself
// is out of scope: a Resolver seam supplies the principal, and this package
// ships a static resolver for tests.
package auth

import (
	"context"
	"net/http"
	"strings"

	"github.com/mtjikuzu/civiclevy/internal/api"
	"github.com/mtjikuzu/civiclevy/internal/domain"
)

// Role is a pack-supplied permission code. The values here are the roles the
// Republic of Example pack defines.
type Role string

// Roles in the reference pack.
const (
	RoleApplicant             Role = "applicant"
	RoleMaker                 Role = "maker"
	RoleSeniorApprover        Role = "senior_approver"
	RoleChecker               Role = "checker"
	RoleAuditor               Role = "auditor"
	RoleService               Role = "service"
	RoleSupervisor            Role = "supervisor"
	RoleCommissioner          Role = "commissioner"
	RoleLegalOfficer          Role = "legal_officer"
	RoleFinancialIntelligence Role = "financial_intelligence"
	RoleEnforcementOfficer    Role = "enforcement_officer"
	RoleEnforcementManager    Role = "enforcement_manager"
)

// Office is a pack-supplied office code.
type Office string

// Principal is the signed-in actor: an opaque identifier, its roles, its
// active office, the offices within its scope and the profile field paths
// (JSON Pointer prefixes) its reviewer scope covers.
type Principal struct {
	ID        domain.PrincipalID
	Roles     []Role
	Office    Office
	Offices   []Office
	Fields    []string
	Districts []string
	Segments  []string
}

// HasRole reports whether p carries role.
func (p Principal) HasRole(role Role) bool {
	for _, r := range p.Roles {
		if r == role {
			return true
		}
	}
	return false
}

// HasAnyRole reports whether p carries any of roles.
func (p Principal) HasAnyRole(roles ...Role) bool {
	for _, role := range roles {
		if p.HasRole(role) {
			return true
		}
	}
	return false
}

// InOffice reports whether o is the principal's active office.
func (p Principal) InOffice(o Office) bool {
	return p.Office == o
}

// OfficeScoped reports whether o lies within the principal's allowed offices.
func (p Principal) OfficeScoped(o Office) bool {
	for _, allowed := range p.Offices {
		if allowed == o {
			return true
		}
	}
	return false
}

// HasFieldScope reports whether the principal carries any reviewer field scope.
func (p Principal) HasFieldScope() bool {
	return len(p.Fields) > 0
}

// FieldScoped reports whether path lies inside at least one of the principal's
// reviewer scopes. A scope covers an exact path or any child path beneath it;
// "*" covers every path. An empty scope covers nothing.
func (p Principal) FieldScoped(path string) bool {
	for _, scope := range p.Fields {
		scope = strings.TrimSpace(scope)
		if scope == "" {
			continue
		}
		if scope == "*" || path == scope {
			return true
		}
		trimmed := strings.TrimSuffix(scope, "/")
		if trimmed != "" && strings.HasPrefix(path, trimmed+"/") {
			return true
		}
	}
	return false
}

// OfficeAssigned reports whether the principal's active office is assigned and
// valid. Staff roles require an active office that lies within their allowed
// offices; a self-service principal with no active office is assigned.
func (p Principal) OfficeAssigned() bool {
	if p.Office != "" {
		return p.OfficeScoped(p.Office)
	}
	return !p.HasAnyRole(RoleMaker, RoleChecker, RoleAuditor, RoleService)
}

// CheckSeparation refuses when decider is any contributor to the work, which
// enforces that a checker never reviews or decides their own contribution.
func CheckSeparation(decider domain.PrincipalID, contributors []domain.PrincipalID) error {
	for _, c := range contributors {
		if decider == c {
			return domain.NewError(domain.CodeForbidden, "decider is a contributor")
		}
	}
	return nil
}

type principalContextKey struct{}

// WithPrincipal attaches p to ctx.
func WithPrincipal(ctx context.Context, p Principal) context.Context {
	return context.WithValue(ctx, principalContextKey{}, p)
}

// PrincipalFrom returns the principal attached to ctx.
func PrincipalFrom(ctx context.Context) (Principal, bool) {
	p, ok := ctx.Value(principalContextKey{}).(Principal)
	return p, ok
}

// Resolver resolves the signed-in principal from a request. A resolver that
// cannot authenticate returns an error; the middleware then answers 401.
type Resolver interface {
	Resolve(ctx context.Context, r *http.Request) (Principal, error)
}

// ResolverFunc adapts a function to Resolver.
type ResolverFunc func(ctx context.Context, r *http.Request) (Principal, error)

// Resolve implements Resolver.
func (f ResolverFunc) Resolve(ctx context.Context, r *http.Request) (Principal, error) {
	return f(ctx, r)
}

// Middleware resolves the principal and attaches it to the request context,
// or writes a 401 problem when the resolver fails.
func Middleware(resolver Resolver) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			p, err := resolver.Resolve(r.Context(), r)
			if err != nil {
				api.WriteProblem(w, r, api.Problem{
					Type:     api.TypeBlank,
					Title:    http.StatusText(http.StatusUnauthorized),
					Status:   http.StatusUnauthorized,
					Detail:   "authentication required",
					Instance: api.RequestID(r.Context()),
				})
				return
			}
			if !p.OfficeAssigned() {
				api.WriteProblem(w, r, api.Problem{
					Type:     api.TypeBlank,
					Title:    http.StatusText(http.StatusForbidden),
					Status:   http.StatusForbidden,
					Detail:   "principal has no assigned active office",
					Instance: api.RequestID(r.Context()),
					Errors: []api.FieldError{{
						Pointer: "/office",
						Reason:  string(domain.ReasonOfficeScope),
						Detail:  "principal has no assigned active office",
					}},
				})
				return
			}
			metadata := RequestMetadataFromHTTP(r)
			ctx := WithPrincipal(r.Context(), p)
			ctx = WithRequestMetadata(ctx, metadata)
			ctx = api.WithRequestMetadata(ctx, api.RequestMetadata{
				SessionReference: strings.TrimSpace(r.Header.Get(api.SessionReferenceHeader)),
				ClientAddress:    metadata.IPAddress,
			})
			next.ServeHTTP(w, r.WithContext(ctx))
		})
	}
}

type staticResolver struct {
	principal Principal
}

func (s staticResolver) Resolve(context.Context, *http.Request) (Principal, error) {
	return s.principal, nil
}

// NewStaticResolver returns a resolver that always yields p. It is intended
// for tests and local wiring; production authentication is out of scope.
func NewStaticResolver(p Principal) Resolver {
	return staticResolver{principal: p}
}
