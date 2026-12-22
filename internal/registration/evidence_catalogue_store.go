package registration

import (
	"context"

	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/store"
)

func freezeRequirements(ctx context.Context, db store.DBTX, target string, revision int, cat countrypack.EvidenceCatalogue) error {
	_, err := db.Exec(ctx, `INSERT INTO submission_evidence_catalogue (target,revision,version,requirements) VALUES ($1,$2,$3,$4)`, target, revision, cat.Version, cat.Entries)
	return err
}

func loadRequirements(ctx context.Context, db store.DBTX, target string, revision int) (countrypack.EvidenceCatalogue, error) {
	var cat countrypack.EvidenceCatalogue
	err := db.QueryRow(ctx, `SELECT version, requirements FROM submission_evidence_catalogue WHERE target=$1 AND revision=$2`, target, revision).Scan(&cat.Version, &cat.Entries)
	return cat, err
}
