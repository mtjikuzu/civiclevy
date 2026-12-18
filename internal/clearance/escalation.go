package clearance

import (
	"context"
	"fmt"
	"log/slog"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/outbox"
)

// RunDaily is the entry point used by the daily scheduler. It escalates every
// due, unacknowledged, not-yet-escalated notice using the service clock.
func (s *Service) RunDaily(ctx context.Context, requestID string) (EscalationResult, error) {
	return s.EscalateDue(ctx, s.clock.Now().UTC(), requestID)
}

// RunScheduledDaily is an alias for RunDaily used by scheduler adapters.
func (s *Service) RunScheduledDaily(ctx context.Context, requestID string) (EscalationResult, error) {
	return s.RunDaily(ctx, requestID)
}

// EscalateDue escalates every notice whose deadline is at or before now and
// that is still unacknowledged and not yet escalated. Repeating the call at
// the same or a later instant is safe: only one escalation event per notice is
// ever emitted.
func (s *Service) EscalateDue(ctx context.Context, now time.Time, requestID string) (EscalationResult, error) {
	if s.store == nil {
		return EscalationResult{}, fmt.Errorf("escalate task notices: store unavailable")
	}
	instant := now.UTC()
	result := EscalationResult{}
	for {
		if err := ctx.Err(); err != nil {
			return result, err
		}
		due, err := DueForEscalation(ctx, s.store, instant, escalationBatchSize)
		if err != nil {
			return result, err
		}
		if len(due) == 0 {
			break
		}
		result.Due += len(due)
		progressed := 0
		for i := range due {
			escalated, err := s.escalateNotice(ctx, due[i].ID, instant, requestID)
			if err != nil {
				return result, err
			}
			if escalated {
				result.Escalated++
				progressed++
			} else {
				result.Skipped++
			}
		}
		if progressed == 0 {
			break
		}
	}
	s.logger.InfoContext(ctx, "task notice escalation run completed",
		slog.String("request_id", requestID),
		slog.Int("due", result.Due),
		slog.Int("escalated", result.Escalated),
		slog.Int("skipped", result.Skipped))
	return result, nil
}

func (s *Service) escalateNotice(ctx context.Context, noticeID int64, now time.Time, requestID string) (bool, error) {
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
		return nil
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
