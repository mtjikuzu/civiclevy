package filing

import (
	"context"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/filing/calendar"
)

const obligationCauseRestoration = "restoration"

type restorationAction struct {
	sourceEvent string
	actor       string
	day         string
	now         time.Time
}

type restoredDates struct {
	opensOn          string
	statutoryDueDate string
	effectiveDueDate string
}

type restorationObligation struct {
	reference         string
	returnType        string
	periodStart       string
	effectiveDueDate  string
	state             string
	originalPeriodEnd string
	originalDueDate   string
	filedReturn       string
	reviewFlag        string
	reviewFlaggedAt   *time.Time
	revision          int
}

func (p *ViewProjector) applyRestoration(ctx context.Context, tx pgx.Tx, event Event,
	payload inboxPayload, taxpayerLevel bool,
) error {
	if p.pack == nil {
		return fmt.Errorf("filing restoration: pack unavailable")
	}
	views, err := lifecycleViews(ctx, tx, payload, taxpayerLevel)
	if err != nil || len(views) == 0 {
		return err
	}
	actor := payload.Actor
	if actor == "" {
		actor = lifecycleActor
	}
	action := restorationAction{
		sourceEvent: event.ID, actor: actor, day: payload.EffectiveDate,
		now: p.clock.Now().UTC(),
	}
	for _, view := range views {
		if err := p.restoreRegistrationObligations(ctx, tx, view, action); err != nil {
			return err
		}
	}
	return nil
}

func (p *ViewProjector) restoreRegistrationObligations(ctx context.Context, tx pgx.Tx,
	view RegistrationView, action restorationAction,
) error {
	clipped, err := lockClippedObligations(ctx, tx, view.RegistrationReference)
	if err != nil {
		return err
	}
	for _, obligation := range clipped {
		if err := p.restoreClippedObligation(ctx, tx, view, obligation, action); err != nil {
			return err
		}
	}
	cancelled, err := lockCessationCancelledObligations(ctx, tx, view.RegistrationReference)
	if err != nil {
		return err
	}
	lifecycle := lifecycleAction(action)
	for _, obligation := range cancelled {
		if err := restoreObligationWithCause(ctx, tx, view, obligation, lifecycle,
			obligationCauseRestoration); err != nil {
			return err
		}
	}
	return nil
}

func lockClippedObligations(ctx context.Context, tx pgx.Tx,
	registration string,
) ([]restorationObligation, error) {
	rows, err := tx.Query(ctx,
		`SELECT reference, return_type, period_start, effective_due_date,
		        state, original_period_end, original_due_date, filed_return,
		        review_flag, review_flagged_at, revision
		 FROM obligation
		 WHERE registration_reference = $1 AND final_period = true
		   AND original_period_end <> ''
		 ORDER BY period_start, return_type, reference FOR UPDATE`, registration)
	if err != nil {
		return nil, fmt.Errorf("lock clipped obligations for %s: %w", registration, err)
	}
	defer rows.Close()
	var obligations []restorationObligation
	for rows.Next() {
		obligation, scanErr := scanRestorationObligation(rows)
		if scanErr != nil {
			return nil, fmt.Errorf("scan clipped obligation for %s: %w", registration, scanErr)
		}
		obligations = append(obligations, obligation)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate clipped obligations for %s: %w", registration, err)
	}
	return obligations, nil
}

func scanRestorationObligation(row pgx.Row) (restorationObligation, error) {
	var o restorationObligation
	err := row.Scan(&o.reference, &o.returnType, &o.periodStart,
		&o.effectiveDueDate, &o.state, &o.originalPeriodEnd, &o.originalDueDate,
		&o.filedReturn, &o.reviewFlag, &o.reviewFlaggedAt, &o.revision)
	return o, err
}

