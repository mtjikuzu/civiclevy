package accounting

import (
	"context"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/domain"
)

// AccountBalanceChanged reports cumulative taxpayer lines through one revision.
type AccountBalanceChanged struct {
	domain.PayloadSchema
	AccountReference      string `json:"account_reference"`
	RegistrationReference string `json:"registration_reference"`
	TaxpayerReference     string `json:"taxpayer_reference"`
	TaxType               string `json:"tax_type"`
	Currency              string `json:"currency"`
	Revision              int    `json:"revision"`
	Debit                 string `json:"debit"`
	Credit                string `json:"credit"`
	AvailableCredit       string `json:"available_credit"`
	JournalReference      string `json:"journal_reference"`
	Cause                 string `json:"cause"`
}

// Schema identifies the versioned balance payload for the Accounting outbox.
func (b AccountBalanceChanged) Schema() domain.PayloadSchema { return b.PayloadSchema }

type balanceEvent struct {
	SpecVersion string                `json:"specversion"`
	ID          string                `json:"id"`
	Source      string                `json:"source"`
	Type        string                `json:"type"`
	Subject     string                `json:"subject"`
	Time        time.Time             `json:"time"`
	Sequence    int                   `json:"sequence"`
	Revision    int                   `json:"revision"`
	Data        AccountBalanceChanged `json:"data"`
}

func publishBalanceChanges(ctx context.Context, tx pgx.Tx, j postedJournal, scale int) error {
	// The new links select each touched taxpayer once, excluding the general
	// chain. Follow that account's indexed history while its lock is held.
	rows, err := tx.Query(ctx, `
		SELECT a.account_reference, a.registration_reference, a.taxpayer_reference,
		       a.tax_type, a.currency, current_link.revision,
		       coalesce(sum(l.amount_minor) FILTER (WHERE l.side = 'debit'), 0)::bigint,
		       coalesce(sum(l.amount_minor) FILTER (WHERE l.side = 'credit'), 0)::bigint,
		       (SELECT coalesce(sum(b.reserved_minor),0)::bigint FROM credit c
		          JOIN credit_balance b ON b.credit_id=c.id WHERE c.account_id=a.id),
		       CASE WHEN count(DISTINCT e.kind) FILTER (WHERE e.journal_id = $1) = 1
		            THEN min(e.kind) FILTER (WHERE e.journal_id = $1) ELSE 'mixed' END,
		       nextval('outbox_sequence_seq')
		  FROM account_chain current_link
		  JOIN taxpayer_account a ON a.id = current_link.account_id
		  JOIN account_chain history ON history.account_id = a.id AND history.revision <= current_link.revision
		  JOIN ledger_entry e ON e.journal_id = history.journal_id
		  JOIN ledger_line l ON l.entry_id = e.id AND l.account_id = a.id
		 WHERE current_link.journal_id = $1
		 GROUP BY a.id, current_link.revision
		 ORDER BY a.account_reference COLLATE "C"`, j.ID)
	if err != nil {
		return err
	}
	events, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (balanceEvent, error) {
		return readBalanceEvent(row, j, scale)
	})
	if err != nil || len(events) == 0 {
		return err
	}
	var batch pgx.Batch
	for _, event := range events {
		batch.Queue(`INSERT INTO accounting.outbox
			(event_id, specversion, event_type, source, subject, revision, sequence, event_time, data, envelope)
			VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10)`, event.ID, event.SpecVersion, event.Type, event.Source,
			event.Subject, event.Revision, event.Sequence, event.Time, event.Data, event)
	}
	return tx.SendBatch(ctx, &batch).Close()
}

func readBalanceEvent(row pgx.CollectableRow, j postedJournal, scale int) (balanceEvent, error) {
	b := AccountBalanceChanged{PayloadSchema: domain.VersionOne("AccountBalanceChanged"), JournalReference: j.Reference}
	var debit, credit, reserved int64
	var sequence int
	if err := row.Scan(&b.AccountReference, &b.RegistrationReference, &b.TaxpayerReference,
		&b.TaxType, &b.Currency, &b.Revision, &debit, &credit, &reserved, &b.Cause, &sequence); err != nil {
		return balanceEvent{}, err
	}
	balance := creditBalance(debit, credit, reserved)
	for _, amount := range []struct {
		minor int64
		field *string
	}{{debit, &b.Debit}, {credit, &b.Credit}, {balance.AvailableMinor, &b.AvailableCredit}} {
		money, err := domain.NewMoney(b.Currency, scale, amount.minor)
		if err != nil {
			return balanceEvent{}, err
		}
		*amount.field = money.String()
	}
	return balanceEvent{
		SpecVersion: "1.0", Source: "urn:civiclevy:accounting", Type: "io.civiclevy.accounting.account_balance_changed",
		ID:      fmt.Sprintf("account-balance-changed:%s:%d", b.AccountReference, b.Revision),
		Subject: b.AccountReference, Revision: b.Revision, Sequence: sequence, Time: j.RecordedAt, Data: b,
	}, nil
}
