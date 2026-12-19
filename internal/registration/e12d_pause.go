package registration

import (
	"context"
	"time"

	"github.com/jackc/pgx/v5"
)

func reviewProcessingClock(ctx context.Context, tx pgx.Tx, app Application,
	toState string, now time.Time) error {
	if toState == StateReturned {
		return addProcessingPause(ctx, tx, app.Reference, holdApplicantEvidence, now)
	}
	if toState == StateRejected {
		return stopProcessingClock(ctx, tx, app.Reference, now)
	}
	return nil
}
