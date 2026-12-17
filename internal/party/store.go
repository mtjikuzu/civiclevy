package party

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/store"
)

func insertDraft(ctx context.Context, db store.DBTX, d Draft) error {
	selections, err := json.Marshal(d.Selections)
	if err != nil {
		return fmt.Errorf("encode party selections: %w", err)
	}
	if d.Selections == nil {
		selections = []byte("[]")
	}
	_, err = db.Exec(ctx,
		`INSERT INTO party_application
		 (reference, kind, purpose, state, owner, source, maker, office,
		  pack_version, revision, lineage, party_ref, prior_party_revision,
		  selections, created_at, updated_at)
		 VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13, $14, $15, $16)`,
		d.Reference, d.Kind, d.Purpose, d.State, d.Owner, d.Source, d.Maker,
		d.Office, d.PackVersion, d.Revision, d.Reference, d.SubjectParty,
		d.PriorPartyRevision, selections, d.CreatedAt, d.UpdatedAt,
	)
	if err != nil {
		return fmt.Errorf("insert party application: %w", err)
	}
	return nil
}

func insertVersion(ctx context.Context, db store.DBTX, reference string, revision int, profile Profile, at time.Time) error {
	encoded, err := json.Marshal(profile)
	if err != nil {
		return fmt.Errorf("encode party profile: %w", err)
	}
	_, err = db.Exec(ctx,
		`INSERT INTO party_application_version (application, revision, profile, recorded_at)
		 VALUES ($1, $2, $3, $4)`,
		reference, revision, encoded, at,
	)
	if err != nil {
		return fmt.Errorf("insert party application version: %w", err)
	}
	return nil
}

func addContributor(ctx context.Context, db store.DBTX, reference, principal string) error {
	_, err := db.Exec(ctx,
		`INSERT INTO party_application_contributor (application, principal)
		 VALUES ($1, $2)
		 ON CONFLICT (application, principal) DO NOTHING`,
		reference, principal,
	)
	if err != nil {
		return fmt.Errorf("add party application contributor: %w", err)
	}
	return nil
}

func loadDraft(ctx context.Context, db store.DBTX, reference string, forUpdate bool) (Draft, bool, error) {
	query := `SELECT a.reference, a.kind, a.purpose, a.state, a.owner, a.source,
	                 a.maker, a.office, a.pack_version, a.revision, v.profile,
	                 a.party_ref, a.prior_party_revision, a.selections, a.created_at, a.updated_at
	          FROM party_application a
	          JOIN party_application_version v
	            ON v.application = a.reference AND v.revision = a.revision
	          WHERE a.reference = $1`
	if forUpdate {
		query += " FOR UPDATE OF a"
	}
	var d Draft
	var profileJSON []byte
	var selectionsJSON []byte
	err := db.QueryRow(ctx, query, reference).Scan(
		&d.Reference, &d.Kind, &d.Purpose, &d.State, &d.Owner, &d.Source,
		&d.Maker, &d.Office, &d.PackVersion, &d.Revision, &profileJSON,
		&d.SubjectParty, &d.PriorPartyRevision, &selectionsJSON, &d.CreatedAt, &d.UpdatedAt,
	)
	if errors.Is(err, pgx.ErrNoRows) {
		return Draft{}, false, nil
	}
	if err != nil {
		return Draft{}, false, fmt.Errorf("load party application: %w", err)
	}
	if err := json.Unmarshal(profileJSON, &d.Profile); err != nil {
		return Draft{}, false, fmt.Errorf("decode party profile: %w", err)
	}
	if err := json.Unmarshal(selectionsJSON, &d.Selections); err != nil {
		return Draft{}, false, fmt.Errorf("decode party selections: %w", err)
	}
	if d.Selections == nil {
		d.Selections = []countrypack.TaxChoice{}
	}
	return d, true, nil
}

func updateDraftRevision(ctx context.Context, db store.DBTX, reference string, expected, next int, selections []countrypack.TaxChoice, at time.Time) (bool, error) {
	encoded, err := json.Marshal(selections)
	if err != nil {
		return false, fmt.Errorf("encode party selections: %w", err)
	}
	if selections == nil {
		encoded = []byte("[]")
	}
	tag, err := db.Exec(ctx,
		`UPDATE party_application
		 SET revision = $3, selections = $4, updated_at = $5
		 WHERE reference = $1 AND revision = $2`,
		reference, expected, next, encoded, at,
	)
	if err != nil {
		return false, fmt.Errorf("update party application revision: %w", err)
	}
	return tag.RowsAffected() == 1, nil
}
