package registration

import (
	"errors"
	"testing"
	"time"

	"github.com/mtjikuzu/civiclevy/internal/domain"
)

func TestPaymentExtensionRequiresOwnerOrCurrentMandate(t *testing.T) {
	t.Parallel()
	f := delegatedClient(t, "request_extension")
	check := func(id domain.PrincipalID, taxType string, want error) {
		t.Helper()
		err := f.svc.AuthorizePaymentExtension(t.Context(), id, f.client.Taxpayer.Reference, taxType)
		if !errors.Is(err, want) {
			t.Fatalf("access for %s to %s: %v, want %v", id, taxType, err, want)
		}
	}
	check("principal-owner", "vat", nil)
	check("unrelated", "vat", domain.ErrNotFound)
	check(f4aRepresentativePrincipal, "vat", nil)
	check(f4aRepresentativePrincipal, "income_tax", domain.ErrForbidden)
	f.clock.Set(time.Date(2026, 7, 1, 0, 0, 0, 0, time.UTC))
	check(f4aRepresentativePrincipal, "vat", domain.ErrForbidden)
}
