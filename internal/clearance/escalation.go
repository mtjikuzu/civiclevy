package clearance

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"sync"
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
	return s.runEscalation(ctx, window, now, requestID, true)
}

// EscalateDue escalates every notice whose deadline is at or before now and
// that is still unacknowledged and not yet escalated. Repeating the call at
// the same or a later instant is safe: only one escalation event per notice is
// ever emitted.
func (s *Service) EscalateDue(ctx context.Context, now time.Time, requestID string) (EscalationResult, error) {
	return s.runEscalation(ctx, now.UTC(), now.UTC(), requestID, false)
}

func escalationKey(window time.Time) jobs.Key {
	return jobs.Key{Job: "task_notice_escalation", Scope: "registry", Window: window}
}

func (s *Service) runEscalation(ctx context.Context, window, cutoff time.Time, requestID string, scheduled bool) (EscalationResult, error) {
	var result EscalationResult
	if s.store == nil {
		return result, fmt.Errorf("escalate task notices: store unavailable")
	}
	lease, err := jobs.Claim(ctx, s.store, s.clock, escalationKey(window), cutoff)
	if err != nil || lease == nil {
		return result, err
	}
	err = lease.Run(ctx, func(ctx context.Context) error {
		run := escalationRun{s, lease, requestID, scheduled}
		if err := run.process(ctx, &result); err != nil {
			return err
		}
		// Immediate callers can explicitly retry a repaired notice at the
		// same instant. Scheduled windows close with a partial result.
		if !scheduled && result.Unresolved > 0 {
			return fmt.Errorf("%d task notices unresolved", result.Unresolved)
		}
		return nil
	})
	if err == nil {
		s.logEscalationRun(ctx, requestID, result)
	}
	return result, err
}

// EscalationWorkers caps concurrent notice transactions per scheduled pass.
const EscalationWorkers = 2
const maxAttempts = 3

type escalationRun struct {
	svc       *Service
	lease     *jobs.Lease
	requestID string
	scheduled bool
}

func (r escalationRun) process(ctx context.Context, result *EscalationResult) error {
	var cursor escalationItem
	for {
		page, err := escalationPage(ctx, r.svc.store, r.lease, cursor)
		if err != nil || len(page) == 0 {
			return err
		}
		result.Due += len(page)
		if err := r.processPage(ctx, page, result); err != nil {
			return err
		}
		cursor = page[len(page)-1]
	}
}

type itemResult struct {
	escalated, unresolved bool
	err                   error
}

func (r escalationRun) processPage(ctx context.Context, page []escalationItem, result *EscalationResult) error {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	queue := make(chan escalationItem, len(page))
	for _, item := range page {
		queue <- item
	}
	close(queue)
	results := make(chan itemResult, len(page))
	var workers sync.WaitGroup
	for range min(EscalationWorkers, len(page)) {
		workers.Go(func() { r.work(ctx, cancel, queue, results) })
	}
	workers.Wait()
	close(results)
	var failure error
	for item := range results {
		switch {
		case item.err != nil:
			failure = errors.Join(failure, item.err)
		case item.unresolved:
			result.Unresolved++
		case item.escalated:
			result.Escalated++
		default:
			result.Skipped++
		}
	}
	if failure != nil {
		return failure
	}
	return ctx.Err()
}

func (r escalationRun) work(ctx context.Context, cancel context.CancelFunc, queue <-chan escalationItem, results chan<- itemResult) {
	for item := range queue {
		if ctx.Err() != nil {
			return
		}
		outcome := r.processItem(ctx, item)
		results <- outcome
		if outcome.err != nil {
			cancel()
			return
		}
	}
}

func (r escalationRun) processItem(ctx context.Context, item escalationItem) itemResult {
	// An explicit immediate pass has its own retry budget.
	if !r.scheduled {
		item.Attempts = 0
	}
	for item.Attempts < maxAttempts {
		if item.Attempts > 0 {
			select {
			case <-ctx.Done():
				return itemResult{err: ctx.Err()}
			case <-time.After(time.Duration(item.Attempts) * 100 * time.Millisecond):
			}
		}
		ok, err := r.svc.escalateNotice(ctx, item.ID, r.lease, r.requestID)
		if err == nil {
			return itemResult{escalated: ok}
		}
		if ctx.Err() != nil || errors.Is(err, jobs.ErrLost) {
			return itemResult{err: err}
		}
		if err := r.lease.RecordFailure(ctx, item.ID); err != nil {
			return itemResult{err: err}
		}
		item.Attempts++
	}
	r.svc.logger.WarnContext(ctx, "task notice escalation retries exhausted", slog.Int64("notice_id", item.ID), slog.String("request_id", r.requestID))
	return itemResult{unresolved: true}
}

func (s *Service) logEscalationRun(ctx context.Context, requestID string, result EscalationResult) {
	s.logger.InfoContext(ctx, "task notice escalation run completed",
		slog.String("request_id", requestID),
		slog.Int("due", result.Due),
		slog.Int("escalated", result.Escalated),
		slog.Int("skipped", result.Skipped),
		slog.Int("unresolved", result.Unresolved))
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
