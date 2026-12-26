package filing

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
)

const (
	obligationCauseCessation   = "cessation"
	obligationCauseFinalPeriod = "final_period"
)

type cessationEffect struct {
	sourceEvent string
	actor       string
	closingDay  string
	dueDate     string
	now         time.Time
}

type cessationObligation struct {
	reference         string
	periodStart       string
	periodEnd         string
	opensOn           string
	statutoryDueDate  string
	effectiveDueDate  string
	extendedDueDate   string
	state             string
	finalPeriod       bool
	originalPeriodEnd string
	originalDueDate   string
	filedReturn       string
	reviewFlag        string
	revision          int
}

func (p *ViewProjector) applyCessation(ctx context.Context, tx pgx.Tx, event Event,
	payload inboxPayload, taxpayerLevel bool,
) error {
	if p.pack == nil {
		return fmt.Errorf("filing cessation: pack unavailable")
	}
	views, err := lifecycleViews(ctx, tx, payload, taxpayerLevel)
	if err != nil || len(views) == 0 {
		return err
	}
	closingDay, dueDate, err := p.cessationDates(event, payload.EffectiveDate)
	if err != nil {
		return err
	}
	now := p.clock.Now().UTC()
	actor := payload.Actor
	if actor == "" {
		actor = lifecycleActor
	}
	effect := cessationEffect{
		sourceEvent: event.ID, actor: actor, closingDay: closingDay,
		dueDate: dueDate, now: now,
	}
	for _, view := range views {
		if err := clipRegistrationObligations(ctx, tx, view, payload.EffectiveDate, effect); err != nil {
			return err
		}
	}
	return nil
}

func (p *ViewProjector) cessationDates(event Event, cessationDay string) (string, string, error) {
	openingAt := event.Time
	if openingAt.IsZero() {
		openingAt = p.clock.Now()
	}
	openingDay, err := p.pack.LocalDay(openingAt)
	if err != nil {
		return "", "", fmt.Errorf("filing cessation opening day: %w", err)
	}
	interval := p.pack.Filing.FinalReturn.DueIntervalDays
	if interval <= 0 {
		interval = p.pack.DeregistrationDueInterval()
	}
	dueDate, err := addCalendarDays(openingDay, interval)
	if err != nil {
		return "", "", fmt.Errorf("filing cessation due date: %w", err)
	}
	closingDay, err := dayAfter(cessationDay)
	if err != nil {
		return "", "", fmt.Errorf("filing cessation closing day: %w", err)
	}
	return closingDay, dueDate, nil
}

func clipRegistrationObligations(ctx context.Context, tx pgx.Tx, view RegistrationView,
	cessationDay string, effect cessationEffect,
) error {
	final, found, err := lockCessationObligation(ctx, tx, view.RegistrationReference, cessationDay)
	if err != nil || !found {
		return err
	}
	if err := applyCessationFinal(ctx, tx, view, final, effect); err != nil {
		return err
	}
	return cancelLaterObligations(ctx, tx, view, final.periodStart, effect)
}

func lockCessationObligation(ctx context.Context, tx pgx.Tx,
	registration, day string,
) (cessationObligation, bool, error) {
	var o cessationObligation
	err := tx.QueryRow(ctx,
		`SELECT reference, period_start, period_end, opens_on, statutory_due_date,
		        effective_due_date, extended_due_date, state, final_period,
		        original_period_end, original_due_date, filed_return, review_flag, revision
		 FROM obligation
		 WHERE registration_reference = $1 AND period_start <= $2 AND period_end > $2
		 ORDER BY period_start DESC, return_type, reference
		 LIMIT 1 FOR UPDATE`,
		registration, day).Scan(&o.reference, &o.periodStart, &o.periodEnd, &o.opensOn,
		&o.statutoryDueDate, &o.effectiveDueDate, &o.extendedDueDate, &o.state,
		&o.finalPeriod, &o.originalPeriodEnd, &o.originalDueDate, &o.filedReturn,
		&o.reviewFlag, &o.revision)
	if errors.Is(err, pgx.ErrNoRows) {
		return cessationObligation{}, false, nil
	}
	if err != nil {
		return cessationObligation{}, false,
			fmt.Errorf("lock cessation obligation for %s: %w", registration, err)
	}
	return o, true, nil
}

func applyCessationFinal(ctx context.Context, tx pgx.Tx, view RegistrationView,
	final cessationObligation, effect cessationEffect,
) error {
	if obligationFiled(final.filedReturn, final.state) {
		return flagFinalPeriodMismatch(ctx, tx, final, effect.now)
	}
	if final.finalPeriod || final.state == ObligationCancelled || final.state == obligationStateWaived {
		return nil
	}
	return clipFinalObligation(ctx, tx, view, final, effect)
}

func obligationFiled(filedReturn, state string) bool {
	return filedReturn != "" || state == obligationStateFiled
}

