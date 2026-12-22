package registration

import (
	"context"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/outbox"
)

func (s *Service) escalateRegistrationDeadlines(ctx context.Context, tx pgx.Tx, actor, requestID string, now time.Time) error {
	apps, err := deadlineApplications(ctx, tx)
	if err != nil {
		return fmt.Errorf("load registration deadlines: %w", err)
	}
	if len(apps) == 0 {
		return nil
	}
	referrals, err := deadlineReferrals(ctx, tx, apps)
	if err != nil {
		return fmt.Errorf("load deadline referrals: %w", err)
	}
	d := s.pack.Processing.Deadlines
	for _, app := range apps {
		for _, stage := range app.stages(d, referrals[app.Reference]) {
			due, overdue := stage.breached(d, now)
			if !overdue {
				continue
			}
			e := outbox.TaskEscalation{
				CaseReference: app.Reference, IdempotencyKey: stage.action + ":" + app.Reference + ":" + stage.episode,
				Destination: "supervisor", TaskAction: stage.action, Deadline: due, Actor: actor, Office: app.Office, RequestID: requestID, Time: now,
			}
			if err := escalateRegistrationStage(ctx, tx, e); err != nil {
				return fmt.Errorf("escalate registration stage: %w", err)
			}
		}
	}
	return nil
}

func escalateRegistrationStage(ctx context.Context, tx pgx.Tx, e outbox.TaskEscalation) error {
	id, err := insertDeadlineNotice(ctx, tx, e)
	if err != nil || id == 0 {
		return err
	}
	e.NoticeID = id
	_, err = outbox.AppendTaskEscalation(ctx, tx, e)
	return err
}
