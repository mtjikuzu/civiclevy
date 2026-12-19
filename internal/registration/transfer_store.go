package registration

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/mtjikuzu/civiclevy/internal/store"
)

const transferCaseSelect = `SELECT reference, taxpayer, party, from_office, to_office,
       from_segment, to_segment, trigger_source, state, district_verified,
       company_verified, source_key, destination_country, destination_region,
       reason, revision, created_at, updated_at
FROM transfer_case`

func scanTransferCase(scanner rowScanner) (TransferCase, error) {
	var c TransferCase
	err := scanner.Scan(&c.Reference, &c.Taxpayer, &c.Party, &c.FromOffice, &c.ToOffice,
		&c.FromSegment, &c.ToSegment, &c.TriggerSource, &c.State, &c.DistrictVerified,
		&c.CompanyVerified, &c.SourceKey, &c.DestinationCountry, &c.DestinationRegion,
		&c.Reason, &c.Revision, &c.CreatedAt, &c.UpdatedAt)
	if err != nil {
		return TransferCase{}, err
	}
	c.CreatedAt = c.CreatedAt.UTC()
	c.UpdatedAt = c.UpdatedAt.UTC()
	return c, nil
}

func insertTransferCase(ctx context.Context, db store.DBTX, c TransferCase) error {
	_, err := db.Exec(ctx,
		`INSERT INTO transfer_case
		 (reference, taxpayer, party, from_office, to_office, from_segment, to_segment,
		  trigger_source, state, district_verified, company_verified, source_key,
		  destination_country, destination_region, reason, revision, created_at, updated_at)
		 VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13, $14, $15, $16, $17, $18)`,
		c.Reference, c.Taxpayer, c.Party, c.FromOffice, c.ToOffice, c.FromSegment,
		c.ToSegment, c.TriggerSource, c.State, c.DistrictVerified, c.CompanyVerified,
		c.SourceKey, c.DestinationCountry, c.DestinationRegion, c.Reason, c.Revision,
		c.CreatedAt, c.UpdatedAt,
	)
	if err != nil {
		return fmt.Errorf("insert transfer case: %w", err)
	}
	return nil
}

func loadTransferCaseBySourceKey(ctx context.Context, db store.DBTX, key string) (TransferCase, bool, error) {
	if key == "" {
		return TransferCase{}, false, nil
	}
	c, err := scanTransferCase(db.QueryRow(ctx,
		transferCaseSelect+` WHERE source_key = $1`, key))
	if errors.Is(err, pgx.ErrNoRows) {
		return TransferCase{}, false, nil
	}
	if err != nil {
		return TransferCase{}, false, fmt.Errorf("load transfer case by source key: %w", err)
	}
	return c, true, nil
}

func listTransferCases(ctx context.Context, db store.DBTX) ([]TransferCase, error) {
	rows, err := db.Query(ctx, transferCaseSelect+` ORDER BY created_at, reference`)
	if err != nil {
		return nil, fmt.Errorf("list transfer cases: %w", err)
	}
	defer rows.Close()
	out := make([]TransferCase, 0)
	for rows.Next() {
		c, scanErr := scanTransferCase(rows)
		if scanErr != nil {
			return nil, fmt.Errorf("scan transfer case: %w", scanErr)
		}
		out = append(out, c)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate transfer cases: %w", err)
	}
	return out, nil
}

func listTransferCasesForTaxpayer(ctx context.Context, db store.DBTX, taxpayer string) ([]TransferCase, error) {
	rows, err := db.Query(ctx,
		transferCaseSelect+` WHERE taxpayer = $1 ORDER BY created_at, reference`, taxpayer)
	if err != nil {
		return nil, fmt.Errorf("list taxpayer transfer cases: %w", err)
	}
	defer rows.Close()
	out := make([]TransferCase, 0)
	for rows.Next() {
		c, scanErr := scanTransferCase(rows)
		if scanErr != nil {
			return nil, fmt.Errorf("scan taxpayer transfer case: %w", scanErr)
		}
		out = append(out, c)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate taxpayer transfer cases: %w", err)
	}
	return out, nil
}

func taxpayerReservationHolder(ctx context.Context, db store.DBTX, taxpayer string) (string, bool, error) {
	var holder string
	err := db.QueryRow(ctx,
		`SELECT holder FROM taxpayer_reservation WHERE taxpayer = $1`, taxpayer,
	).Scan(&holder)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", false, nil
	}
	if err != nil {
		return "", false, fmt.Errorf("load taxpayer reservation: %w", err)
	}
	return holder, true, nil
}

func reserveTaxpayer(ctx context.Context, db store.DBTX, taxpayer, holder string, now time.Time) error {
	_, err := db.Exec(ctx,
		`INSERT INTO taxpayer_reservation (taxpayer, holder, kind, created_at)
		 VALUES ($1, $2, $3, $4)`,
		taxpayer, holder, transferReservationKind, now,
	)
	if err != nil {
		var pgErr *pgconn.PgError
		if errors.As(err, &pgErr) && pgErr.Code == "23505" {
			return ErrTaxpayerReserved
		}
		return fmt.Errorf("reserve taxpayer: %w", err)
	}
	return nil
}
