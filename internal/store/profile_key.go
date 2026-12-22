package store

import (
	"context"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/protected"
)

// WithProfileKey binds profile storage to the same key across pool reads,
// transactions and nested savepoints.
func WithProfileKey(key protected.Key) Option {
	return func(c *storeConfig) { c.key = key }
}

type profileTx struct {
	pgx.Tx
	key protected.Key
}

func (t profileTx) Begin(ctx context.Context) (pgx.Tx, error) {
	tx, err := t.Tx.Begin(ctx)
	if err != nil {
		return nil, err
	}
	return profileTx{tx, t.key}, nil
}

// ProfileKey returns the configured storage key for this database handle.
func ProfileKey(db DBTX) protected.Key {
	switch d := db.(type) {
	case *Store:
		return d.key
	case profileTx:
		return d.key
	default:
		return protected.Key{}
	}
}
