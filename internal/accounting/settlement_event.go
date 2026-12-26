package accounting

import (
	"context"
	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/domain"
)

// LiabilitySettlementChanged is the complete payment order input at an account revision.
type LiabilitySettlementChanged struct {
	domain.PayloadSchema
	LiabilityReference    string            `json:"liability_reference"`
	AccountReference      string            `json:"account_reference"`
	RegistrationReference string            `json:"registration_reference"`
	TaxType               string            `json:"tax_type"`
	Currency              string            `json:"currency"`
	Origin                string            `json:"origin"`
	PeriodStart           string            `json:"period_start"`
	PeriodEnd             string            `json:"period_end"`
	DueDate               string            `json:"due_date"`
	Settlement            string            `json:"settlement"`
	OpenByComponent       map[string]string `json:"open_by_component"`
	Revision              int               `json:"revision"`
}

// Schema identifies the versioned settlement payload for the Accounting outbox.
func (s LiabilitySettlementChanged) Schema() domain.PayloadSchema { return s.PayloadSchema }

type settlementEvent = accountingEvent[LiabilitySettlementChanged]

func publishSettlementChanges(ctx context.Context, tx pgx.Tx, j postedJournal, created []int64, scale int) error {
	// The projection already includes every line. Subtract this journal's
	// net movement per component to compare with the previous open amount.
	// UNION includes newly created nil liabilities and deduplicates changes.
	rows, err := tx.Query(ctx, `
		WITH movement AS (
			SELECT liability_id, component,
			       sum(CASE side WHEN 'debit' THEN amount_minor ELSE -amount_minor END) AS delta
			  FROM ledger_entry e JOIN ledger_line l ON l.entry_id=e.id
			 WHERE e.journal_id=$1 AND l.liability_id IS NOT NULL
			 GROUP BY liability_id, component
		), changed AS (
			SELECT liability_id FROM movement JOIN liability_balance USING (liability_id, component)
			 WHERE greatest(debit_minor-credit_minor,0) <> greatest(debit_minor-credit_minor-delta,0)
			UNION SELECT unnest($2::bigint[])
		)
		SELECT l.liability_reference, a.account_reference, a.registration_reference, a.tax_type,
		       a.currency, l.origin, l.period_start::text, l.period_end::text,
		       (SELECT due_on::text FROM liability_due_date WHERE liability_id=l.id
		        ORDER BY recorded_at DESC, id DESC LIMIT 1),
		       l.settlement, a.revision, nextval('outbox_sequence_seq'),
		       (SELECT jsonb_object_agg(component, greatest(debit_minor-credit_minor,0))
		          FROM liability_balance WHERE liability_id=l.id)
		  FROM changed c JOIN liability l ON l.id=c.liability_id
		  JOIN taxpayer_account a ON a.id=l.account_id
		 ORDER BY l.id`, j.ID, created)
	if err != nil {
		return err
	}
	events, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (settlementEvent, error) {
		return readSettlementEvent(row, j, scale)
	})
	if err != nil {
		return err
	}
	return appendPostingEvents(ctx, tx, events)
}

func readSettlementEvent(row pgx.CollectableRow, j postedJournal, scale int) (settlementEvent, error) {
	s := LiabilitySettlementChanged{PayloadSchema: domain.VersionOne("LiabilitySettlementChanged")}
	var minor map[string]int64
	var sequence int
	err := row.Scan(&s.LiabilityReference, &s.AccountReference, &s.RegistrationReference, &s.TaxType,
		&s.Currency, &s.Origin, &s.PeriodStart, &s.PeriodEnd, &s.DueDate, &s.Settlement,
		&s.Revision, &sequence, &minor)
	if err != nil {
		return settlementEvent{}, err
	}
	if len(minor) == 0 {
		minor = map[string]int64{"TAXLB": 0}
	}
	s.OpenByComponent = make(map[string]string, len(minor))
	for component, value := range minor {
		amount, err := domain.NewMoney(s.Currency, scale, value)
		if err != nil {
			return settlementEvent{}, err
		}
		s.OpenByComponent[component] = amount.String()
	}
	return settlementEvent{
		SpecVersion: cloudEventsVersion, Source: accountingSource, Type: "io.civiclevy.accounting.liability_settlement_changed",
		ID:      fmt.Sprintf("liability-settlement-changed:%s:%d", s.LiabilityReference, s.Revision),
		Subject: s.LiabilityReference, Revision: s.Revision, Sequence: sequence, Time: j.RecordedAt, Data: s,
	}, nil
}
