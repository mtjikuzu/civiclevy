package filing

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/countrypack"
)

const (
	obligationCauseExemption = "exemption"
	obligationCauseDormant   = "dormant"
	accreditationStateActive = "active"
)

type dormantObligation struct {
	reference  string
	returnType string
	state      string
	revision   int
}

func (p *ViewProjector) applyAccreditation(ctx context.Context, tx pgx.Tx, event Event,
	payload inboxPayload,
) error {
	views, err := accreditationViews(ctx, tx, payload)
	if err != nil || len(views) == 0 {
		return err
	}
	now := p.clock.Now().UTC()
	actor := lifecycleActorFor(payload)
	active := accreditationActive(payload)
	for _, view := range views {
		updated, err := updateExemptionView(ctx, tx, view, event.ID, payload.EffectiveDate, active, now)
		if err != nil {
			return err
		}
		if active {
			if err := cancelExemptObligations(ctx, tx, updated, event.ID, actor,
				payload.EffectiveDate, now); err != nil {
				return err
			}
			continue
		}
		if err := p.restoreExemptObligations(ctx, tx, updated, event.ID, actor,
			payload.EffectiveDate, now); err != nil {
			return err
		}
	}
	return nil
}

func (p *ViewProjector) applyDormant(ctx context.Context, tx pgx.Tx, event Event,
	payload inboxPayload,
) error {
	views, err := registrationViewsByTaxpayerForUpdate(ctx, tx, payload.TaxpayerReference)
	if err != nil || len(views) == 0 {
		return err
	}
	now := p.clock.Now().UTC()
	actor := lifecycleActorFor(payload)
	for _, view := range views {
		updated, err := updateDormantView(ctx, tx, view, event.ID, payload.EffectiveDate, now)
		if err != nil {
			return err
		}
		if p.pack == nil || !p.pack.WaivesDormantDuties() {
			continue
		}
		waiver := dormantWaiver{
			sourceEvent: event.ID, actor: actor, day: payload.EffectiveDate,
			pack: p.pack, now: now,
		}
		if err := waiveDormantObligations(ctx, tx, updated, waiver); err != nil {
			return err
		}
	}
	return nil
}

func lifecycleActorFor(payload inboxPayload) string {
	if payload.Actor == "" {
		return lifecycleActor
	}
	return payload.Actor
}

func accreditationActive(payload inboxPayload) bool {
	switch payload.NextState {
	case accreditationStateActive:
		return true
	case parentStateSuspended, "revoked", "expired", "withdrawn":
		return false
	}
	if payload.Action == "accreditation_exemption_suspended" {
		return false
	}
	return strings.HasSuffix(payload.Action, "_approved")
}

func accreditationViews(ctx context.Context, tx pgx.Tx,
	payload inboxPayload,
) ([]RegistrationView, error) {
	if payload.RegistrationReference != "" {
		return accreditationViewByRegistration(ctx, tx, payload)
	}
	taxpayer := payload.TaxpayerReference
	if taxpayer == "" {
		taxpayer = payload.Target
	}
	if taxpayer == "" {
		return nil, nil
	}
	views, err := registrationViewsForExemption(ctx, tx, taxpayer,
		payload.TaxpayerReference != "")
	if err != nil {
		return nil, err
	}
	return filterExemptionViews(views, payload), nil
}

func accreditationViewByRegistration(ctx context.Context, tx pgx.Tx,
	payload inboxPayload,
) ([]RegistrationView, error) {
	view, found, err := loadRegistrationViewForUpdate(ctx, tx, payload.RegistrationReference)
	if err != nil || !found {
		return nil, err
	}
	if !exemptionTaxMatches(view, payload) {
		return nil, nil
	}
	return []RegistrationView{view}, nil
}

func registrationViewsForExemption(ctx context.Context, tx pgx.Tx,
	reference string, byTaxpayer bool,
) ([]RegistrationView, error) {
	views, err := registrationViewsByTaxpayerForUpdate(ctx, tx, reference)
	if err != nil || len(views) > 0 || byTaxpayer {
		return views, err
	}
	return registrationViewsByPartyForUpdate(ctx, tx, reference)
}

func filterExemptionViews(views []RegistrationView, payload inboxPayload) []RegistrationView {
	out := make([]RegistrationView, 0, len(views))
	for _, view := range views {
		if exemptionTaxMatches(view, payload) {
			out = append(out, view)
		}
	}
	return out
}

func exemptionTaxMatches(view RegistrationView, payload inboxPayload) bool {
	return payload.TaxType == "" || view.TaxType == payload.TaxType
}

