package registration

import (
	"context"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/store"
)

const customsTraderCodeSelect = `SELECT reference, taxpayer, customs_code, state,
	pack_version, revision, created_at FROM customs_trader_code`

func loadActiveCustomsTraderCodeByTaxpayer(ctx context.Context, db store.DBTX, taxpayer string) (CustomsCodeLink, bool, error) {
	return scanActiveCustomsTraderCode(db.QueryRow(ctx,
		customsTraderCodeSelect+` WHERE taxpayer = $1 AND state = 'active'`, taxpayer,
	))
}

// The original customs route can only establish the first link. Later
// replacements require an independently reviewed secondary change.
func loadCustomsLinkConflict(ctx context.Context, db store.DBTX, taxpayer, code string) (CustomsCodeLink, bool, error) {
	return scanActiveCustomsTraderCode(db.QueryRow(ctx,
		customsTraderCodeSelect+` WHERE customs_code = $1 OR taxpayer = $2 LIMIT 1`, code, taxpayer,
	))
}

func scanActiveCustomsTraderCode(row pgx.Row) (CustomsCodeLink, bool, error) {
	var link CustomsCodeLink
	err := row.Scan(&link.Reference, &link.Taxpayer, &link.CustomsCode, &link.State,
		&link.PackVersion, &link.Revision, &link.CreatedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return CustomsCodeLink{}, false, nil
	}
	if err != nil {
		return CustomsCodeLink{}, false, fmt.Errorf("load active customs trader code: %w", err)
	}
	return link, true, nil
}

func loadActiveCustomsCode(ctx context.Context, db store.DBTX, taxpayer string) (string, error) {
	link, found, err := loadActiveCustomsTraderCodeByTaxpayer(ctx, db, taxpayer)
	if err != nil || !found {
		return "", err
	}
	return link.CustomsCode, nil
}

func insertCustomsTraderCode(ctx context.Context, db store.DBTX, link CustomsCodeLink) error {
	_, err := db.Exec(ctx,
		`INSERT INTO customs_trader_code
		 (reference, taxpayer, customs_code, state, pack_version, revision, created_at)
		 VALUES ($1, $2, $3, $4, $5, $6, $7)`,
		link.Reference, link.Taxpayer, link.CustomsCode, link.State,
		link.PackVersion, link.Revision, link.CreatedAt,
	)
	if err != nil {
		return fmt.Errorf("insert customs trader code: %w", err)
	}
	return nil
}
