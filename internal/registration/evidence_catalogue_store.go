package registration

import (
	"context"
	"errors"
	"slices"

	"github.com/jackc/pgx/v5"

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

func recordTypeEvidence(ctx context.Context, tx pgx.Tx, regs []TypeRegistration, cat countrypack.EvidenceCatalogue, application string, revision int, backdate string) error {
	for _, reg := range regs {
		if err := freezeRequirements(ctx, tx, reg.Reference, reg.Revision, cat); err != nil {
			return err
		}
	}
	if revision != 0 {
		return recordBackdate(ctx, tx, regs[0], application, revision, backdate)
	}
	return nil
}

// Pending onboarding accounts can be checked long after the application
// completed. Preserve the submitted type requirements for that second check.
func freezeOnboardingTypeEvidence(ctx context.Context, tx pgx.Tx, app Application, regs []TypeRegistration) error {
	cat, err := loadRequirements(ctx, tx, app.Reference, app.Revision)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	cat.Entries = slices.DeleteFunc(cat.Entries, func(rule countrypack.EvidenceRule) bool { return rule.Action != countrypack.TypeApplicationAction })
	if len(cat.Entries) == 0 {
		return nil
	}
	return recordTypeEvidence(ctx, tx, regs, cat, app.Reference, 0, "")
}
