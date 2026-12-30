package payments

import (
	"context"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/domain"
	"github.com/mtjikuzu/civiclevy/internal/store"
)

const (
	payoutAccountLinkColumns = `reference, account_reference, account_identifier_index,
		taxpayer, state, recorded_by, recorded_office, recorded_at,
		COALESCE(approved_by, ''), approved_at, revision`
	livePayoutAccountStates = `('rejected', 'failed', 'superseded')`

	countSharedPayoutTaxpayersSQL = `SELECT count(*) FROM (
		SELECT a.taxpayer FROM payments.payout_account a
		WHERE a.account_identifier_index = $1
		  AND a.state NOT IN ` + livePayoutAccountStates + `
		UNION
		SELECT $2::text
	) shared
	WHERE NOT EXISTS (
		SELECT FROM payments.payout_account_link l
		WHERE l.account_identifier_index = $1
		  AND l.taxpayer = shared.taxpayer
		  AND l.state = 'approved'
	)`
)

type payoutAccountLinkRecord struct {
	Reference              string
	AccountReference       string
	AccountIdentifierIndex string
	Taxpayer               string
	State                  string
	RecordedBy             domain.PrincipalID
	RecordedOffice         string
	RecordedAt             time.Time
	ApprovedBy             domain.PrincipalID
	ApprovedAt             *time.Time
	Revision               int
}

func lockPayoutIndex(ctx context.Context, tx pgx.Tx, index string) error {
	_, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtextextended($1,0))`,
		"payments.payout_account_index:"+index)
	return err
}

func countSharedPayoutTaxpayers(ctx context.Context, db store.DBTX,
	index, taxpayer string,
) (int, error) {
	var count int
	err := db.QueryRow(ctx, countSharedPayoutTaxpayersSQL, index, taxpayer).Scan(&count)
	return count, err
}

func loadPayoutAccountIndex(ctx context.Context, tx pgx.Tx, reference string) (string, error) {
	var index string
	err := tx.QueryRow(ctx, `SELECT account_identifier_index FROM payments.payout_account
		WHERE reference = $1 FOR SHARE`, reference).Scan(&index)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", domain.ErrNotFound
	}
	return index, err
}

func insertPayoutAccountLinks(ctx context.Context, tx pgx.Tx,
	reference, accountReference, index string, taxpayers []string,
	record payoutAccountLinkRecord,
) error {
	for _, taxpayer := range taxpayers {
		_, err := tx.Exec(ctx, `INSERT INTO payments.payout_account_link
			(reference, account_reference, account_identifier_index, taxpayer,
			 state, recorded_by, recorded_office, recorded_at, revision)
			VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9)`,
			reference, accountReference, index, taxpayer, record.State,
			record.RecordedBy, record.RecordedOffice, record.RecordedAt, record.Revision)
		if err != nil {
			return err
		}
	}
	return nil
}

func scanPayoutAccountLink(row pgx.Row) (payoutAccountLinkRecord, error) {
	var record payoutAccountLinkRecord
	err := row.Scan(&record.Reference, &record.AccountReference,
		&record.AccountIdentifierIndex, &record.Taxpayer, &record.State,
		&record.RecordedBy, &record.RecordedOffice, &record.RecordedAt,
		&record.ApprovedBy, &record.ApprovedAt, &record.Revision)
	return record, err
}

func lockPayoutAccountLinks(ctx context.Context, tx pgx.Tx,
	reference string,
) ([]payoutAccountLinkRecord, error) {
	rows, err := tx.Query(ctx, `SELECT `+payoutAccountLinkColumns+`
		FROM payments.payout_account_link
		WHERE reference = $1 ORDER BY taxpayer FOR UPDATE`, reference)
	if err != nil {
		return nil, err
	}
	records, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (payoutAccountLinkRecord, error) {
		return scanPayoutAccountLink(row)
	})
	if err != nil {
		return nil, err
	}
	if len(records) == 0 {
		return nil, domain.ErrNotFound
	}
	return records, nil
}

func loadPayoutAccountLinks(ctx context.Context, db store.DBTX,
	reference string,
) ([]payoutAccountLinkRecord, error) {
	rows, err := db.Query(ctx, `SELECT `+payoutAccountLinkColumns+`
		FROM payments.payout_account_link
		WHERE reference = $1 ORDER BY taxpayer`, reference)
	if err != nil {
		return nil, err
	}
	records, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (payoutAccountLinkRecord, error) {
		return scanPayoutAccountLink(row)
	})
	if err != nil {
		return nil, err
	}
	if len(records) == 0 {
		return nil, domain.ErrNotFound
	}
	return records, nil
}

func approvePayoutAccountLinks(ctx context.Context, tx pgx.Tx,
	reference string, actor domain.PrincipalID, at time.Time,
) error {
	tag, err := tx.Exec(ctx, `UPDATE payments.payout_account_link
		SET state = 'approved', approved_by = $2, approved_at = $3,
		    revision = revision + 1
		WHERE reference = $1 AND state = 'pending'`, reference, actor, at)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return payoutAccountLinkClosed()
	}
	return nil
}
