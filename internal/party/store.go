package party

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/external"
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
	compulsory, source, evidence, statutoryStart, err := compulsoryColumns(d.Compulsory)
	if err != nil {
		return err
	}
	_, err = db.Exec(ctx,
		`INSERT INTO party_application
		 (reference, kind, purpose, state, owner, source, maker, office,
		  pack_version, revision, lineage, party_ref, prior_party_revision,
		  selections, created_at, updated_at,
		  compulsory, compulsory_source, compulsory_evidence_reference, statutory_start, capture_due_date)
		 VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13, $14, $15, $16, $17, $18, $19, $20, NULLIF($21, '')::date)`,
		d.Reference, d.Kind, d.Purpose, d.State, d.Owner, d.Source, d.Maker,
		d.Office, d.PackVersion, d.Revision, d.Reference, d.SubjectParty,
		d.PriorPartyRevision, selections, d.CreatedAt, d.UpdatedAt,
		compulsory, source, evidence, statutoryStart, d.CaptureDueDate,
	)
	if err != nil {
		return fmt.Errorf("insert party application: %w", err)
	}
	return nil
}

func compulsoryColumns(c *CompulsoryRegistration) (bool, string, string, any, error) {
	if c == nil {
		return false, "", "", nil, nil
	}
	start, err := time.Parse(time.DateOnly, c.StatutoryStart)
	if err != nil {
		return false, "", "", nil, fmt.Errorf("parse compulsory statutory start %q: %w", c.StatutoryStart, err)
	}
	return true, c.Source, c.EvidenceReference, start, nil
}

func insertVersion(ctx context.Context, db store.DBTX, reference string, revision int, profile Profile, at time.Time) error {
	encoded, err := profile.DatabaseJSON(db)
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
	                 a.maker, ` + store.ApplicationAssignmentSQL + `, a.pack_version, a.revision, v.profile,
	                 a.party_ref, a.prior_party_revision, a.selections, a.created_at, a.updated_at,
	                 a.compulsory, a.compulsory_source, a.compulsory_evidence_reference,
	                 COALESCE(to_char(a.statutory_start, 'YYYY-MM-DD'), ''),
	                 COALESCE(to_char(a.capture_due_date, 'YYYY-MM-DD'), ''), a.submitted_at
	          FROM party_application a LEFT JOIN party p ON p.reference=a.party_ref
	          JOIN party_application_version v
	            ON v.application = a.reference AND v.revision = a.revision
	          WHERE a.reference = $1`
	if forUpdate {
		query += " FOR UPDATE OF a"
	}
	var d Draft
	var profileJSON []byte
	var selectionsJSON []byte
	var compulsory bool
	var compulsorySource, compulsoryEvidence, statutoryStart string
	err := db.QueryRow(ctx, query, reference).Scan(
		&d.Reference, &d.Kind, &d.Purpose, &d.State, &d.Owner, &d.Source,
		&d.Maker, &d.Office, &d.segment, &d.PackVersion, &d.Revision, &profileJSON,
		&d.SubjectParty, &d.PriorPartyRevision, &selectionsJSON, &d.CreatedAt, &d.UpdatedAt,
		&compulsory, &compulsorySource, &compulsoryEvidence, &statutoryStart, &d.CaptureDueDate, &d.SubmittedAt,
	)
	if errors.Is(err, pgx.ErrNoRows) {
		return Draft{}, false, nil
	}
	if err != nil {
		return Draft{}, false, fmt.Errorf("load party application: %w", err)
	}
	if err := DecodeProfile(db, profileJSON, &d.Profile); err != nil {
		return Draft{}, false, fmt.Errorf("decode party profile: %w", err)
	}
	if err := json.Unmarshal(selectionsJSON, &d.Selections); err != nil {
		return Draft{}, false, fmt.Errorf("decode party selections: %w", err)
	}
	if d.Selections == nil {
		d.Selections = []countrypack.TaxChoice{}
	}
	if compulsory {
		d.Compulsory = &CompulsoryRegistration{
			Source: compulsorySource, EvidenceReference: compulsoryEvidence, StatutoryStart: statutoryStart,
		}
	}
	return d, true, nil
}

func updateDraftRevision(ctx context.Context, db store.DBTX, draft Draft, selections []countrypack.TaxChoice, at time.Time) (bool, error) {
	encoded, err := json.Marshal(selections)
	if err != nil {
		return false, fmt.Errorf("encode party selections: %w", err)
	}
	if selections == nil {
		encoded = []byte("[]")
	}
	tag, err := db.Exec(ctx,
		`UPDATE party_application
		 SET revision = $3, selections = $4, updated_at = $5, office = $6
		 WHERE reference = $1 AND revision = $2`,
		draft.Reference, draft.Revision, draft.Revision+1, encoded, at, draft.Office,
	)
	if err != nil {
		return false, fmt.Errorf("update party application revision: %w", err)
	}
	return tag.RowsAffected() == 1, nil
}

func insertEntitySnapshot(ctx context.Context, db store.DBTX, d Draft, m external.EntityMetadata) error {
	_, err := db.Exec(ctx, `INSERT INTO entity_metadata_snapshot
 (application,revision,lei,legal_name,direct_parent_lei,ultimate_parent_lei,refreshed_at)
 VALUES ($1,$2,$3,$4,NULLIF($5,''),NULLIF($6,''),$7)`,
		d.Reference, d.Revision, m.LEI, m.LegalName, m.DirectParentLEI, m.UltimateParentLEI, d.UpdatedAt)
	return err
}

func individualTINExists(ctx context.Context, db store.DBTX, tin, subject string) (bool, error) {
	var found bool
	err := db.QueryRow(ctx, `SELECT EXISTS (
 SELECT 1 FROM taxpayer t JOIN party p ON p.reference=t.party
 WHERE t.tin=$1 AND p.kind='individual' AND p.reference<>$2)`, tin, subject).Scan(&found)
	return found, err
}
