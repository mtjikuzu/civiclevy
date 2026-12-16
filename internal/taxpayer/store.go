package taxpayer

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/domain"
	"github.com/mtjikuzu/civiclevy/internal/store"
)

func loadTaxpayerByParty(ctx context.Context, db store.DBTX, party string) (Record, bool, error) {
	var r Record
	var tin string
	err := db.QueryRow(ctx,
		`SELECT reference, party, tin, to_char(registered_on, 'YYYY-MM-DD'), status, created_at
		 FROM taxpayer WHERE party = $1`,
		party,
	).Scan(&r.Reference, &r.Party, &tin, &r.RegisteredOn, &r.Status, &r.CreatedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return Record{}, false, nil
	}
	if err != nil {
		return Record{}, false, fmt.Errorf("load taxpayer by party: %w", err)
	}
	r.TIN = domain.TIN(tin)
	return r, true, nil
}

func lockNextSerial(ctx context.Context, db store.DBTX) (int64, error) {
	var next int64
	if err := db.QueryRow(ctx,
		`SELECT next_serial FROM tin_sequence WHERE id = 1 FOR UPDATE`,
	).Scan(&next); err != nil {
		return 0, fmt.Errorf("lock tin sequence: %w", err)
	}
	return next, nil
}

func tinUsed(ctx context.Context, db store.DBTX, tin string) (bool, error) {
	var exists bool
	if err := db.QueryRow(ctx,
		`SELECT EXISTS (SELECT 1 FROM taxpayer WHERE tin = $1)`, tin,
	).Scan(&exists); err != nil {
		return false, fmt.Errorf("check tin used: %w", err)
	}
	return exists, nil
}

func insertTaxpayer(ctx context.Context, db store.DBTX, r Record) error {
	day, err := time.Parse("2006-01-02", r.RegisteredOn)
	if err != nil {
		return fmt.Errorf("parse taxpayer registration day: %w", err)
	}
	_, err = db.Exec(ctx,
		`INSERT INTO taxpayer (reference, party, tin, registered_on, status, created_at)
		 VALUES ($1, $2, $3, $4, $5, $6)`,
		r.Reference, r.Party, string(r.TIN), day, r.Status, r.CreatedAt,
	)
	if err != nil {
		return fmt.Errorf("insert taxpayer: %w", err)
	}
	return nil
}

func advanceSequence(ctx context.Context, db store.DBTX, next int64) error {
	tag, err := db.Exec(ctx,
		`UPDATE tin_sequence SET next_serial = $1 WHERE id = 1`, next,
	)
	if err != nil {
		return fmt.Errorf("advance tin sequence: %w", err)
	}
	if tag.RowsAffected() != 1 {
		return errors.New("advance tin sequence: unexpected row count")
	}
	return nil
}
