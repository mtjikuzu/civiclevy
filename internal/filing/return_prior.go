package filing

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/clock"
	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/domain"
)

// Return version states and causes for serialised processing fixed by F2k.
const (
	// ReturnStateAwaitingPrior is the processing state of a version waiting for
	// an earlier version of the same return to finish.
	ReturnStateAwaitingPrior = "awaiting_prior"
	// ReturnStateAwaitingApproval is the processing state of a version waiting
	// for a second-person decision.
	ReturnStateAwaitingApproval = "awaiting_approval"
	// ReturnStateRejected is the terminal state of a version a checker
	// rejected before posting.
	ReturnStateRejected = "rejected"

	returnVersionCauseAwaitingPrior = "prior_in_flight"
	returnVersionCauseReleased      = "prior_finished"
)

// submissionInitialState decides whether a newly accepted version starts in
// submitted or waits in awaiting_prior. Any version already awaiting_prior
// means the return already holds one in-flight and one waiting version, so a
// further submission is refused without writing.
func submissionInitialState(ctx context.Context, tx pgx.Tx, returnRef string) (string, error) {
	var waiting, inFlight bool
	err := tx.QueryRow(ctx,
		`SELECT
		   EXISTS (SELECT 1 FROM return_version
		           WHERE "return" = $1 AND state = $2),
		   EXISTS (SELECT 1 FROM return_version
		           WHERE "return" = $1
		             AND state IN ('submitted', 'awaiting_approval',
		                           'assessed', 'handed_over'))`,
		returnRef, ReturnStateAwaitingPrior).Scan(&waiting, &inFlight)
	if err != nil {
		return "", fmt.Errorf("read prior versions of %s: %w", returnRef, err)
	}
	if waiting {
		return "", domain.NewConflict(domain.ReasonVersionInFlight, pointerReturn,
			"an earlier version of this return is already waiting behind one in flight")
	}
	if inFlight {
		return ReturnStateAwaitingPrior, nil
	}
	return ReturnStateSubmitted, nil
}

// releaseWaitingVersion moves the return's waiting version to submitted in the
// transaction that finishes the earlier version. It returns the version number
// released, or zero when nothing waits.
func releaseWaitingVersion(ctx context.Context, tx pgx.Tx, returnRef, actor string,
	now time.Time,
) (int, error) {
	var versionNo int
	err := tx.QueryRow(ctx,
		`SELECT version_no FROM return_version
		 WHERE "return" = $1 AND state = $2
		 ORDER BY version_no LIMIT 1 FOR UPDATE`,
		returnRef, ReturnStateAwaitingPrior).Scan(&versionNo)
	if errors.Is(err, pgx.ErrNoRows) {
		return 0, nil
	}
	if err != nil {
		return 0, fmt.Errorf("lock waiting version of %s: %w", returnRef, err)
	}
	tag, err := tx.Exec(ctx,
		`UPDATE return_version SET state = $3, revision = revision + 1
		 WHERE "return" = $1 AND version_no = $2 AND state = $4`,
		returnRef, versionNo, ReturnStateSubmitted, ReturnStateAwaitingPrior)
	if err != nil {
		return 0, fmt.Errorf("release waiting version %s/v%d: %w", returnRef, versionNo, err)
	}
	if tag.RowsAffected() != 1 {
		return 0, fmt.Errorf("release waiting version %s/v%d: state changed concurrently", returnRef, versionNo)
	}
	if err := appendReturnVersionHistoryRow(ctx, tx, versionHistoryRow{
		returnRef: returnRef, versionNo: versionNo,
		fromState: ReturnStateAwaitingPrior, toState: ReturnStateSubmitted,
		cause: returnVersionCauseReleased, actor: actor, now: now,
	}); err != nil {
		return 0, err
	}
	return versionNo, nil
}

type versionHistoryRow struct {
	returnRef string
	versionNo int
	fromState string
	toState   string
	cause     string
	actor     string
	now       time.Time
}

func appendReturnVersionHistoryRow(ctx context.Context, tx pgx.Tx, row versionHistoryRow) error {
	var sequence int
	if err := tx.QueryRow(ctx,
		`SELECT COALESCE(MAX(sequence), 0) + 1 FROM return_version_history
		 WHERE "return" = $1 AND version_no = $2`,
		row.returnRef, row.versionNo).Scan(&sequence); err != nil {
		return fmt.Errorf("next version history sequence for %s/v%d: %w",
			row.returnRef, row.versionNo, err)
	}
	if _, err := tx.Exec(ctx,
		`INSERT INTO return_version_history
		 ("return", version_no, sequence, from_state, to_state, cause, actor, recorded_at)
		 VALUES ($1, $2, $3, $4, $5, $6, $7, $8)`,
		row.returnRef, row.versionNo, sequence, row.fromState, row.toState,
		row.cause, row.actor, row.now); err != nil {
		return fmt.Errorf("append version history for %s/v%d: %w",
			row.returnRef, row.versionNo, err)
	}
	return nil
}

// assessReleasedVersion assesses a waiting version inside the transaction that
// released it, so a version freed by its predecessor's acknowledgement is
// assessed and handed over without another step. A zero release is a no-op.
func assessReleasedVersion(ctx context.Context, tx pgx.Tx, pack *countrypack.Pack,
	returnRef string, versionNo int, at time.Time,
) error {
	if versionNo == 0 {
		return nil
	}
	assessment := &AssessmentService{pack: pack, clock: clock.NewFixedClock(at)}
	if _, err := assessment.assessVersionTx(ctx, tx, returnRef, versionNo); err != nil {
		return fmt.Errorf("assess released version %s/v%d: %w", returnRef, versionNo, err)
	}
	return nil
}