func (p *ViewProjector) restoreClippedObligation(ctx context.Context, tx pgx.Tx,
	view RegistrationView, obligation restorationObligation, action restorationAction,
) error {
	dates, err := restorationDates(p.pack, obligation.returnType,
		obligation.periodStart, obligation.originalPeriodEnd)
	if err != nil {
		return err
	}
	effectiveDue := obligation.originalDueDate
	if effectiveDue == "" {
		effectiveDue = dates.effectiveDueDate
	}
	state, reviewFlag := restoredPeriodOutcome(obligation, dates.opensOn, effectiveDue, action.day)
	flaggedAt := restoredReviewFlaggedAt(obligation, reviewFlag, action.now)
	revision := obligation.revision + 1
	tag, err := tx.Exec(ctx,
		`UPDATE obligation
		 SET period_end = $2, opens_on = $3, statutory_due_date = $4,
		     effective_due_date = $5, extended_due_date = '', state = $6,
		     final_period = false, original_period_end = '', original_due_date = '',
		     review_flag = $7, revision = $8, review_flagged_at = $10
		 WHERE reference = $1 AND revision = $9 AND final_period = true`,
		obligation.reference, obligation.originalPeriodEnd, dates.opensOn,
		dates.statutoryDueDate, effectiveDue, state, reviewFlag, revision,
		obligation.revision, flaggedAt)
	if err != nil {
		return fmt.Errorf("restore clipped obligation %s: %w", obligation.reference, err)
	}
	if tag.RowsAffected() != 1 {
		return fmt.Errorf("restore clipped obligation %s: state changed concurrently", obligation.reference)
	}
	if err := appendMovedObligationHistory(ctx, tx, obligationHistoryMove{
		reference: obligation.reference, fromState: obligation.state, toState: state,
		cause: obligationCauseRestoration, sourceEvent: action.sourceEvent,
		actor: action.actor, now: action.now,
	}); err != nil {
		return err
	}
	payload := ObligationDueDateChangedPayload{
		Obligation:      obligation.reference,
		PreviousDueDate: obligation.effectiveDueDate,
		NewDueDate:      effectiveDue,
		Cause:           obligationCauseRestoration,
	}
	return publishObligationChange(ctx, tx, view, obligationEventChange{
		eventID:   fmt.Sprintf("obligation-due-date-changed:%s:%d", obligation.reference, revision),
		action:    ActionObligationDueDateChanged,
		reference: obligation.reference,
		payload:   payload,
		now:       action.now,
	})
}

func restoredPeriodOutcome(obligation restorationObligation, opensOn, effectiveDue, day string) (string, string) {
	if obligationFiled(obligation.filedReturn, obligation.state) {
		return obligationStateFiled, ReviewFlagFinalPeriodMismatch
	}
	state := ObligationClockState(Obligation{
		OpensOn: opensOn, EffectiveDueDate: effectiveDue, State: obligation.state,
	}, day)
	return state, obligation.reviewFlag
}

func restoredReviewFlaggedAt(obligation restorationObligation, flag string,
	now time.Time,
) any {
	if flag == "" {
		return nil
	}
	if flag == obligation.reviewFlag && obligation.reviewFlaggedAt != nil {
		return obligation.reviewFlaggedAt.UTC()
	}
	return now.UTC()
}

func restorationDates(pack *countrypack.Pack, returnType, periodStart, periodEnd string) (restoredDates, error) {
	if pack == nil {
		return restoredDates{}, fmt.Errorf("filing restoration: pack unavailable")
	}
	definition, found := filingReturnTypeByCode(pack, returnType)
	if !found {
		return restoredDates{}, fmt.Errorf("filing restoration: unknown return type %q", returnType)
	}
	due, err := calendar.ComputeDueDates(calendar.Period{
		Start: periodStart, End: periodEnd,
	}, definition, pack.Calendar)
	if err != nil {
		return restoredDates{}, fmt.Errorf("filing restoration dates for %s: %w", returnType, err)
	}
	return restoredDates{
		opensOn: due.OpensOn, statutoryDueDate: due.StatutoryDueDate,
		effectiveDueDate: due.EffectiveDueDate,
	}, nil
}

func filingReturnTypeByCode(pack *countrypack.Pack, code string) (countrypack.ReturnType, bool) {
	for _, returnType := range pack.Filing.ReturnTypes {
		if returnType.Code == code {
			return returnType, true
		}
	}
	return countrypack.ReturnType{}, false
}

func lockCessationCancelledObligations(ctx context.Context, tx pgx.Tx,
	registration string,
) ([]restorableObligation, error) {
	rows, err := tx.Query(ctx,
		`SELECT reference, opens_on, effective_due_date, revision
		 FROM obligation
		 WHERE registration_reference = $1 AND state = $2 AND cancel_reason = $3
		 ORDER BY period_start, reference FOR UPDATE`,
		registration, ObligationCancelled, obligationCauseCessation)
	if err != nil {
		return nil, fmt.Errorf("lock cessation cancellations for %s: %w", registration, err)
	}
	defer rows.Close()
	var obligations []restorableObligation
	for rows.Next() {
		var obligation restorableObligation
		if err := rows.Scan(&obligation.reference, &obligation.opensOn,
			&obligation.effectiveDue, &obligation.revision); err != nil {
			return nil, fmt.Errorf("scan cessation cancellation for %s: %w", registration, err)
		}
		obligations = append(obligations, obligation)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate cessation cancellations for %s: %w", registration, err)
	}
	return obligations, nil
}
