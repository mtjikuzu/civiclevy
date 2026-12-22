package clearance

import (
	"context"
	"fmt"
	"log/slog"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/audit"
	"github.com/mtjikuzu/civiclevy/internal/jobs"
	"github.com/mtjikuzu/civiclevy/internal/outbox"
)

// RunDaily performs an immediate pass. It escalates every
// due, unacknowledged, not-yet-escalated notice using the service clock.
func (s *Service) RunDaily(ctx context.Context, requestID string) (EscalationResult, error) {
	return s.EscalateDue(ctx, s.clock.Now().UTC(), requestID)
}

// RunScheduledDaily groups startup and timer triggers by the latest UTC
// schedule boundary, even if an earlier daily job delayed the trigger.
func (s *Service) RunScheduledDaily(ctx context.Context, requestID string) (EscalationResult, error) {
	if s.pack == nil {
		return EscalationResult{}, fmt.Errorf("missing escalation schedule")
	}
	at, err := time.Parse("15:04", s.pack.Scheduling.DailyRunAt)
	if err != nil {
		return EscalationResult{}, err
	}
	now := s.clock.Now().UTC()
	window := time.Date(now.Year(), now.Month(), now.Day(), at.Hour(), at.Minute(), 0, 0, time.UTC)
	if now.Before(window) {
		window = window.AddDate(0, 0, -1)
	}
	return s.runEscalation(ctx, window, now, requestID)
}

// EscalateDue escalates every notice whose deadline is at or before now and
// that is still unacknowledged and not yet escalated. Repeating the call at
// the same or a later instant is safe: only one escalation event per notice is
// ever emitted.
func (s *Service) EscalateDue(ctx context.Context, now time.Time, requestID string) (EscalationResult, error) {
	return s.runEscalation(ctx, now.UTC(), now.UTC(), requestID)
}

func escalationKey(window time.Time) jobs.Key {
	return jobs.Key{Job: "task_notice_escalation", Scope: "registry", Window: window}
}

func (s *Service) runEscalation(ctx context.Context, window, cutoff time.Time, requestID string) (EscalationResult, error) {
	var result EscalationResult
	if s.store == nil {
		return result, fmt.Errorf("escalate task notices: store unavailable")
	}
	lease, err := jobs.Claim(ctx, s.store, s.clock, escalationKey(window), cutoff)
	if err != nil || lease == nil {
		return result, err
	}
	err = lease.Run(ctx, func(ctx context.Context) error {
		for {
			progressed, err := s.escalateBatch(ctx, lease, requestID, &result)
			if err != nil || progressed == 0 {
				return err
			}
		}
	})
	if err == nil {
		s.logEscalationRun(ctx, requestID, result)
	}
	return result, err
}

// escalateBatch escalates one batch of due notices, accumulating counts into
// result, and returns how many notices escalated in the batch.
func (s *Service) escalateBatch(ctx context.Context, lease *jobs.Lease, requestID string, result *EscalationResult) (int, error) {
	if err := ctx.Err(); err != nil {
		return 0, err
	}
	due, err := DueForEscalation(ctx, s.store, lease.Cutoff(), escalationBatchSize)
	if err != nil {
		return 0, err
	}
	result.Due += len(due)
	progressed := 0
	for i := range due {
		escalated, err := s.escalateNotice(ctx, due[i].ID, lease, requestID)
		if err != nil {
			return progressed, err
		}
		if escalated {
			result.Escalated++
			progressed++
		} else {
			result.Skipped++
		}
	}
	return progressed, nil
}

func (s *Service) logEscalationRun(ctx context.Context, requestID string, result EscalationResult) {
	s.logger.InfoContext(ctx, "task notice escalation run completed",
		slog.String("request_id", requestID),
		slog.Int("due", result.Due),
		slog.Int("escalated", result.Escalated),
		slog.Int("skipped", result.Skipped))
}

func (s *Service) escalateNotice(ctx context.Context, noticeID int64, lease *jobs.Lease, requestID string) (bool, error) {
	now := lease.Cutoff()
	var notice TaskNotice
	escalated := false
	err := s.store.WithTx(ctx, func(ctx context.Context, tx pgx.Tx) error {
		locked, ok, err := lockDueNotice(ctx, tx, noticeID, now)
		if err != nil {
			return err
		}
		if !ok {
			return nil
		}
		notice = locked
		event, err := outbox.AppendTaskEscalation(ctx, tx, outbox.TaskEscalation{
			NoticeID:       notice.ID,
			CaseReference:  notice.CaseRef,
			IdempotencyKey: notice.IdempotencyKey,
			Destination:    notice.Destination,
			TaskAction:     notice.Action,
			Deadline:       notice.Deadline,
			RequestID:      requestID,
			Time:           now,
		})
		if err != nil {
			return fmt.Errorf("append task escalation event: %w", err)
		}
		if err := markEscalated(ctx, tx, notice.ID, now, event.ID); err != nil {
			return err
		}
		escalated = true
		if err := audit.WriteState(audit.WithOrigin(ctx, "clearance_scheduler"), tx, audit.StateChange{Target: fmt.Sprint(noticeID), Kind: "task_notice", Action: "task_escalated", Before: notice.EscalationState, After: "escalated", Reason: "acknowledgement_overdue", Correlation: requestID, At: now}); err != nil {
			return err
		}
		return lease.Advance(ctx, tx)
	})
	if err != nil {
		return false, fmt.Errorf("escalate task notice %d: %w", noticeID, err)
	}
	if escalated {
		s.logger.InfoContext(ctx, "task notice escalated",
			slog.Int64("notice_id", notice.ID),
			slog.String("case_ref", notice.CaseRef),
			slog.String("destination", notice.Destination),
			slog.String("action", notice.Action),
			slog.Time("deadline", notice.Deadline))
	}
	return escalated, nil
}
