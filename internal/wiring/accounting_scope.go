package wiring

import (
	"context"
	"log/slog"

	"github.com/mtjikuzu/civiclevy/internal/accounting"
	"github.com/mtjikuzu/civiclevy/internal/auth"
	"github.com/mtjikuzu/civiclevy/internal/domain"
	"github.com/mtjikuzu/civiclevy/internal/registration"
)

// AccountScope adapts current registry facts for Accounting self-service reads.
func AccountScope(lookup func(context.Context, string, domain.PrincipalID) (domain.PrincipalID, []registration.MandateSnapshot, error)) accounting.ScopeLookup {
	return func(ctx context.Context, taxpayer string, actor domain.PrincipalID) (domain.PrincipalID, []accounting.AccountMandate, error) {
		owner, snapshots, err := lookup(ctx, taxpayer, actor)
		mandates := make([]accounting.AccountMandate, len(snapshots))
		for i, m := range snapshots {
			mandates[i] = accounting.AccountMandate{
				Representative: domain.PrincipalID(m.RepresentativePrincipal), Client: m.ClientReference, State: m.State,
				ValidFrom: m.ValidFrom, ValidUntil: m.ValidUntil, Actions: m.Actions, TaxTypes: m.TaxTypes,
			}
		}
		return owner, mandates, err
	}
}

// AccountOffice checks the live assignment even when delivery is delayed.
func AccountOffice(registry *registration.Service, logger *slog.Logger) accounting.OfficeLookup {
	return func(ctx context.Context, taxpayer string, projected auth.Office) (auth.Office, error) {
		current, err := registry.AccountOfficeForService(ctx, taxpayer)
		if logger != nil && err == nil && current != "" && current != projected {
			logger.WarnContext(ctx, "Accounting office projection differs from Registry")
		}
		return current, err
	}
}
