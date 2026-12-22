package registration

import (
	"context"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/auth"
	"github.com/mtjikuzu/civiclevy/internal/domain"
	"github.com/mtjikuzu/civiclevy/internal/protected"
)

// ExportOwnership returns the latest approved direct BODS 0.4 statements.
func (s *Service) ExportOwnership(ctx context.Context, actor auth.Principal, requestID, tin string) (BODSExport, error) {
	return readOwnership(ctx, s, actor, requestID, tin, "ownership_export", func(tx pgx.Tx, taxpayer TaxpayerSummary) (BODSExport, error) {
		version, payload, ok, err := loadLatestOwnershipVersion(ctx, tx, taxpayer.Reference)
		if err != nil {
			return BODSExport{}, err
		}
		if !ok {
			return BODSExport{}, domain.ErrNotFound
		}
		parties, err := s.openOwnershipPayload(payload)
		if err != nil {
			return BODSExport{}, err
		}
		for i := range parties {
			parties[i].FullName = protected.Name(parties[i].FullName)
		}
		return buildBODSExport(taxpayer, version, parties), nil
	})
}

// readOwnership commits the refusal before reporting a concealed target.
// No protected result leaves the transaction if the audit write fails.
func readOwnership[T any](ctx context.Context, s *Service, actor auth.Principal, requestID, tin, reason string, read func(pgx.Tx, TaxpayerSummary) (T, error)) (T, error) {
	var result, zero T
	var denied bool
	err := s.store.WithTx(ctx, func(ctx context.Context, tx pgx.Tx) error {
		info, taxpayer, found, err := loadPartyByTIN(ctx, tx, tin)
		if err != nil {
			return err
		}
		allowed, err := s.canReadOwnership(ctx, tx, actor, info, taxpayer, found)
		if err != nil {
			return err
		}
		event := auditReadInput{requestID: requestID, purpose: purposeOwnershipRead, targetKind: refusalTargetOwnership}
		if !allowed {
			denied = true
			event.office = refusalOffice(actor)
			event.reason = refusalReasonNotFound
			return s.recordReadDenied(ctx, tx, actor, event)
		}
		result, err = read(tx, taxpayer)
		if err != nil {
			return err
		}
		event.office = info.Office
		event.target = info.Reference
		event.reason = reason
		return s.recordRead(ctx, tx, actor, event)
	})
	if err != nil {
		return zero, err
	}
	if denied {
		return zero, domain.ErrNotFound
	}
	return result, nil
}

func (s *Service) canReadOwnership(ctx context.Context, tx pgx.Tx, actor auth.Principal, info partyRecord, taxpayer TaxpayerSummary, found bool) (bool, error) {
	if !found {
		return false, nil
	}
	if actor.HasRole(auth.RoleFinancialIntelligence) {
		return hasOwnershipAuthority(ctx, tx, string(actor.ID), taxpayer.Reference, s.clock.Now())
	}
	return actor.HasAnyRole(auth.RoleChecker, auth.RoleAuditor) && s.assignmentMatches(actor, info.Office, info.segment), nil
}
