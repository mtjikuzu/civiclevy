package payments

import (
	"context"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/domain"
	"github.com/mtjikuzu/civiclevy/internal/store"
)

type storedRefundOperator struct {
	Reference         string
	Principal         string
	LicenceNumber     string
	LicenceValidUntil time.Time
	BondAmountMinor   int64
	BondExpiresOn     time.Time
	Commission        string
	PackVersion       string
	Revision          int
	CreatedAt         time.Time
	UpdatedAt         time.Time
}

const refundOperatorColumns = `reference, principal, licence_number,
	licence_valid_until, bond_amount_minor, bond_expires_on, commission,
	pack_version, revision, created_at, updated_at`

func scanRefundOperator(row pgx.Row) (storedRefundOperator, error) {
	var out storedRefundOperator
	err := row.Scan(
		&out.Reference, &out.Principal, &out.LicenceNumber,
		&out.LicenceValidUntil, &out.BondAmountMinor, &out.BondExpiresOn,
		&out.Commission, &out.PackVersion, &out.Revision,
		&out.CreatedAt, &out.UpdatedAt,
	)
	return out, err
}

func insertRefundOperator(ctx context.Context, db store.DBTX, row storedRefundOperator) error {
	_, err := db.Exec(ctx, `INSERT INTO payments.refund_operator
		(reference, principal, licence_number, licence_valid_until,
		 bond_amount_minor, bond_expires_on, commission, pack_version,
		 revision, created_at, updated_at)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11)`,
		row.Reference, row.Principal, row.LicenceNumber, row.LicenceValidUntil,
		row.BondAmountMinor, row.BondExpiresOn, row.Commission, row.PackVersion,
		row.Revision, row.CreatedAt, row.UpdatedAt)
	return err
}

func loadRefundOperator(ctx context.Context, db store.DBTX,
	reference string,
) (storedRefundOperator, bool, error) {
	row, err := scanRefundOperator(db.QueryRow(ctx,
		`SELECT `+refundOperatorColumns+` FROM payments.refund_operator WHERE reference = $1`,
		reference))
	if errors.Is(err, pgx.ErrNoRows) {
		return storedRefundOperator{}, false, nil
	}
	if err != nil {
		return storedRefundOperator{}, false, err
	}
	return row, true, nil
}

func refuseExpiredOperatorForPrincipal(ctx context.Context, db store.DBTX,
	pack *countrypack.Pack, at time.Time, principal domain.PrincipalID,
) error {
	if principal == "" {
		return nil
	}
	var licenceUntil, bondExpires time.Time
	err := db.QueryRow(ctx, `SELECT licence_valid_until, bond_expires_on
		FROM payments.refund_operator WHERE principal = $1
		ORDER BY created_at DESC, reference DESC LIMIT 1`, string(principal)).
		Scan(&licenceUntil, &bondExpires)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	return refuseExpiredRefundOperator(pack, at, licenceUntil, bondExpires)
}
