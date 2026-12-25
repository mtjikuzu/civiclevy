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
	obligationCauseFrequency  = "frequency"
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
	update := lifecycleUpdate{
		event: event, payload: payload, suspend: suspend,
		taxpayerLevel: taxpayerLevel, now: now,
	}
	for _, view := range views {
		updated, err := updateLifecycleView(ctx, tx, view, update)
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

type lifecycleUpdate struct {
	event         Event
	payload       inboxPayload
	suspend       bool
	taxpayerLevel bool
	now           time.Time
}

type lifecycleAction struct {
	sourceEvent string
	actor       string
	day         string
	now         time.Time
}

type obligationHistoryMove struct {
	reference   string
	fromState   string
	toState     string
	cause       string
	sourceEvent string
	actor       string
	now         time.Time
}

type obligationEventChange struct {
	eventID   string
	action    string
	reference string
	payload   Payload
	now       time.Time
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
	rows.Close()
	if err := populateFrequencyStarts(ctx, tx, views); err != nil {
		return nil, err
	}
	return views, nil
}

func lifecycleViewState(suspend, taxpayerLevel bool,
	view RegistrationView,
) (state, parentState string) {
	state, parentState = view.State, view.ParentState
	if taxpayerLevel {
		if suspend {
			parentState = parentStateSuspended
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

func updateLifecycleView(ctx context.Context, tx pgx.Tx, view RegistrationView,
	update lifecycleUpdate,
) (RegistrationView, error) {
	state, parentState := lifecycleViewState(update.suspend, update.taxpayerLevel, view)
	wasDormant := !update.suspend && update.taxpayerLevel &&
		view.ParentState == parentStateDormant && view.Dormant
	if state != view.State || parentState != view.ParentState || wasDormant {
		dormant := view.Dormant && !wasDormant
		if _, err := tx.Exec(ctx,
			`UPDATE registration_view SET state = $2, parent_state = $3, dormant = $4, revision = revision + 1
			 WHERE registration_reference = $1`,
			view.RegistrationReference, state, parentState, dormant); err != nil {
			return RegistrationView{}, fmt.Errorf("update lifecycle state for registration %s: %w",
				view.RegistrationReference, err)
		}
		view.State, view.ParentState, view.Dormant = state, parentState, dormant
		view.Revision++
	}
	fact := viewFact{
		Kind:          FactState,
		EffectiveFrom: update.payload.EffectiveDate,
		Value:         stateFactValue{ParentState: parentState, State: state},
		SourceEvent:   update.event.ID,
		RecordedAt:    update.now,
	}
	if err := appendFact(ctx, tx, view.RegistrationReference, fact, update.now); err != nil {
		return RegistrationView{}, err
	}
	if wasDormant {
		dormancyFact := viewFact{
			Kind:          FactExemption,
			EffectiveFrom: update.payload.EffectiveDate,
			Value:         exemptionFactValue{Dormant: false, Exempt: view.Exempt},
			SourceEvent:   update.event.ID,
			RecordedAt:    update.now,
		}
		if err := appendFact(ctx, tx, view.RegistrationReference, dormancyFact, update.now); err != nil {
			return RegistrationView{}, err
		}
	}
	return view, nil
}

func (p *ViewProjector) resumeRegistration(ctx context.Context, tx pgx.Tx,
	view RegistrationView, sourceEvent, actor, day string, now time.Time,
) error {
	if !registrationActive(view) {
		return nil
	}
	action := lifecycleAction{sourceEvent: sourceEvent, actor: actor, day: day, now: now}
	if err := restoreSuspendedObligations(ctx, tx, view, action); err != nil {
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
	return cancelObligation(ctx, tx, view, obligation, obligationCauseSuspension,
		lifecycleAction{sourceEvent: sourceEvent, actor: actor, now: now}, false)
}

func cancelObligation(ctx context.Context, tx pgx.Tx, view RegistrationView,
	obligation cancellableObligation, cause string, action lifecycleAction, final bool,
) error {
	tag, err := tx.Exec(ctx,
		`UPDATE obligation SET state = $2, cancel_reason = $3, cancel_final = $4,
		        revision = revision + 1
		 WHERE reference = $1 AND revision = $5 AND state = $6`,
		obligation.reference, ObligationCancelled, cause, final,
		obligation.revision, obligation.state)
	if err != nil {
		return fmt.Errorf("cancel obligation %s: %w", obligation.reference, err)
	}
	if tag.RowsAffected() != 1 {
		return fmt.Errorf("cancel obligation %s: state changed concurrently", obligation.reference)
	}
	if err := appendMovedObligationHistory(ctx, tx, obligationHistoryMove{
		reference: obligation.reference, fromState: obligation.state,
		toState: ObligationCancelled, cause: cause,
		sourceEvent: action.sourceEvent, actor: action.actor, now: action.now,
	}); err != nil {
		return err
	}
	return publishObligationCancelledCause(ctx, tx, view, obligation.reference, cause,
		action.sourceEvent, action.now)
}

func appendMovedObligationHistory(ctx context.Context, tx pgx.Tx, move obligationHistoryMove) error {
	sequence, err := nextObligationHistorySequence(ctx, tx, move.reference)
	if err != nil {
		return err
	}
	return appendObligationHistoryRow(ctx, tx, obligationHistoryRow{
		reference: move.reference, sequence: sequence,
		fromState: move.fromState, toState: move.toState, cause: move.cause,
		sourceEvent: move.sourceEvent, actor: move.actor, now: move.now,
	})
}

func publishObligationCancelled(ctx context.Context, tx pgx.Tx, view RegistrationView,
	reference, sourceEvent string, now time.Time,
) error {
	return publishObligationCancelledCause(ctx, tx, view, reference,
		obligationCauseSuspension, sourceEvent, now)
}

func publishObligationCancelledCause(ctx context.Context, tx pgx.Tx, view RegistrationView,
	reference, cause, sourceEvent string, now time.Time,
) error {
	payload := ObligationCancelledPayload{
		Obligation: reference, Cause: cause, SourceEvent: sourceEvent,
	}
	return publishObligationChange(ctx, tx, view, obligationEventChange{
		eventID: "obligation-cancelled:" + reference + ":" + sourceEvent,
		action:  ActionObligationCancelled, reference: reference, payload: payload, now: now,
	})
}

func publishObligationRestoredCause(ctx context.Context, tx pgx.Tx, view RegistrationView,
	reference, cause, sourceEvent string, now time.Time,
) error {
	payload := ObligationRestoredPayload{
		Obligation: reference, Cause: cause, SourceEvent: sourceEvent,
	}
	return publishObligationChange(ctx, tx, view, obligationEventChange{
		eventID: "obligation-restored:" + reference + ":" + sourceEvent,
		action:  ActionObligationRestored, reference: reference, payload: payload, now: now,
	})
}

func publishObligationChange(ctx context.Context, tx pgx.Tx, view RegistrationView,
	change obligationEventChange,
) error {
	revision := obligationEventRevision(view)
	sequence, err := nextObligationEventSequence(ctx, tx, view.RegistrationReference, revision)
	if err != nil {
		return err
	}
	event, err := NewEvent(change.eventID, change.action, view.RegistrationReference, revision,
		sequence, change.now.UTC(), change.payload)
	if err != nil {
		return fmt.Errorf("build %s event for %s: %w", change.action, change.reference, err)
	}
	if _, err := Append(ctx, tx, event); err != nil {
		return fmt.Errorf("append %s event for %s: %w", change.action, change.reference, err)
	}
	return nil
}

type restorableObligation struct {
	reference    string
	opensOn      string
	effectiveDue string
	revision     int
}

func restoreSuspendedObligations(ctx context.Context, tx pgx.Tx, view RegistrationView,
	action lifecycleAction,
) error {
	obligations, err := lockRestorableObligations(ctx, tx, view.RegistrationReference, action.day)
	if err != nil {
		return err
	}
	for _, obligation := range obligations {
		if err := restoreSuspendedObligation(ctx, tx, view, obligation, action); err != nil {
			return err
		}
	}
	return nil
}

func lockRestorableObligations(ctx context.Context, tx pgx.Tx,
	registration, day string,
) ([]restorableObligation, error) {
	return lockRestorableForReason(ctx, tx, registration, day, obligationCauseSuspension)
}

func lockRestorableForReason(ctx context.Context, tx pgx.Tx,
	registration, day, cancelReason string,
) ([]restorableObligation, error) {
	rows, err := tx.Query(ctx,
		`SELECT reference, opens_on, effective_due_date, revision
		 FROM obligation
		 WHERE registration_reference = $1 AND state = $2 AND cancel_reason = $3
		   AND cancel_final = false AND period_end > $4
		 ORDER BY period_start, reference FOR UPDATE`,
		registration, ObligationCancelled, cancelReason, day)
	if err != nil {
		return nil, fmt.Errorf("lock obligations to restore for %s: %w", registration, err)
	}
	defer rows.Close()
	var obligations []restorableObligation
	for rows.Next() {
		var obligation restorableObligation
		if err := rows.Scan(&obligation.reference, &obligation.opensOn,
			&obligation.effectiveDue, &obligation.revision); err != nil {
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
	obligation restorableObligation, action lifecycleAction,
) error {
	return restoreObligationWithCause(ctx, tx, view, obligation, action, obligationCauseResumption)
}

func restoreObligationWithCause(ctx context.Context, tx pgx.Tx, view RegistrationView,
	obligation restorableObligation, action lifecycleAction, cause string,
) error {
	state := ObligationClockState(Obligation{
		OpensOn: obligation.opensOn, EffectiveDueDate: obligation.effectiveDue,
		State: ObligationOpen,
	}, action.day)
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
	if err := appendMovedObligationHistory(ctx, tx, obligationHistoryMove{
		reference: obligation.reference, fromState: ObligationCancelled,
		toState: state, cause: cause,
		sourceEvent: action.sourceEvent, actor: action.actor, now: action.now,
	}); err != nil {
		return err
	}
	return publishObligationRestoredCause(ctx, tx, view, obligation.reference, cause, action.sourceEvent, action.now)
}
