package registration

import (
	"context"

	"github.com/mtjikuzu/civiclevy/internal/domain"
)

// AuthorizePaymentExtension checks the live owner or mandate for Accounting.
// An account read grant alone cannot authorize a payment date change.
func (s *Service) AuthorizePaymentExtension(ctx context.Context, actor domain.PrincipalID, taxpayer, taxType string) error {
	var owner bool
	err := s.store.QueryRow(ctx, `SELECT EXISTS (SELECT FROM taxpayer t JOIN party p ON p.reference=t.party
        WHERE t.reference=$1 AND p.owner=$2)`, taxpayer, actor).Scan(&owner)
	if err != nil || owner {
		return err
	}
	mandates, err := loadMandatesForClient(ctx, s.store, taxpayer)
	if err != nil {
		return err
	}
	scope := delegation{Action: "request_extension", Types: []string{taxType}}
	denied := domain.ErrNotFound
	for _, m := range mandates {
		if m.representativePrincipal != string(actor) {
			continue
		}
		if s.permitsDelegation(m, scope, s.clock.Now()) {
			return nil
		}
		denied = domain.NewForbidden(domain.ReasonMandateActionMissing, "/mandate", "The mandate does not cover this payment extension.")
	}
	return denied
}