func registrationViewsByPartyForUpdate(ctx context.Context, tx pgx.Tx,
	party string,
) ([]RegistrationView, error) {
	rows, err := tx.Query(ctx,
		`SELECT `+registrationViewColumns+` FROM registration_view
		 WHERE registration_reference IN (
			SELECT registration_reference FROM registration_view_fact
			WHERE kind = $2 AND value->>'party_reference' = $1)
		 ORDER BY registration_reference FOR UPDATE`, party, FactAssignment)
	if err != nil {
		return nil, fmt.Errorf("load registration views for party %s: %w", party, err)
	}
	defer rows.Close()
	var views []RegistrationView
	for rows.Next() {
		view, scanErr := scanRegistrationView(rows)
		if scanErr != nil {
			return nil, fmt.Errorf("scan registration view for party %s: %w", party, scanErr)
		}
		views = append(views, view)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate registration views for party %s: %w", party, err)
	}
	return views, nil
}

func updateExemptionView(ctx context.Context, tx pgx.Tx, view RegistrationView,
	eventID, day string, active bool, now time.Time,
) (RegistrationView, error) {
	if view.Exempt != active {
		if _, err := tx.Exec(ctx,
			`UPDATE registration_view SET exempt = $2, revision = revision + 1
			 WHERE registration_reference = $1`,
			view.RegistrationReference, active); err != nil {
			return RegistrationView{}, fmt.Errorf("update exemption on registration %s: %w",
				view.RegistrationReference, err)
		}
		view.Exempt = active
		view.Revision++
	}
	fact := viewFact{
		Kind:          FactExemption,
		EffectiveFrom: day,
		Value:         exemptionFactValue{Dormant: view.Dormant, Exempt: active},
		SourceEvent:   eventID,
		RecordedAt:    now,
	}
	if err := appendFact(ctx, tx, view.RegistrationReference, fact, now); err != nil {
		return RegistrationView{}, err
	}
	return view, nil
}

func updateDormantView(ctx context.Context, tx pgx.Tx, view RegistrationView,
	eventID, day string, now time.Time,
) (RegistrationView, error) {
	if view.ParentState != parentStateDormant || !view.Dormant {
		if _, err := tx.Exec(ctx,
			`UPDATE registration_view SET parent_state = $2, dormant = true, revision = revision + 1
			 WHERE registration_reference = $1`,
			view.RegistrationReference, parentStateDormant); err != nil {
			return RegistrationView{}, fmt.Errorf("update dormancy on registration %s: %w",
				view.RegistrationReference, err)
		}
		view.ParentState = parentStateDormant
		view.Dormant = true
		view.Revision++
	}
	stateFact := viewFact{
		Kind:          FactState,
		EffectiveFrom: day,
		Value:         stateFactValue{ParentState: parentStateDormant, State: view.State},
		SourceEvent:   eventID,
		RecordedAt:    now,
	}
	if err := appendFact(ctx, tx, view.RegistrationReference, stateFact, now); err != nil {
		return RegistrationView{}, err
	}
	dormancyFact := viewFact{
		Kind:          FactExemption,
		EffectiveFrom: day,
		Value:         exemptionFactValue{Dormant: true, Exempt: view.Exempt},
		SourceEvent:   eventID,
		RecordedAt:    now,
	}
	if err := appendFact(ctx, tx, view.RegistrationReference, dormancyFact, now); err != nil {
		return RegistrationView{}, err
	}
	return view, nil
}

func cancelExemptObligations(ctx context.Context, tx pgx.Tx, view RegistrationView,
	sourceEvent, actor, day string, now time.Time,
) error {
	obligations, err := lockCancellableObligations(ctx, tx, view.RegistrationReference, day)
	if err != nil {
		return err
	}
	for _, obligation := range obligations {
		if err := cancelExemptObligation(ctx, tx, view, obligation, sourceEvent, actor, now); err != nil {
			return err
		}
	}
	return nil
}

func cancelExemptObligation(ctx context.Context, tx pgx.Tx, view RegistrationView,
	obligation cancellableObligation, sourceEvent, actor string, now time.Time,
) error {
	tag, err := tx.Exec(ctx,
		`UPDATE obligation SET state = $2, cancel_reason = $3, revision = revision + 1
		 WHERE reference = $1 AND revision = $4 AND state = $5`,
		obligation.reference, ObligationCancelled, obligationCauseExemption,
		obligation.revision, obligation.state)
	if err != nil {
		return fmt.Errorf("cancel exemption obligation %s: %w", obligation.reference, err)
	}
	if tag.RowsAffected() != 1 {
		return fmt.Errorf("cancel exemption obligation %s: state changed concurrently", obligation.reference)
	}
	if err := appendMovedObligationHistory(ctx, tx, obligationHistoryMove{
		reference: obligation.reference, fromState: obligation.state,
		toState: ObligationCancelled, cause: obligationCauseExemption,
		sourceEvent: sourceEvent, actor: actor, now: now,
	}); err != nil {
		return err
	}
	return publishObligationCancelledCause(ctx, tx, view, obligation.reference,
		sourceEvent, obligationCauseExemption, now)
}

