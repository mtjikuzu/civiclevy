package registration

import (
	"context"

	"github.com/mtjikuzu/civiclevy/internal/credential"
	"github.com/mtjikuzu/civiclevy/internal/store"
)

func saveReceipt(ctx context.Context, db store.DBTX, receipt credential.Acknowledgement) (bool, error) {
	tag, err := db.Exec(ctx, `INSERT INTO application_receipt(application,original) VALUES ($1,$2)
 ON CONFLICT (application) DO NOTHING`, receipt.Reference, receipt)
	return tag.RowsAffected() == 1, err
}

func loadReceipt(ctx context.Context, db store.DBTX, reference string) (credential.Acknowledgement, error) {
	var receipt credential.Acknowledgement
	err := db.QueryRow(ctx, `SELECT original FROM application_receipt WHERE application=$1`, reference).Scan(&receipt)
	return receipt, err
}
