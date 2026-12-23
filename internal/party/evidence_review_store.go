package party

import (
	"context"
	"errors"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/auth"
	"github.com/mtjikuzu/civiclevy/internal/domain"
)

func loadEvidenceVersion(ctx context.Context, tx pgx.Tx, q evidenceRequest, actor auth.Principal) (Attachment, []byte, bool, error) {
	e := Attachment{Reference: q.ref, Revision: q.Revision, Version: q.Version}
	var sealed []byte
	var contributor bool
	err := tx.QueryRow(ctx, `SELECT media_type,issued_on,expires_on,digest,sealed_content,review_state,rejection_reason,paper_received_at,
 EXISTS(SELECT 1 FROM party_application_contributor WHERE application=$1 AND principal=$5)
 FROM application_evidence WHERE application=$1 AND revision=$2 AND reference=$3 AND version=$4 AND scan='clean' FOR UPDATE`,
		q.id, q.Revision, q.ref, q.Version, string(actor.ID)).Scan(&e.MediaType, &e.IssuedOn, &e.ExpiresOn, &e.SHA256, &sealed, &e.ReviewState, &e.RejectionReason, &e.PaperReceivedAt, &contributor)
	if errors.Is(err, pgx.ErrNoRows) {
		return e, nil, false, domain.ErrNotFound
	}
	if err != nil {
		return e, nil, false, domain.ErrUnavailable
	}
	return e, sealed, contributor, nil
}

func persistReview(ctx context.Context, tx pgx.Tx, q evidenceRequest, e Attachment, actor auth.Principal) error {
	query := `UPDATE application_evidence SET review_state=$5,rejection_reason=$6,reviewed_by=$7
 WHERE application=$1 AND revision=$2 AND reference=$3 AND version=$4 AND review_state='attached'`
	args := []any{q.id, q.Revision, q.ref, q.Version, e.ReviewState, e.RejectionReason, string(actor.ID)}
	if q.Action == actionReceipt {
		query = `UPDATE application_evidence SET paper_received_at=$5 WHERE application=$1 AND revision=$2 AND reference=$3 AND version=$4 AND paper_received_at IS NULL`
		args = []any{q.id, q.Revision, q.ref, q.Version, e.PaperReceivedAt}
	}
	tag, err := tx.Exec(ctx, query, args...)
	if err != nil {
		return domain.ErrUnavailable
	}
	if tag.RowsAffected() != 1 {
		return domain.NewConflict(domain.ReasonEvidenceConflict, pointerEvidence, "evidence review state changed")
	}
	return nil
}
