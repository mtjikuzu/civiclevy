package filing

import (
	"context"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/domain"
)

// Published Filing obligation lifecycle actions caused by registry facts.
const (
	ActionObligationCancelled = "obligation_cancelled"
	ActionObligationRestored  = "obligation_restored"
)

const (
	obligationCauseSuspension = "suspension"
	obligationCauseResumption = "resumption"
	lifecycleActor            = "registry"
)

// ObligationCancelledPayload is the typed payload of an obligation_cancelled
// Filing event.
type ObligationCancelledPayload struct {
	Obligation  string `json:"obligation"`
	Cause       string `json:"cause"`
	SourceEvent string `json:"source_event"`
}

// Schema names the version 1 obligation_cancelled payload.
func (ObligationCancelledPayload) Schema() domain.PayloadSchema {
	return domain.VersionOne("ObligationCancelled")
}

// ObligationRestoredPayload is the typed payload of an obligation_restored
// Filing event.
type ObligationRestoredPayload struct {
	Obligation  string `json:"obligation"`
	Cause       string `json:"cause"`
	SourceEvent string `json:"source_event"`
}

// Schema names the version 1 obligation_restored payload.
func (ObligationRestoredPayload) Schema() domain.PayloadSchema {
	return domain.VersionOne("ObligationRestored")
}

func (p *ViewProjector) applyLifecycle(ctx context.Context, tx pgx.Tx, event Event,
	payload inboxPayload, suspend bool,
) error {
	taxpayerLevel := isTaxpayerLifecycleEvent(event.Type)
	views, err := lifecycleViews(ctx, tx, payload, taxpayerLevel)
	if err != nil || len(views) == 0 {
		return err
	}
	now := p.clock.Now().UTC()
	actor := payload.Actor
	if actor == "" {
		actor = lifecycleActor
	}
	for _, view := range views {
		updated, err := updateLifecycleView(ctx, tx, view, event, payload, suspend, taxpayerLevel, now)
		if err != nil {
			return err
		}
		if suspend {
			if err := cancelSuspendedObligations(ctx, tx, updated, event.ID, actor, payload.EffectiveDate, now); err != nil {
				return err
			}
			continue
		}
		if err := p.resumeRegistration(ctx, tx, updated, event.ID, actor, payload.EffectiveDate, now); err != nil {
			return err
		}
	}
	return nil
}

func isTaxpayerLifecycleEvent(eventType string) bool {
	return eventType == EventTypeTaxpayerSuspended || eventType == EventTypeTaxpayerReactivated
}

func lifecycleViews(ctx context.Context, tx pgx.Tx, payload inboxPayload,
	taxpayerLevel bool,
) ([]RegistrationView, error) {
	if taxpayerLevel {
		return registrationViewsByTaxpayerForUpdate(ctx, tx, payload.TaxpayerReference)
	}
	view, found, err := loadRegistrationViewForUpdate(ctx, tx, payload.RegistrationReference)
	if err != nil || !found {
		return nil, err
	}
	return []RegistrationView{view}, nil
}

func registrationViewsByTaxpayerForUpdate(ctx context.Context, tx pgx.Tx,
	taxpayerReference string,
) ([]RegistrationView, error) {
	rows, err := tx.Query(ctx,
		`SELECT `+registrationViewColumns+` FROM registration_view
		 WHERE taxpayer_reference = $1 ORDER BY registration_reference FOR UPDATE`,
		taxpayerReference)
	if err != nil {
		return nil, fmt.Errorf("load registration views for taxpayer %s: %w", taxpayerReference, err)
	}
	defer rows.Close()
	var views []RegistrationView
	for rows.Next() {
		view, scanErr := scanRegistrationView(rows)
		if scanErr != nil {
			return nil, fmt.Errorf("scan registration view for taxpayer %s: %w", taxpayerReference, scanErr)
		}
		views = append(views, view)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate registration views for taxpayer %s: %w", taxpayerReference, err)
	}
	return views, nil
}

func lifecycleViewState(suspend, taxpayerLevel bool,
	view RegistrationView,
) (state, parentState string) {
	state, parentState = view.State, view.ParentState
	if taxpayerLevel {
		if suspend {
			parentState = "suspended"
		} else {
			parentState = registrationStateActive
		}
		return state, parentState
	}
	if suspend {
		state = "suspended"
	} else {
		state = registrationStateActive
	}
	return state, parentState
}

