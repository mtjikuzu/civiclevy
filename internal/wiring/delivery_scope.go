package wiring

import (
	"context"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/accounting"
	"github.com/mtjikuzu/civiclevy/internal/delivery"
	"github.com/mtjikuzu/civiclevy/internal/domain"
	"github.com/mtjikuzu/civiclevy/internal/filing"
	"github.com/mtjikuzu/civiclevy/internal/registration/assignment"
	"github.com/mtjikuzu/civiclevy/internal/store"
)

type subjectLookup func(context.Context, store.DBTX, string, string) ([]domain.OfficeSubject, error)

// Both status filters and exact-letter recovery use the source's identity
// query followed by a single current assignment check under the Registry role.
func currentOfficeScope(lookup subjectLookup) delivery.OfficeScope {
	return func(ctx context.Context, tx pgx.Tx, registry store.DBTX, f delivery.ScopeFilter) ([]string, error) {
		subjects, err := lookup(ctx, tx, f.Subject, f.EventID)
		if err != nil {
			return nil, err
		}
		return assignment.Subjects(ctx, registry, f.Office, subjects)
	}
}

func accountingSubjects(filingStore *store.Store) subjectLookup {
	return func(ctx context.Context, db store.DBTX, subject, eventID string) ([]domain.OfficeSubject, error) {
		owners, err := accounting.DeliverySubjects(ctx, db, subject, eventID)
		if err != nil || filingStore == nil {
			return owners, err
		}
		links, err := accounting.DeliveryHandoffs(ctx, db, subject, eventID)
		if err != nil || len(links) == 0 {
			return owners, err
		}
		var replies []domain.OfficeSubject
		err = filingStore.WithTx(ctx, func(ctx context.Context, tx pgx.Tx) error {
			if err := delivery.ShareSnapshot(ctx, db, tx); err != nil {
				return err
			}
			var err error
			replies, err = filing.HandoffSubjects(ctx, tx, links)
			return err
		})
		return append(owners, replies...), err
	}
}

// Simulated sources have no staff recovery grant. Their letters remain
// available to the trusted dispatcher by event ID and destination.
func systemOnlyScope(context.Context, pgx.Tx, store.DBTX, delivery.ScopeFilter) ([]string, error) {
	return nil, nil
}