func (p *ViewProjector) restoreExemptObligations(ctx context.Context, tx pgx.Tx,
	view RegistrationView, sourceEvent, actor, day string, now time.Time,
) error {
	obligations, err := lockRestorableForReason(ctx, tx, view.RegistrationReference,
		day, obligationCauseExemption)
	if err != nil {
		return err
	}
	action := lifecycleAction{sourceEvent: sourceEvent, actor: actor, day: day, now: now}
	for _, obligation := range obligations {
		if err := restoreCancelledObligation(ctx, tx, view, obligation, action,
			obligationCauseExemption); err != nil {
			return err
		}
	}
	if p.pack == nil || view.ViewState != ViewReady || !registrationDerivable(view, p.pack) {
		return nil
	}
	err = ReconcileObligations(ctx, tx, ReconcileInput{
		View: view, Pack: p.pack, AsOf: day, PeriodsEndingAfter: day,
		SourceEvent: sourceEvent, Actor: actor, Now: now,
	})
	if err != nil && !isRegistrationNotEligible(err) {
		return err
	}
	return nil
}

type dormantWaiver struct {
	sourceEvent string
	actor       string
	day         string
	pack        *countrypack.Pack
	now         time.Time
}

func waiveDormantObligations(ctx context.Context, tx pgx.Tx, view RegistrationView,
	waiver dormantWaiver,
) error {
	obligations, err := lockDormantObligations(ctx, tx, view.RegistrationReference)
	if err != nil {
		return err
	}
	for _, obligation := range obligations {
		if !nilEligibleReturnType(waiver.pack, obligation.returnType, waiver.day) {
			continue
		}
		if err := waiveDormantObligation(ctx, tx, obligation,
			waiver.sourceEvent, waiver.actor, waiver.now); err != nil {
			return err
		}
	}
	return nil
}

func lockDormantObligations(ctx context.Context, tx pgx.Tx,
	registration string,
) ([]dormantObligation, error) {
	rows, err := tx.Query(ctx,
		`SELECT reference, return_type, state, revision FROM obligation
		 WHERE registration_reference = $1
		   AND state IN ('scheduled', 'open', 'overdue', 'escalated')
		   AND filed_return = ''
		 ORDER BY period_start, reference FOR UPDATE`, registration)
	if err != nil {
		return nil, fmt.Errorf("lock dormant obligations for %s: %w", registration, err)
	}
	defer rows.Close()
	var obligations []dormantObligation
	for rows.Next() {
		var obligation dormantObligation
		if err := rows.Scan(&obligation.reference, &obligation.returnType,
			&obligation.state, &obligation.revision); err != nil {
			return nil, fmt.Errorf("scan dormant obligation for %s: %w", registration, err)
		}
		obligations = append(obligations, obligation)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate dormant obligations for %s: %w", registration, err)
	}
	return obligations, nil
}

func nilEligibleReturnType(pack *countrypack.Pack, returnType, day string) bool {
	if pack == nil {
		return false
	}
	if def, found := pack.ReturnDefinition(returnType, day); found {
		return len(def.NilTemplate) > 0
	}
	for _, def := range pack.Filing.Definitions {
		if def.ReturnType == returnType && len(def.NilTemplate) > 0 {
			return true
		}
	}
	return false
}

func waiveDormantObligation(ctx context.Context, tx pgx.Tx, obligation dormantObligation,
	sourceEvent, actor string, now time.Time,
) error {
	tag, err := tx.Exec(ctx,
		`UPDATE obligation SET state = $2, cancel_reason = $3, revision = revision + 1
		 WHERE reference = $1 AND revision = $4 AND state = $5`,
		obligation.reference, obligationStateWaived, obligationCauseDormant,
		obligation.revision, obligation.state)
	if err != nil {
		return fmt.Errorf("waive dormant obligation %s: %w", obligation.reference, err)
	}
	if tag.RowsAffected() != 1 {
		return fmt.Errorf("waive dormant obligation %s: state changed concurrently", obligation.reference)
	}
	return appendMovedObligationHistory(ctx, tx, obligationHistoryMove{
		reference: obligation.reference, fromState: obligation.state,
		toState: obligationStateWaived, cause: obligationCauseDormant,
		sourceEvent: sourceEvent, actor: actor, now: now,
	})
}