func flagFinalPeriodMismatch(ctx context.Context, tx pgx.Tx,
	final cessationObligation, now time.Time,
) error {
	if final.reviewFlag == ReviewFlagFinalPeriodMismatch {
		return nil
	}
	tag, err := tx.Exec(ctx,
		`UPDATE obligation
		 SET review_flag = $2, review_flagged_at = $4, revision = revision + 1
		 WHERE reference = $1 AND revision = $3`,
		final.reference, ReviewFlagFinalPeriodMismatch, final.revision, now.UTC())
	if err != nil {
		return fmt.Errorf("flag final period mismatch on %s: %w", final.reference, err)
	}
	if tag.RowsAffected() != 1 {
		return fmt.Errorf("flag final period mismatch on %s: state changed concurrently", final.reference)
	}
	return nil
}

func clipFinalObligation(ctx context.Context, tx pgx.Tx, view RegistrationView,
	final cessationObligation, effect cessationEffect,
) error {
	revision := final.revision + 1
	tag, err := tx.Exec(ctx,
		`UPDATE obligation
		 SET period_end = $2, opens_on = $3, statutory_due_date = $4,
		     effective_due_date = $5, extended_due_date = '', final_period = true,
		     original_period_end = $6, original_due_date = $7, revision = $8
		 WHERE reference = $1 AND revision = $9 AND final_period = false`,
		final.reference, effect.closingDay, effect.closingDay, effect.dueDate, effect.dueDate,
		final.periodEnd, final.effectiveDueDate, revision, final.revision)
	if err != nil {
		return fmt.Errorf("clip final obligation %s: %w", final.reference, err)
	}
	if tag.RowsAffected() != 1 {
		return fmt.Errorf("clip final obligation %s: state changed concurrently", final.reference)
	}
	if err := appendMovedObligationHistory(ctx, tx, obligationHistoryMove{
		reference: final.reference, fromState: final.state, toState: final.state,
		cause: obligationCauseFinalPeriod, sourceEvent: effect.sourceEvent,
		actor: effect.actor, now: effect.now,
	}); err != nil {
		return err
	}
	payload := ObligationDueDateChangedPayload{
		Obligation:      final.reference,
		PreviousDueDate: final.effectiveDueDate,
		NewDueDate:      effect.dueDate,
		Cause:           ObligationDueDateCauseFinalPeriod,
	}
	return publishObligationChange(ctx, tx, view, obligationEventChange{
		eventID:   fmt.Sprintf("obligation-due-date-changed:%s:%d", final.reference, revision),
		action:    ActionObligationDueDateChanged,
		reference: final.reference,
		payload:   payload,
		now:       effect.now,
	})
}

func cancelLaterObligations(ctx context.Context, tx pgx.Tx, view RegistrationView,
	periodStart string, effect cessationEffect,
) error {
	obligations, err := lockLaterObligations(ctx, tx, view.RegistrationReference, periodStart)
	if err != nil {
		return err
	}
	for _, obligation := range obligations {
		if err := cancelCessationObligation(ctx, tx, view, obligation, effect); err != nil {
			return err
		}
	}
	return nil
}

func lockLaterObligations(ctx context.Context, tx pgx.Tx,
	registration, periodStart string,
) ([]cancellableObligation, error) {
	rows, err := tx.Query(ctx,
		`SELECT reference, state, revision FROM obligation
		 WHERE registration_reference = $1 AND period_start > $2
		   AND state IN ('scheduled', 'open', 'overdue', 'escalated')
		   AND filed_return = ''
		 ORDER BY period_start, reference FOR UPDATE`,
		registration, periodStart)
	if err != nil {
		return nil, fmt.Errorf("lock obligations to cancel for %s: %w", registration, err)
	}
	defer rows.Close()
	var obligations []cancellableObligation
	for rows.Next() {
		var obligation cancellableObligation
		if err := rows.Scan(&obligation.reference, &obligation.state, &obligation.revision); err != nil {
			return nil, fmt.Errorf("scan obligation to cancel for %s: %w", registration, err)
		}
		obligations = append(obligations, obligation)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate obligations to cancel for %s: %w", registration, err)
	}
	return obligations, nil
}

func cancelCessationObligation(ctx context.Context, tx pgx.Tx, view RegistrationView,
	obligation cancellableObligation, effect cessationEffect,
) error {
	tag, err := tx.Exec(ctx,
		`UPDATE obligation SET state = $2, cancel_reason = $3, revision = revision + 1
		 WHERE reference = $1 AND revision = $4 AND state = $5`,
		obligation.reference, ObligationCancelled, obligationCauseCessation,
		obligation.revision, obligation.state)
	if err != nil {
		return fmt.Errorf("cancel obligation %s: %w", obligation.reference, err)
	}
	if tag.RowsAffected() != 1 {
		return fmt.Errorf("cancel obligation %s: state changed concurrently", obligation.reference)
	}
	if err := appendMovedObligationHistory(ctx, tx, obligationHistoryMove{
		reference: obligation.reference, fromState: obligation.state,
		toState: ObligationCancelled, cause: obligationCauseCessation,
		sourceEvent: effect.sourceEvent, actor: effect.actor, now: effect.now,
	}); err != nil {
		return err
	}
	return publishObligationCancelledCause(ctx, tx, view, obligation.reference,
		obligationCauseCessation, effect.sourceEvent, effect.now)
}
