package payments

import (
	"context"
	"strconv"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/audit"
	"github.com/mtjikuzu/civiclevy/internal/clock"
	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/domain"
)

// TouristExpiry expires tourist claims whose purchases fall past the pack's
// exit window before the exit is validated.
type TouristExpiry struct {
	Store *Store
	Pack  *countrypack.Pack
	Clock clock.Clock
}

// Name identifies the job in the scheduler and Payments job history.
func (TouristExpiry) Name() string { return JobTouristExpiry }

// RunDaily expires every claim that is past the pack's exit window.
func (j TouristExpiry) RunDaily(ctx context.Context, _ string) error {
	if j.Store == nil || j.Pack == nil || j.Clock == nil {
		return domain.ErrUnavailable
	}
	worker, err := NewJobWorker(ctx, j.Store, j.Clock)
	if err != nil {
		return err
	}
	run, err := worker.Start(ctx, j.Name(), j.Clock.Now().UTC())
	if err != nil {
		return err
	}
	return worker.Run(ctx, j.Name(), run.ID, j.expireNext)
}

func (j TouristExpiry) expireNext(ctx context.Context, tx pgx.Tx, run JobRun) (string, error) {
	cutoff := exitWindowCutoff(j.Pack, j.Clock.Now())
	row, found, err := lockExpiredTouristClaim(ctx, tx, cutoff, run.Checkpoint)
	if err != nil || !found {
		return "", err
	}
	expired, err := updateTouristClaim(ctx, tx, row, TouristClaimStateExpired, "")
	if err != nil {
		return "", err
	}
	if err := expireBorderCheck(ctx, tx, row.Reference); err != nil {
		return "", err
	}
	if err := j.writeExpiredHistory(ctx, tx, row, expired, run); err != nil {
		return "", err
	}
	return expired.Reference, nil
}

func (j TouristExpiry) writeExpiredHistory(ctx context.Context, tx pgx.Tx,
	before, after storedTouristClaim, run JobRun,
) error {
	runID := strconv.FormatInt(run.ID, 10)
	return WriteHistory(ctx, tx, audit.NewWriter(j.Clock), HistoryChange{
		Record: audit.HistoryRecord{
			Target: after.Reference, TargetKind: touristClaimKind,
			TargetRevision: after.Revision, PreviousRevision: before.Revision,
			Action: touristClaimExpiredAction, Actor: domain.PrincipalID(Source),
			Outcome: audit.OutcomeSuccess, PreviousState: before.State, NextState: after.State,
			ChangedFields: []string{fieldState}, Purpose: borderCheckPurpose,
			BasisReference: j.Pack.Edition, Channel: audit.ChannelService,
			CorrelationReference: "payments-job-" + runID,
		},
		Before: before, After: after, JobRun: runID,
	})
}