func updateLifecycleView(ctx context.Context, tx pgx.Tx, view RegistrationView, event Event,
	payload inboxPayload, suspend, taxpayerLevel bool, now time.Time,
) (RegistrationView, error) {
	state, parentState := lifecycleViewState(suspend, taxpayerLevel, view)
	if state != view.State || parentState != view.ParentState {
		if _, err := tx.Exec(ctx,
			`UPDATE registration_view SET state = $2, parent_state = $3, revision = revision + 1
			 WHERE registration_reference = $1`,
			view.RegistrationReference, state, parentState); err != nil {
			return RegistrationView{}, fmt.Errorf("update lifecycle state for registration %s: %w",
				view.RegistrationReference, err)
		}
		view.State, view.ParentState = state, parentState
		view.Revision++
	}
	fact := viewFact{
		Kind:          FactState,
		EffectiveFrom: payload.EffectiveDate,
		Value:         stateFactValue{ParentState: parentState, State: state},
		SourceEvent:   event.ID,
		RecordedAt:    now,
	}
	if err := appendFact(ctx, tx, view.RegistrationReference, fact, now); err != nil {
		return RegistrationView{}, err
	}
	return view, nil
}

func (p *ViewProjector) resumeRegistration(ctx context.Context, tx pgx.Tx,
	view RegistrationView, sourceEvent, actor, day string, now time.Time,
) error {
	if !registrationActive(view) {
		return nil
	}
	if err := restoreSuspendedObligations(ctx, tx, view, sourceEvent, actor, day, now); err != nil {
		return err
	}
	if p.pack == nil || view.ViewState != ViewReady {
		return nil
	}
	err := ReconcileObligations(ctx, tx, ReconcileInput{
		View: view, Pack: p.pack, AsOf: day, PeriodsEndingAfter: day,
		SourceEvent: sourceEvent, Actor: actor, Now: now,
	})
	if err != nil && !isRegistrationNotEligible(err) {
		return err
	}
	return nil
}

type cancellableObligation struct {
	reference string
	state     string
	revision  int
}

func cancelSuspendedObligations(ctx context.Context, tx pgx.Tx, view RegistrationView,
	sourceEvent, actor, day string, now time.Time,
) error {
	obligations, err := lockCancellableObligations(ctx, tx, view.RegistrationReference, day)
	if err != nil {
		return err
	}
	for _, obligation := range obligations {
		if err := cancelSuspendedObligation(ctx, tx, view, obligation, sourceEvent, actor, now); err != nil {
			return err
		}
	}
	return nil
}

