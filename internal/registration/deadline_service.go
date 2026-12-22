package registration

import (
	"context"
	"fmt"
	"strconv"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/outbox"
	"github.com/mtjikuzu/civiclevy/internal/party"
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
		if err := s.checkDigitalDeadline(ctx, tx, Application{Reference: app.Reference, Office: app.Office, Purpose: app.Purpose, Revision: app.Revision}, actor, requestID, now); err != nil {
			return err
		}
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

// Check on submission, resumption and daily monitoring. Warn before the last
// opportunity to intervene, using the pack schedule and the active clock.
// A further hold shifts the deadline and warrants a fresh notice on resume.
func (s *Service) checkDigitalDeadline(ctx context.Context, tx pgx.Tx, app Application, actor, requestID string, now time.Time) error {
	if app.Purpose != party.PurposeDigitalVAT {
		return nil
	}
	r, found, err := loadProcessingRow(ctx, tx, app.Reference, false)
	if err != nil || !found || r.State != ProcessingStateActive {
		return err
	}
	next, err := NextDailyRun(now, s.pack.Scheduling.DailyRunAt)
	if err != nil {
		return err
	}
	due := r.LastChangedAt.Add(time.Duration(s.pack.Processing.DigitalVatDeadlineHours)*time.Hour - time.Duration(r.ActiveSeconds)*time.Second)
	if due.After(next) {
		return nil
	}
	action, episode := "digital_vat_review", due.UTC().Format(time.RFC3339Nano)
	if !due.After(now) {
		action, episode = reviewAction, strconv.Itoa(app.Revision)
	}
	return escalateRegistrationStage(ctx, tx, outbox.TaskEscalation{
		CaseReference: app.Reference, IdempotencyKey: action + ":" + app.Reference + ":" + episode,
		Destination: "supervisor", TaskAction: action, Deadline: due, Actor: actor, Office: app.Office, RequestID: requestID, Time: now,
	})
}
