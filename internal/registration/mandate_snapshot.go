package registration

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/mtjikuzu/civiclevy/internal/domain"
)

// MandateSnapshot is the scoped registry mandate fact a module consumer needs
// to keep its own mandate view. It carries the scope and the stored revision
// so a consumer can discard older facts after bootstrapping.
type MandateSnapshot struct {
	MandateReference        string
	ClientReference         string
	RepresentativeReference string
	RepresentativePrincipal string
	Actions                 []string
	TaxTypes                []string
	ValidFrom               string
	ValidUntil              string
	State                   string
	EndedAt                 *time.Time
	Revision                int
}

func mandateSnapshotOf(m RepresentativeMandate) MandateSnapshot {
	return MandateSnapshot{
		MandateReference:        m.Reference,
		ClientReference:         m.Client,
		RepresentativeReference: m.Representative,
		RepresentativePrincipal: m.representativePrincipal,
		Actions:                 m.Actions,
		TaxTypes:                m.TaxTypes,
		ValidFrom:               m.ValidFrom,
		ValidUntil:              m.ValidUntil,
		State:                   m.State,
		EndedAt:                 m.EndedAt,
		Revision:                m.Revision,
	}
}

// MandateSnapshotForService reads one mandate's scoped snapshot for a trusted
// in-process module consumer, matching the registration snapshot path. It is
// not an HTTP route and does not apply the owner-only read rules.
func (s *Service) MandateSnapshotForService(ctx context.Context, _ string, reference string) (MandateSnapshot, error) {
	if s == nil || s.store == nil {
		return MandateSnapshot{}, errors.New("registration service store unavailable")
	}
	if reference == "" {
		return MandateSnapshot{}, domain.ErrNotFound
	}
	m, found, err := loadMandateByReference(ctx, s.store, reference, false)
	if err != nil {
		return MandateSnapshot{}, err
	}
	if !found {
		return MandateSnapshot{}, domain.ErrNotFound
	}
	return mandateSnapshotOf(m), nil
}

// MandateSnapshotsForService lists every mandate snapshot for a trusted
// in-process module consumer. A newly wired consumer bootstraps mandates that
// predate its subscription through this path.
func (s *Service) MandateSnapshotsForService(ctx context.Context, _ string) ([]MandateSnapshot, error) {
	if s == nil || s.store == nil {
		return nil, errors.New("registration service store unavailable")
	}
	rows, err := s.store.Query(ctx, mandateSelect+` ORDER BY m.reference`)
	if err != nil {
		return nil, fmt.Errorf("list mandate snapshots: %w", err)
	}
	defer rows.Close()
	out := make([]MandateSnapshot, 0)
	for rows.Next() {
		m, scanErr := scanMandate(rows)
		if scanErr != nil {
			return nil, fmt.Errorf("scan mandate snapshot: %w", scanErr)
		}
		out = append(out, mandateSnapshotOf(m))
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate mandate snapshots: %w", err)
	}
	if out == nil {
		out = make([]MandateSnapshot, 0)
	}
	return out, nil
}