func lockCancellableObligations(ctx context.Context, tx pgx.Tx,
	registration, day string,
) ([]cancellableObligation, error) {
	rows, err := tx.Query(ctx,
		`SELECT reference, state, revision FROM obligation
		 WHERE registration_reference = $1 AND period_start >= $2
		   AND state IN ('scheduled', 'open', 'overdue', 'escalated')
		   AND filed_return = ''
		 ORDER BY period_start, reference FOR UPDATE`,
		registration, day)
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

func cancelSuspendedObligation(ctx context.Context, tx pgx.Tx, view RegistrationView,
	obligation cancellableObligation, sourceEvent, actor string, now time.Time,
) error {
	tag, err := tx.Exec(ctx,
		`UPDATE obligation SET state = $2, cancel_reason = $3, revision = revision + 1
		 WHERE reference = $1 AND revision = $4 AND state = $5`,
		obligation.reference, ObligationCancelled, obligationCauseSuspension,
		obligation.revision, obligation.state)
	if err != nil {
		return fmt.Errorf("cancel obligation %s: %w", obligation.reference, err)
	}
	if tag.RowsAffected() != 1 {
		return fmt.Errorf("cancel obligation %s: state changed concurrently", obligation.reference)
	}
	if err := appendMovedObligationHistory(ctx, tx, obligation.reference, obligation.state,
		ObligationCancelled, obligationCauseSuspension, sourceEvent, actor, now); err != nil {
		return err
	}
	return publishObligationCancelled(ctx, tx, view, obligation.reference, sourceEvent, now)
}

func appendMovedObligationHistory(ctx context.Context, tx pgx.Tx, reference, fromState, toState,
	cause, sourceEvent, actor string, now time.Time,
) error {
	sequence, err := nextObligationHistorySequence(ctx, tx, reference)
	if err != nil {
		return err
	}
	return appendObligationHistoryRow(ctx, tx, obligationHistoryRow{
		reference: reference, sequence: sequence,
		fromState: fromState, toState: toState, cause: cause,
		sourceEvent: sourceEvent, actor: actor, now: now,
	})
}

func publishObligationCancelled(ctx context.Context, tx pgx.Tx, view RegistrationView,
	reference, sourceEvent string, now time.Time,
) error {
	payload := ObligationCancelledPayload{
		Obligation: reference, Cause: obligationCauseSuspension, SourceEvent: sourceEvent,
	}
	return publishObligationChange(ctx, tx, view,
		"obligation-cancelled:"+reference+":"+sourceEvent, ActionObligationCancelled, reference, payload, now)
}

func publishObligationRestored(ctx context.Context, tx pgx.Tx, view RegistrationView,
	reference, sourceEvent string, now time.Time,
) error {
	payload := ObligationRestoredPayload{
		Obligation: reference, Cause: obligationCauseResumption, SourceEvent: sourceEvent,
	}
	return publishObligationChange(ctx, tx, view,
		"obligation-restored:"+reference+":"+sourceEvent, ActionObligationRestored, reference, payload, now)
}

func publishObligationChange(ctx context.Context, tx pgx.Tx, view RegistrationView,
	eventID, action, reference string, payload Payload, now time.Time,
) error {
	revision := obligationEventRevision(view)
	sequence, err := nextObligationEventSequence(ctx, tx, view.RegistrationReference, revision)
	if err != nil {
		return err
	}
	event, err := NewEvent(eventID, action, view.RegistrationReference, revision,
		sequence, now.UTC(), payload)
	if err != nil {
		return fmt.Errorf("build %s event for %s: %w", action, reference, err)
	}
	if _, err := Append(ctx, tx, event); err != nil {
		return fmt.Errorf("append %s event for %s: %w", action, reference, err)
	}
	return nil
}

type restorableObligation struct {
	reference    string
	opensOn      string
	effectiveDue string
	extendedDue  string
	revision     int
}

func restoreSuspendedObligations(ctx context.Context, tx pgx.Tx, view RegistrationView,
	sourceEvent, actor, day string, now time.Time,
) error {
	obligations, err := lockRestorableObligations(ctx, tx, view.RegistrationReference, day)
	if err != nil {
		return err
	}
	for _, obligation := range obligations {
		if err := restoreSuspendedObligation(ctx, tx, view, obligation, sourceEvent, actor, day, now); err != nil {
			return err
		}
	}
	return nil
}

func lockRestorableObligations(ctx context.Context, tx pgx.Tx,
	registration, day string,
) ([]restorableObligation, error) {
	rows, err := tx.Query(ctx,
		`SELECT reference, opens_on, effective_due_date, extended_due_date, revision
		 FROM obligation
		 WHERE registration_reference = $1 AND state = $2 AND cancel_reason = $3
		   AND period_end > $4
		 ORDER BY period_start, reference FOR UPDATE`,
		registration, ObligationCancelled, obligationCauseSuspension, day)
	if err != nil {
		return nil, fmt.Errorf("lock obligations to restore for %s: %w", registration, err)
	}
	defer rows.Close()
	var obligations []restorableObligation
	for rows.Next() {
		var obligation restorableObligation
		if err := rows.Scan(&obligation.reference, &obligation.opensOn,
			&obligation.effectiveDue, &obligation.extendedDue, &obligation.revision); err != nil {
			return nil, fmt.Errorf("scan obligation to restore for %s: %w", registration, err)
		}
		obligations = append(obligations, obligation)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate obligations to restore for %s: %w", registration, err)
	}
	return obligations, nil
}

func restoreSuspendedObligation(ctx context.Context, tx pgx.Tx, view RegistrationView,
	obligation restorableObligation, sourceEvent, actor, day string, now time.Time,
) error {
	state := obligationClockState(obligation.opensOn, obligation.effectiveDue,
		obligation.extendedDue, day)
	tag, err := tx.Exec(ctx,
		`UPDATE obligation SET state = $2, cancel_reason = '', revision = revision + 1
		 WHERE reference = $1 AND revision = $3 AND state = $4`,
		obligation.reference, state, obligation.revision, ObligationCancelled)
	if err != nil {
		return fmt.Errorf("restore obligation %s: %w", obligation.reference, err)
	}
	if tag.RowsAffected() != 1 {
		return fmt.Errorf("restore obligation %s: state changed concurrently", obligation.reference)
	}
	if err := appendMovedObligationHistory(ctx, tx, obligation.reference, ObligationCancelled,
		state, obligationCauseResumption, sourceEvent, actor, now); err != nil {
		return err
	}
	return publishObligationRestored(ctx, tx, view, obligation.reference, sourceEvent, now)
}

func obligationClockState(opensOn, effectiveDue, extendedDue, day string) string {
	if day < opensOn {
		return ObligationScheduled
	}
	due := effectiveDue
	if extendedDue != "" {
		due = extendedDue
	}
	if day <= due {
		return ObligationOpen
	}
	return ObligationOverdue
}
