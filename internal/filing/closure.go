package filing

import (
	"context"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
)

const (
	obligationCauseClosure  = "closure"
	registrationStateClosed = "closed"
)

func (p *ViewProjector) applyStatusLifecycle(ctx context.Context, tx pgx.Tx,
	event Event, payload inboxPayload,
) error {
	switch event.Type {
	case EventTypeTypeStatusProposed:
		return p.applyCessation(ctx, tx, event, payload, false)
	case EventTypeTaxpayerStatusProposed:
		return p.applyCessation(ctx, tx, event, payload, true)
	case EventTypeTypeRegistrationClosed:
		return p.applyClosure(ctx, tx, event, payload, false)
	case EventTypeTaxpayerDeregistered, EventTypeTaxpayerDeceased:
		return p.applyClosure(ctx, tx, event, payload, true)
	default:
		return nil
	}
}

// applyClosure closes the registration views affected by a terminal registry
// fact, makes earlier cancellations final and cancels every unfiled period
// starting after the end day.
func (p *ViewProjector) applyClosure(ctx context.Context, tx pgx.Tx, event Event,
	payload inboxPayload, taxpayerLevel bool,
) error {
	views, err := lifecycleViews(ctx, tx, payload, taxpayerLevel)
	if err != nil || len(views) == 0 {
		return err
	}
	now := p.clock.Now().UTC()
	action := lifecycleAction{
		sourceEvent: event.ID, actor: lifecycleActorFor(payload),
		day: payload.EffectiveDate, now: now,
	}
	for _, view := range views {
		updated, err := closeRegistrationView(ctx, tx, view, event, payload, now, taxpayerLevel)
		if err != nil {
			return err
		}
		if err := finalizeClosureCancellations(ctx, tx, updated.RegistrationReference); err != nil {
			return err
		}
		if err := cancelAfterClosure(ctx, tx, updated, action); err != nil {
			return err
		}
	}
	return nil
}

func closeRegistrationView(ctx context.Context, tx pgx.Tx, view RegistrationView,
	event Event, payload inboxPayload, now time.Time, taxpayerLevel bool,
) (RegistrationView, error) {
	parent := view.ParentState
	if taxpayerLevel && payload.NextState != "" {
		parent = payload.NextState
	}
	end := payload.EffectiveDate
	changed := view.State != registrationStateClosed ||
		view.ParentState != parent || (end != "" && view.EffectiveEnd != end)
	if changed {
		if _, err := tx.Exec(ctx,
			`UPDATE registration_view
			 SET state = $2, parent_state = $3, effective_end = $4, revision = revision + 1
			 WHERE registration_reference = $1`,
			view.RegistrationReference, registrationStateClosed, parent, end); err != nil {
			return RegistrationView{}, fmt.Errorf("close registration view %s: %w",
				view.RegistrationReference, err)
		}
		view.State, view.ParentState, view.EffectiveEnd = registrationStateClosed, parent, end
		view.Revision++
	}
	fact := viewFact{
		Kind:          FactState,
		EffectiveFrom: end,
		Value:         stateFactValue{ParentState: parent, State: registrationStateClosed},
		SourceEvent:   event.ID,
		RecordedAt:    now,
	}
	if err := appendFact(ctx, tx, view.RegistrationReference, fact, now); err != nil {
		return RegistrationView{}, err
	}
	return view, nil
}

func finalizeClosureCancellations(ctx context.Context, tx pgx.Tx,
	registration string,
) error {
	if _, err := tx.Exec(ctx,
		`UPDATE obligation SET cancel_final = true, revision = revision + 1
		 WHERE registration_reference = $1 AND state = $2 AND cancel_final = false`,
		registration, ObligationCancelled); err != nil {
		return fmt.Errorf("finalize cancellations for %s: %w", registration, err)
	}
	return nil
}

func cancelAfterClosure(ctx context.Context, tx pgx.Tx, view RegistrationView,
	action lifecycleAction,
) error {
	obligations, err := lockObligationsAfterDay(ctx, tx, view.RegistrationReference, action.day)
	if err != nil {
		return err
	}
	for _, obligation := range obligations {
		if err := cancelObligation(ctx, tx, view, obligation,
			obligationCauseClosure, action, true); err != nil {
			return err
		}
	}
	return nil
}

func lockObligationsAfterDay(ctx context.Context, tx pgx.Tx,
	registration, day string,
) ([]cancellableObligation, error) {
	rows, err := tx.Query(ctx,
		`SELECT reference, state, revision FROM obligation
		 WHERE registration_reference = $1 AND period_start > $2
		   AND state IN ('scheduled', 'open', 'overdue', 'escalated')
		   AND filed_return = ''
		 ORDER BY period_start, reference FOR UPDATE`,
		registration, day)
	if err != nil {
		return nil, fmt.Errorf("lock obligations after closure for %s: %w", registration, err)
	}
	defer rows.Close()
	var obligations []cancellableObligation
	for rows.Next() {
		var obligation cancellableObligation
		if err := rows.Scan(&obligation.reference, &obligation.state, &obligation.revision); err != nil {
			return nil, fmt.Errorf("scan obligation after closure for %s: %w", registration, err)
		}
		obligations = append(obligations, obligation)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate obligations after closure for %s: %w", registration, err)
	}
	return obligations, nil
}
