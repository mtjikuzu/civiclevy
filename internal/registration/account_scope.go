package registration

import (
	"context"
	"errors"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/auth"
	"github.com/mtjikuzu/civiclevy/internal/domain"
	"github.com/mtjikuzu/civiclevy/internal/registration/assignment"
)

// AccountScopeForService resolves current ownership and only this caller's
// mandates. A suspended representative cannot act on an accepted mandate.
func (s *Service) AccountScopeForService(ctx context.Context, taxpayer string, actor domain.PrincipalID) (domain.PrincipalID, []MandateSnapshot, error) {
	var owner domain.PrincipalID
	err := s.store.QueryRow(ctx, `SELECT p.owner FROM taxpayer t JOIN party p ON p.reference=t.party WHERE t.reference=$1`, taxpayer).Scan(&owner)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", nil, nil
	}
	if err != nil || owner == actor {
		return owner, nil, err
	}
	mandates, err := loadMandatesForClient(ctx, s.store, taxpayer)
	if err != nil {
		return "", nil, err
	}
	var allowed []MandateSnapshot
	for _, m := range mandates {
		if m.representativePrincipal == string(actor) && m.RepresentativeRoleState == RepresentativeStateVerified {
			allowed = append(allowed, mandateSnapshotOf(m))
		}
	}
	return owner, allowed, nil
}

// AccountOfficeForService returns the assignment committed by transfer
// acceptance, regardless of the recording cutoff of the requested balance.
func (s *Service) AccountOfficeForService(ctx context.Context, taxpayer string) (auth.Office, error) {
	if s == nil || s.store == nil {
		return "", domain.ErrUnavailable
	}
	var office auth.Office
	err := s.store.QueryRow(ctx, `SELECT p.office FROM taxpayer t
		JOIN party p ON p.reference=t.party WHERE t.reference=$1`, taxpayer).Scan(&office)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", nil
	}
	return office, err
}

// AssignedSubjectsForService exposes the same assignment check to service clients.
func (s *Service) AssignedSubjectsForService(ctx context.Context, office string, subjects []domain.OfficeSubject) ([]string, error) {
	if s == nil || s.store == nil {
		return nil, domain.ErrUnavailable
	}
	return assignment.Subjects(ctx, s.store, office, subjects)
}
