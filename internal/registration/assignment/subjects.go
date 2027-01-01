// Package assignment publishes current Registry office checks for service reads.
package assignment

import (
	"context"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/domain"
	"github.com/mtjikuzu/civiclevy/internal/store"
)

// Subjects checks all source links against one live Registry snapshot.
// A missing registration cannot fall back to the supplied taxpayer. Multiple
// links for a record must agree on a single taxpayer and all must resolve.
func Subjects(ctx context.Context, db store.DBTX, office string, subjects []domain.OfficeSubject) ([]string, error) {
	if len(subjects) == 0 || office == "" {
		return nil, nil
	}
	refs, registrations := make([]string, len(subjects)), make([]string, len(subjects))
	taxpayers, types := make([]string, len(subjects)), make([]string, len(subjects))
	for i, s := range subjects {
		refs[i], registrations[i], taxpayers[i], types[i] = s.Reference, s.Registration, s.Taxpayer, s.TaxType
	}
	rows, err := db.Query(ctx, `
		SELECT s.ref FROM unnest($1::text[], $2::text[], $3::text[], $4::text[]) s(ref,registration,taxpayer,tax_type)
		LEFT JOIN registry.type_registration r ON r.reference=s.registration
		LEFT JOIN registry.taxpayer t ON t.reference=CASE WHEN s.registration='' THEN s.taxpayer ELSE r.taxpayer END
		LEFT JOIN registry.party p ON p.reference=t.party
		GROUP BY s.ref
		HAVING count(DISTINCT t.reference)=1 AND bool_and(COALESCE(
			p.office=$5 AND (s.taxpayer='' OR s.taxpayer=t.reference)
			AND (s.registration='' OR s.tax_type='' OR r.type=s.tax_type),false))`,
		refs, registrations, taxpayers, types, office)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowTo[string])
}
