package migration

import (
	"context"
	"fmt"

	"github.com/mtjikuzu/civiclevy/internal/duplicate"
	"github.com/mtjikuzu/civiclevy/internal/store"
)

func tinRegistered(ctx context.Context, db store.DBTX, tin string) (bool, error) {
	var exists bool
	if err := db.QueryRow(ctx,
		`SELECT EXISTS (SELECT 1 FROM taxpayer WHERE tin = $1)`, tin,
	).Scan(&exists); err != nil {
		return false, fmt.Errorf("check registered tin: %w", err)
	}
	return exists, nil
}

func identityRegistered(ctx context.Context, db store.DBTX, key duplicate.Key) (bool, error) {
	var exists bool
	if err := db.QueryRow(ctx,
		`SELECT EXISTS (
			SELECT 1 FROM identity_record
			WHERE kind = $1 AND issuer = $2 AND document_kind = $3 AND number = $4
			  AND state IN ('pending', 'active', 'archived')
		)`, key.Kind, key.Issuer, key.DocumentKind, key.Number,
	).Scan(&exists); err != nil {
		return false, fmt.Errorf("check registered identity: %w", err)
	}
	return exists, nil
}
