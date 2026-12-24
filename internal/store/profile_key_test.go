package store_test

import (
	"context"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/protected"
	"github.com/mtjikuzu/civiclevy/internal/store"
	"github.com/mtjikuzu/civiclevy/internal/store/storetest"
)

func TestProfileKeySurvivesNestedTransactions(t *testing.T) {
	t.Parallel()
	key := protected.ProfileKey([]byte("synthetic store key"))
	st, err := store.New(t.Context(), storetest.URL(t), store.WithProfileKey(key), store.WithoutRuntimeRole())
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	err = st.WithTx(t.Context(), func(ctx context.Context, tx pgx.Tx) error {
		nested, err := tx.Begin(ctx)
		if err != nil {
			return err
		}
		for _, db := range []store.DBTX{st, tx, nested} {
			if store.ProfileKey(db).BlindIndex("email", "test") != key.BlindIndex("email", "test") {
				t.Error("lost configured profile key")
			}
		}
		return nested.Commit(ctx)
	})
	if err != nil {
		t.Fatal(err)
	}
}
