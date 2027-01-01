package filing

import (
	"context"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/domain"
	"github.com/mtjikuzu/civiclevy/internal/store"
)

// DeliverySubjects checks the registration and any supplied taxpayer facts.
// Events without a ready registration have no staff recovery authority.
func DeliverySubjects(ctx context.Context, db store.DBTX, subject, eventID string) ([]domain.OfficeSubject, error) {
	rows, err := db.Query(ctx, `
		SELECT o.event_id,r.registration_reference,r.taxpayer_reference,r.tax_type
		FROM filing.outbox o JOIN filing.registration_view r
		  ON r.registration_reference=COALESCE(o.data->>'registration_reference',o.subject)
		WHERE ($1='' OR o.subject=$1) AND ($2='' OR o.event_id=$2)
		  AND r.view_state='ready' AND r.taxpayer_reference<>'' AND r.tax_type<>''
		  AND r.taxpayer_reference=COALESCE(o.data->>'taxpayer_reference',r.taxpayer_reference)
		  AND r.tax_type=COALESCE(o.data->>'tax_type',r.tax_type)
		  AND NOT EXISTS (SELECT FROM filing.registration_view other
		                  WHERE other.registration_reference=o.subject AND other.registration_reference<>r.registration_reference)`, subject, eventID)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowToStructByPos[domain.OfficeSubject])
}

// HandoffSubjects maps replies to the immutable registration of the original
// Filing request, including while the receiver is still awaiting that reply.
func HandoffSubjects(ctx context.Context, db store.DBTX, links map[string]string) ([]domain.OfficeSubject, error) {
	var ids, refs []string
	for id, ref := range links {
		ids = append(ids, id)
		refs = append(refs, ref)
	}
	rows, err := db.Query(ctx, `
		SELECT e.id,h.registration_reference,r.taxpayer_reference,r.tax_type
		FROM unnest($1::text[], $2::text[]) e(id,ref)
		JOIN filing.liability_handoff h ON h.reference=e.ref
		JOIN filing.tax_return t ON t.reference=h."return" AND t.registration_reference=h.registration_reference
		JOIN filing.registration_view r ON r.registration_reference=h.registration_reference
		WHERE r.view_state='ready' AND r.taxpayer_reference<>'' AND r.tax_type<>''`, ids, refs)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowToStructByPos[domain.OfficeSubject])
}
