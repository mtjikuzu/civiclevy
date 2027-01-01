package accounting

import (
	"context"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/accountingcontract"
	"github.com/mtjikuzu/civiclevy/internal/domain"
	"github.com/mtjikuzu/civiclevy/internal/store"
)

// DeliverySubjects resolves account-backed replies. Local views corroborate
// identity only. Their office can lag an accepted transfer. Replies without a
// taxpayer link (including suspense and generic refusals) stay system-only.
func DeliverySubjects(ctx context.Context, db store.DBTX, subject, eventID string) ([]domain.OfficeSubject, error) {
	rows, err := db.Query(ctx, `
		SELECT o.event_id,r.registration_reference,r.taxpayer_reference,r.tax_type
		FROM accounting.outbox o
		LEFT JOIN accounting.liability l ON l.liability_reference=o.subject
		LEFT JOIN accounting.plan_marker m ON m.plan_reference=o.data->>'plan_reference'
		LEFT JOIN accounting.refund_payable p ON p.refund_reference=o.data->>'refund_reference'
		JOIN accounting.taxpayer_account a ON a.id=COALESCE(l.account_id,m.account_id,p.account_id,
			(SELECT id FROM accounting.taxpayer_account WHERE account_reference=o.data->>'account_reference'))
		JOIN accounting.registration_view r USING (registration_reference,tax_type,taxpayer_reference)
		WHERE ($1='' OR o.subject=$1) AND ($2='' OR o.event_id=$2)
		  AND o.event_type NOT IN ($3,$4,$5)
		  AND (o.data->>'liability_reference' IS NULL OR l.liability_reference=o.data->>'liability_reference')
		  AND (l.id IS NULL OR l.account_id=a.id)
		  AND (m.account_id IS NULL OR m.account_id=a.id)
		  AND (p.account_id IS NULL OR p.account_id=a.id)
		  AND a.account_reference=COALESCE(o.data->>'account_reference',a.account_reference)
		  AND r.registration_reference=COALESCE(o.data->>'registration_reference',r.registration_reference)
		  AND r.tax_type=COALESCE(o.data->>'tax_type',r.tax_type)
		  AND r.taxpayer_reference=COALESCE(o.data->>'taxpayer_reference',r.taxpayer_reference)
		UNION ALL
		SELECT event_id,'',data->>'taxpayer_reference','' FROM accounting.outbox
		WHERE ($1='' OR subject=$1) AND ($2='' OR event_id=$2) AND event_type=$5
		  AND data->>'taxpayer_reference'<>'' AND NOT data ?| ARRAY['account_reference','registration_reference']`, subject, eventID,
		accountingcontract.EventType(accountingcontract.ActionLiabilityHandoffAcknowledged),
		accountingcontract.EventType(accountingcontract.ActionLiabilityHandoffRefused),
		accountingcontract.EventType("statement_issued"))
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowToStructByPos[domain.OfficeSubject])
}

// DeliveryHandoffs identifies replies to Filing's handoffs. An acknowledgement
// must name the journal that Accounting actually posted for that instruction.
// Refusals have no journal. A conflicting handoff key is never authoritative.
func DeliveryHandoffs(ctx context.Context, db store.DBTX, subject, eventID string) (map[string]string, error) {
	rows, err := db.Query(ctx, `
		SELECT o.event_id,o.subject FROM accounting.outbox o
		LEFT JOIN accounting.instruction i ON i.source=$3 AND i.message=$4 AND i.reference=o.subject
		LEFT JOIN accounting.ledger_journal j ON j.id=i.journal_id
		WHERE ($1='' OR o.subject=$1) AND ($2='' OR o.event_id=$2)
		  AND o.subject=o.data->>'handoff_reference'
		  AND NOT o.data ?| ARRAY['account_reference','registration_reference','taxpayer_reference']
		  AND ((o.event_type=$5 AND j.journal_reference=o.data->>'journal_reference')
		    OR (o.event_type=$6 AND i.reference IS NULL AND o.data->>'reason'<>$7))`,
		subject, eventID, handoffSource, handoffMessage,
		accountingcontract.EventType(accountingcontract.ActionLiabilityHandoffAcknowledged),
		accountingcontract.EventType(accountingcontract.ActionLiabilityHandoffRefused), handoffRefusalHandoffReference)
	if err != nil {
		return nil, err
	}
	links := make(map[string]string)
	var id, ref string
	_, err = pgx.ForEachRow(rows, []any{&id, &ref}, func() error { links[id] = ref; return nil })
	return links, err
}
