package registration

import (
	"testing"

	"github.com/mtjikuzu/civiclevy/internal/domain"
)

func TestAccountScopeUsesCurrentRepresentativeRole(t *testing.T) {
	t.Parallel()
	scene := e8fNewScene(t, 1)
	m := scene.mandates[0]
	lookup := scene.s.svc.AccountScopeForService
	check := func(client string, actor domain.PrincipalID, want int) {
		t.Helper()
		owner, grants, err := lookup(t.Context(), client, actor)
		if err != nil || len(grants) != want || (client == m.Client && owner != domain.PrincipalID(m.GrantedBy)) {
			t.Fatalf("scope of %s for %s = %s %+v, %v", actor, client, owner, grants, err)
		}
	}
	check("unknown", f4aRepresentativePrincipal, 0)
	check(m.Client, domain.PrincipalID(m.GrantedBy), 0)
	check(m.Client, "unrelated", 0)
	check(m.Client, f4aRepresentativePrincipal, 1)
	e8fChange(t, scene.s, scene.rep.Taxpayer.TIN, scene.agent, RepresentativeStateSuspended, "under review")
	check(m.Client, f4aRepresentativePrincipal, 0)
}

func TestAccountOfficeUsesCurrentAssignment(t *testing.T) {
	t.Parallel()
	scene := e8fNewScene(t, 1)
	if office, err := (&Service{}).AccountOfficeForService(t.Context(), "unknown"); err == nil || office != "" {
		t.Fatalf("unavailable Registry office = %q, %v", office, err)
	}
	lookup := scene.s.svc.AccountOfficeForService
	if office, err := lookup(t.Context(), scene.mandates[0].Client); err != nil || office != "A" {
		t.Fatalf("client office = %q, %v", office, err)
	}
	if office, err := lookup(t.Context(), "unknown"); err != nil || office != "" {
		t.Fatalf("unknown client office = %q, %v", office, err)
	}
}

func TestAssignedSubjectsRejectsIncompleteAndMixedLinks(t *testing.T) {
	t.Parallel()
	scene := e8fNewScene(t, 1)
	subjects := []domain.OfficeSubject{
		{Reference: "actual", Taxpayer: scene.mandates[0].Client},
		{Reference: "mixed", Taxpayer: scene.mandates[0].Client},
		{Reference: "mixed", Taxpayer: scene.rep.Taxpayer.Reference},
		{Reference: "missing", Taxpayer: scene.mandates[0].Client, Registration: "missing"},
	}
	got, err := scene.s.svc.AssignedSubjectsForService(t.Context(), "A", subjects)
	if err != nil || len(got) != 1 || got[0] != "actual" {
		t.Fatalf("assigned subjects=%v, %v", got, err)
	}
	if _, err := (&Service{}).AssignedSubjectsForService(t.Context(), "A", subjects); err == nil {
		t.Fatal("missing registry allowed")
	}
}
