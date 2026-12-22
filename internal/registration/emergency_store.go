package registration

import (
	"context"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/store"
)

func insertEmergencyGrant(ctx context.Context, db store.DBTX, g emergencyGrant, req emergencyRequestBody, issuer, taxpayer, edition string) error {
	_, err := db.Exec(ctx, `INSERT INTO emergency_grant
(reference,taxpayer,issuer,officer,action,purpose,justification,issued_at,expires_at,pack_edition)
VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10)`, g.Reference, taxpayer, issuer, req.Officer, req.Action, req.Purpose, req.Justification, g.IssuedAt, g.ExpiresAt, edition)
	return err
}

func emergencyWindow(ctx context.Context, db store.DBTX, use emergencyUse, officer, taxpayer string) (issued, expires time.Time, found bool, err error) {
	err = db.QueryRow(ctx, `SELECT issued_at,expires_at FROM emergency_grant
WHERE reference=$1 AND taxpayer=$2 AND officer=$3 AND purpose=$4 AND action='read'`, use.reference, taxpayer, officer, use.purpose).Scan(&issued, &expires)
	if errors.Is(err, pgx.ErrNoRows) {
		return issued, expires, false, nil
	}
	return issued, expires, err == nil, err
}
