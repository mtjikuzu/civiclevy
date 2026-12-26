package wiring

import (
	"context"
	"slices"
	"testing"

	"github.com/mtjikuzu/civiclevy/internal/domain"
	"github.com/mtjikuzu/civiclevy/internal/registration"
)

func TestAccountScopePreservesMandateRestrictions(t *testing.T) {
	t.Parallel()
	m := registration.MandateSnapshot{
		RepresentativePrincipal: "agent", ClientReference: "client", State: "accepted", Actions: []string{"read_account"},
		TaxTypes: []string{"vat"}, ValidFrom: "2026-04-01", ValidUntil: "2026-05-01",
	}
	lookup := AccountScope(func(_ context.Context, client string, actor domain.PrincipalID) (domain.PrincipalID, []registration.MandateSnapshot, error) {
		if client != m.ClientReference || string(actor) != m.RepresentativePrincipal {
			t.Fatal("incorrect registry scope")
		}
		return "owner", []registration.MandateSnapshot{m}, nil
	})
	owner, grants, err := lookup(t.Context(), "client", "agent")
	if err != nil || owner != "owner" || len(grants) != 1 {
		t.Fatalf("scope = %s %+v, %v", owner, grants, err)
	}
	g := grants[0]
	if g.Client != m.ClientReference || string(g.Representative) != m.RepresentativePrincipal || g.State != m.State ||
		g.ValidFrom != m.ValidFrom || g.ValidUntil != m.ValidUntil || !slices.Equal(g.Actions, m.Actions) || !slices.Equal(g.TaxTypes, m.TaxTypes) {
		t.Fatalf("translated mandate = %+v", g)
	}
}
