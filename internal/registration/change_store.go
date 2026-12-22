package registration

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/store"
)

func isNoRows(err error) bool {
	return errors.Is(err, pgx.ErrNoRows)
}

func loadChangeSetReference(ctx context.Context, db store.DBTX, application string,
	applicationRevision, fromRevision, toRevision int) (string, bool, error) {
	var reference string
	err := db.QueryRow(ctx,
		`SELECT reference
		 FROM profile_change_set
		 WHERE application = $1 AND application_revision = $2
		   AND from_revision = $3 AND to_revision = $4`,
		application, applicationRevision, fromRevision, toRevision,
	).Scan(&reference)
	if err != nil {
		if isNoRows(err) {
			return "", false, nil
		}
		return "", false, fmt.Errorf("load profile change set: %w", err)
	}
	return reference, true, nil
}

type changeSetInsert struct {
	reference           string
	application         string
	applicationRevision int
	partyRef            string
	fromRevision        int
	toRevision          int
	capturedAt          time.Time
}

func insertChangeSet(ctx context.Context, db store.DBTX, in changeSetInsert) (bool, error) {
	tag, err := db.Exec(ctx,
		`INSERT INTO profile_change_set
		 (reference, application, application_revision, party, from_revision, to_revision, captured_at)
		 VALUES ($1, $2, $3, $4, $5, $6, $7)
		 ON CONFLICT (application, application_revision, from_revision, to_revision) DO NOTHING`,
		in.reference, in.application, in.applicationRevision, in.partyRef,
		in.fromRevision, in.toRevision, in.capturedAt,
	)
	if err != nil {
		return false, fmt.Errorf("insert profile change set: %w", err)
	}
	return tag.RowsAffected() == 1, nil
}

func insertFieldChange(ctx context.Context, db store.DBTX, changeSet, fieldPath string,
	beforeCiphertext, afterCiphertext []byte, evidence []string) error {
	if evidence == nil {
		evidence = []string{}
	}
	_, err := db.Exec(ctx,
		`INSERT INTO profile_field_change
		 (change_set, field_path, before_ciphertext, after_ciphertext, evidence_references)
		 VALUES ($1, $2, $3, $4, $5)`,
		changeSet, fieldPath, beforeCiphertext, afterCiphertext, evidence,
	)
	if err != nil {
		return fmt.Errorf("insert profile field change: %w", err)
	}
	return nil
}

func loadLatestChangeSetForReview(ctx context.Context, db store.DBTX, application string,
	fromRevision, toRevision int) (string, bool, error) {
	var reference string
	err := db.QueryRow(ctx,
		`SELECT reference
		 FROM profile_change_set
		 WHERE application = $1 AND from_revision = $2 AND to_revision = $3
		 ORDER BY application_revision DESC
		 LIMIT 1`,
		application, fromRevision, toRevision,
	).Scan(&reference)
	if err != nil {
		if isNoRows(err) {
			return "", false, nil
		}
		return "", false, fmt.Errorf("load profile change set for review: %w", err)
	}
	return reference, true, nil
}

func loadStoredFieldChanges(ctx context.Context, db store.DBTX, changeSet string) ([]storedFieldChange, error) {
	rows, err := db.Query(ctx,
		`SELECT f.field_path, f.before_ciphertext, f.after_ciphertext, f.evidence_references,
		        (SELECT jsonb_agg(jsonb_build_object('reference', e.reference, 'revision', e.revision,
		                                             'version', e.version) ORDER BY e.reference)
		           FROM application_evidence e
		          WHERE e.application = c.application AND e.revision = c.application_revision
		            AND e.reference = ANY(f.evidence_references)
		            AND e.scan = 'clean' AND e.review_state <> 'superseded')
		 FROM profile_field_change f
		 JOIN profile_change_set c ON c.reference = f.change_set
		 WHERE f.change_set = $1
		 ORDER BY field_path`,
		changeSet,
	)
	if err != nil {
		return nil, fmt.Errorf("load profile field changes: %w", err)
	}
	defer rows.Close()
	out := make([]storedFieldChange, 0)
	for rows.Next() {
		var row storedFieldChange
		if err := rows.Scan(&row.FieldPath, &row.BeforeCiphertext, &row.AfterCiphertext, &row.EvidenceReferences, &row.Attachments); err != nil {
			return nil, fmt.Errorf("scan profile field change: %w", err)
		}
		if row.EvidenceReferences == nil {
			row.EvidenceReferences = []string{}
		}
		out = append(out, row)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate profile field changes: %w", err)
	}
	return out, nil
}
