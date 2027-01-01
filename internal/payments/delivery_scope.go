package payments

import (
	"context"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/domain"
	"github.com/mtjikuzu/civiclevy/internal/store"
)

// DeliverySubjects combines payment targets with plan and refund ownership.
// A conflict between the message and the source record hides the whole event.
func DeliverySubjects(ctx context.Context, db store.DBTX, subject, eventID string) ([]domain.OfficeSubject, error) {
	rows, err := db.Query(ctx, `
		SELECT o.event_id,COALESCE(f.reg,''),COALESCE(f.taxpayer,''),COALESCE(f.kind,'')
		FROM payments.outbox o
		LEFT JOIN payments.plan pl ON pl.reference=COALESCE(o.data->>'plan_reference',o.data#>>'{target,plan_reference}')
		LEFT JOIN payments.refund_claim rc ON rc.reference=o.data->>'refund_reference'
		LEFT JOIN payments.liability_fact l ON l.liability_reference=o.data#>>'{target,liability_reference}'
		CROSS JOIN LATERAL (
			SELECT min(reg) reg,min(taxpayer) taxpayer,min(kind) kind
			FROM (VALUES (o.data#>>'{target,registration_reference}',NULL,o.data#>>'{target,tax_type}',NULL),
			             (o.data->>'registration_reference',o.data->>'taxpayer_reference',o.data->>'tax_type',o.data->>'account_reference'),
			             (pl.registration_reference,pl.taxpayer_reference,pl.tax_type,pl.account_reference),
			             (rc.registration_reference,rc.taxpayer,rc.tax_type,rc.account_reference),
			             (l.registration_reference,NULL,l.tax_type,l.account_reference)) facts(reg,taxpayer,kind,account)
			HAVING count(DISTINCT reg)<=1 AND count(DISTINCT taxpayer)<=1
			   AND count(DISTINCT kind)<=1 AND count(DISTINCT account)<=1
		) f
		WHERE ($1='' OR o.subject=$1) AND ($2='' OR o.event_id=$2)
		  AND (f.reg IS NOT NULL OR f.taxpayer IS NOT NULL)
		  AND (o.data->>'plan_reference'=o.data#>>'{target,plan_reference}') IS NOT FALSE
		  AND (o.data#>>'{target,liability_reference}' IS NULL OR l.liability_reference IS NOT NULL)
		  AND (o.data#>>'{target,plan_reference}' IS NULL OR pl.reference IS NOT NULL)`, subject, eventID)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowToStructByPos[domain.OfficeSubject])
}
