package filing

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/auth"
	"github.com/mtjikuzu/civiclevy/internal/domain"
)

const requestCauseAutoRejected = "auto_rejected"

func autoRejectOpenDeemedAssessment(ctx context.Context, tx pgx.Tx,
	obligationRef string, actor auth.Principal, now time.Time,
) error {
	var ref, state string
	var revision int
	err := tx.QueryRow(ctx,
		`SELECT reference, state, revision FROM request
		 WHERE kind = $1 AND subject_kind = $2 AND subject_reference = $3
		   AND state IN ('draft', 'proposed', 'sent_back')
		 FOR UPDATE`,
		RequestKindDeemedAssessment, RequestSubjectObligation, obligationRef).
		Scan(&ref, &state, &revision)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("lock open deemed assessment for %s: %w", obligationRef, err)
	}
	tag, err := tx.Exec(ctx,
		`UPDATE request SET state = $2, revision = revision + 1
		 WHERE reference = $1 AND revision = $3 AND state = $4`,
		ref, RequestStateAutoRejected, revision, state)
	if err != nil {
		return fmt.Errorf("auto-reject deemed assessment %s: %w", ref, err)
	}
	if tag.RowsAffected() != 1 {
		return domain.NewConflict(domain.ReasonStaleRevision, "/revision",
			"request changed before auto-rejection committed")
	}
	sequence, err := nextRequestHistorySequence(ctx, tx, ref)
	if err != nil {
		return err
	}
	return appendRequestHistory(ctx, tx, requestHistoryInsert{
		request: ref, sequence: sequence, fromState: state,
		toState: RequestStateAutoRejected, cause: requestCauseAutoRejected,
		actor: string(actor.ID), at: now,
	})
}

func lockObligationRow(ctx context.Context, tx pgx.Tx, ref string) error {
	var locked string
	err := tx.QueryRow(ctx,
		`SELECT reference FROM obligation WHERE reference = $1 FOR UPDATE`, ref).
		Scan(&locked)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("lock obligation %s: %w", ref, err)
	}
	return nil
}

func lockReturnObligationFirst(ctx context.Context, tx pgx.Tx, returnRef string) error {
	var obligationRef string
	err := tx.QueryRow(ctx,
		`SELECT obligation FROM tax_return WHERE reference = $1`, returnRef).
		Scan(&obligationRef)
	if errors.Is(err, pgx.ErrNoRows) {
		return domain.ErrNotFound
	}
	if err != nil {
		return fmt.Errorf("find obligation for return %s: %w", returnRef, err)
	}
	return lockObligationRow(ctx, tx, obligationRef)
}

func lockDeemedObligationFirst(ctx context.Context, tx pgx.Tx, requestRef string) error {
	var kind, subjectKind, subjectRef string
	err := tx.QueryRow(ctx,
		`SELECT kind, subject_kind, subject_reference FROM request WHERE reference = $1`,
		requestRef).Scan(&kind, &subjectKind, &subjectRef)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("find request %s for locking: %w", requestRef, err)
	}
	if kind != RequestKindDeemedAssessment || subjectKind != RequestSubjectObligation {
		return nil
	}
	return lockObligationRow(ctx, tx, subjectRef)
}

func lockDeemedRequestObligation(ctx context.Context, tx pgx.Tx, requestRef string) error {
	var kind, obligationRef string
	err := tx.QueryRow(ctx,
		`SELECT r.kind, COALESCE(d.obligation, '')
		 FROM request r LEFT JOIN deemed_assessment d ON d.request = r.reference
		 WHERE r.reference = $1`, requestRef).Scan(&kind, &obligationRef)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("find deemed assessment obligation for %s: %w", requestRef, err)
	}
	if kind != RequestKindDeemedAssessment || obligationRef == "" {
		return nil
	}
	return lockObligationRow(ctx, tx, obligationRef)
}
