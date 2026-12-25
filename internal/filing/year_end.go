package filing

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/filing/calendar"
)

// ErrYearEndPeriodTooLong marks a year-end fact whose transitional period
// exceeds the pack's maximum.
var ErrYearEndPeriodTooLong = errors.New("year_end_period_too_long")

const obligationCauseYearEnd = "year_end"

type staleViewRejection struct {
	err error
}

func (e *staleViewRejection) Error() string       { return e.err.Error() }
func (e *staleViewRejection) Unwrap() error       { return e.err }
func (*staleViewRejection) commitRejection() bool { return true }

type yearEndTransition struct {
	Start  string
	End    string
	Months int
}

type yearEndPlan struct {
	View       RegistrationView
	ReturnType string
	NewEnd     string
	Anchor     string
	Transition yearEndTransition
	Rejection  error
}

type yearEndWrite struct {
	event   Event
	payload inboxPayload
	now     time.Time
	plan    yearEndPlan
}

func (p *ViewProjector) applyYearEnd(ctx context.Context, tx pgx.Tx, event Event, payload inboxPayload) error {
	if p.pack == nil {
		return fmt.Errorf("apply year end change: pack unavailable")
	}
	now := p.clock.Now().UTC()
	anchor, err := p.yearEndAnchor(event, payload, now)
	if err != nil {
		return err
	}
	views, err := yearEndViews(ctx, tx, payload)
	if err != nil {
		return err
	}
	plans, err := yearEndPlans(p.pack, views, payload, anchor)
	if err != nil {
		return err
	}
	for _, plan := range plans {
		if plan.Rejection != nil {
			if err := markViewStale(ctx, tx, plan.View.RegistrationReference, 0); err != nil {
				return err
			}
			return &staleViewRejection{err: plan.Rejection}
		}
		if err := applyYearEndPlan(ctx, tx, p.pack, event, payload, now, plan); err != nil {
			return err
		}
	}
	return nil
}

func (p *ViewProjector) yearEndAnchor(event Event, payload inboxPayload, now time.Time) (string, error) {
	if validDay(payload.EffectiveDate) {
		return payload.EffectiveDate, nil
	}
	source := event.Time
	if source.IsZero() {
		source = now
	}
	day, err := p.pack.LocalDay(source)
	if err != nil {
		return "", fmt.Errorf("apply year end change local day: %w", err)
	}
	return day, nil
}

func yearEndPlans(pack *countrypack.Pack, views []RegistrationView,
	payload inboxPayload, anchor string,
) ([]yearEndPlan, error) {
	plans := make([]yearEndPlan, 0, len(views))
	for _, view := range views {
		plan, relevant, err := yearEndPlanFor(pack, view, payload, anchor)
		if err != nil {
			return nil, err
		}
		if relevant {
			plans = append(plans, plan)
		}
	}
	return plans, nil
}

func yearEndPlanFor(pack *countrypack.Pack, view RegistrationView,
	payload inboxPayload, anchor string,
) (yearEndPlan, bool, error) {
	if view.ViewState != ViewReady || view.State == registrationStateClosed || !isIncomeView(pack, view) {
		return yearEndPlan{}, false, nil
	}
	oldEnd := payload.PreviousYearEnd
	if !validYearEnd(oldEnd) {
		oldEnd = view.FiscalYearEnd
	}
	if oldEnd == "" {
		oldEnd = pack.Taxes.FiscalYearEnd
	}
	newEnd := payload.NewYearEnd
	if oldEnd == newEnd {
		return yearEndPlan{}, false, nil
	}
	returnType, found := returnTypeFor(pack, view.TaxType, view.Frequency)
	if !found {
		return yearEndPlan{}, false, nil
	}
	transition, err := yearEndTransitionFor(view.EffectiveStart, oldEnd, newEnd, anchor)
	if err != nil {
		return yearEndPlan{}, false, fmt.Errorf("derive year end change for %s: %w",
			view.RegistrationReference, err)
	}
	plan := yearEndPlan{
		View: view, ReturnType: returnType.Code, NewEnd: newEnd,
		Anchor: anchor, Transition: transition,
	}
	limit := pack.ProfileFollowUp.MaxTransitionalMonths
	if limit > 0 && transition.Months > limit {
		plan.Rejection = fmt.Errorf("%w: transitional period of %d months exceeds pack maximum of %d",
			ErrYearEndPeriodTooLong, transition.Months, limit)
	}
	return plan, true, nil
}

func yearEndViews(ctx context.Context, tx pgx.Tx, payload inboxPayload) ([]RegistrationView, error) {
	if payload.RegistrationReference != "" {
		view, found, err := loadRegistrationViewForUpdate(ctx, tx, payload.RegistrationReference)
		if err != nil || !found {
			return nil, err
		}
		if payload.TaxpayerReference != "" && view.TaxpayerReference != payload.TaxpayerReference {
			return nil, nil
		}
		return []RegistrationView{view}, nil
	}
	taxpayer := payload.TaxpayerReference
	if taxpayer == "" {
		return nil, nil
	}
	rows, err := tx.Query(ctx,
		`SELECT `+registrationViewColumns+` FROM registration_view
		 WHERE taxpayer_reference = $1 ORDER BY registration_reference FOR UPDATE`, taxpayer)
	if err != nil {
		return nil, fmt.Errorf("load registration views for taxpayer %s: %w", taxpayer, err)
	}
	defer rows.Close()
	var views []RegistrationView
	for rows.Next() {
		view, scanErr := scanRegistrationView(rows)
		if scanErr != nil {
			return nil, fmt.Errorf("scan registration view for taxpayer %s: %w", taxpayer, scanErr)
		}
		views = append(views, view)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate registration views for taxpayer %s: %w", taxpayer, err)
	}
	return views, nil
}

func isIncomeView(pack *countrypack.Pack, view RegistrationView) bool {
	if pack == nil {
		return false
	}
	tax, found := pack.TaxDefinition(view.TaxType)
	return found && tax.Eligibility == countrypack.TaxTypeIncome
}

// yearEndTransitionFor derives the one transitional period from the old
// fiscal year start containing the effective day through the first new year
// end on or after it.
func yearEndTransitionFor(effectiveStart, oldYearEnd, newYearEnd, anchor string) (yearEndTransition, error) {
	if !validDay(effectiveStart) || !validYearEnd(oldYearEnd) || !validYearEnd(newYearEnd) || !validDay(anchor) {
		return yearEndTransition{}, fmt.Errorf("year end transition input is invalid")
	}
	start, err := oldFiscalYearStart(effectiveStart, oldYearEnd, anchor)
	if err != nil {
		return yearEndTransition{}, err
	}
	end, err := newYearEndExclusive(newYearEnd, anchor, effectiveStart)
	if err != nil {
		return yearEndTransition{}, err
	}
	return yearEndTransition{Start: start, End: end, Months: transitionalMonths(start, end)}, nil
}

func oldFiscalYearStart(effectiveStart, oldYearEnd, anchor string) (string, error) {
	if anchor < effectiveStart {
		anchor = effectiveStart
	}
	periods, err := calendar.Periods(calendar.Schedule{
		Frequency: "annual", YearEnd: oldYearEnd, EffectiveStart: effectiveStart, Through: anchor,
	})
	if err != nil {
		return "", err
	}
	for _, period := range periods {
		if period.Start <= anchor && anchor < period.End {
			return period.Start, nil
		}
	}
	return periods[len(periods)-1].Start, nil
}

func newYearEndExclusive(newYearEnd, anchor, effectiveStart string) (string, error) {
	if anchor < effectiveStart {
		anchor = effectiveStart
	}
	periods, err := calendar.Periods(calendar.Schedule{
		Frequency: "annual", YearEnd: newYearEnd, EffectiveStart: anchor, Through: anchor,
	})
	if err != nil {
		return "", err
	}
	return periods[0].End, nil
}

func transitionalMonths(start, endExclusive string) int {
	startDay, _ := time.Parse(time.DateOnly, start)
	endDay, _ := time.Parse(time.DateOnly, endExclusive)
	lastOld := startDay.AddDate(0, 0, -1)
	lastNew := endDay.AddDate(0, 0, -1)
	months := (lastNew.Year()-lastOld.Year())*int(time.December) +
		int(lastNew.Month()-lastOld.Month())
	if months < 1 {
		months = 1
	}
	return months
}

func applyYearEndPlan(ctx context.Context, tx pgx.Tx, pack *countrypack.Pack, event Event,
	payload inboxPayload, now time.Time, plan yearEndPlan,
) error {
	returnType, found := pack.ReturnType(plan.ReturnType)
	if !found {
		return fmt.Errorf("apply year end change: return type %q unavailable", plan.ReturnType)
	}
	obligations, err := loadYearEndObligations(ctx, tx, plan.View.RegistrationReference, plan.ReturnType)
	if err != nil {
		return err
	}
	effectiveStart := yearEndEffectiveStart(obligations, plan.Transition)
	desired, hasTransitional, err := yearEndDesired(pack, plan, returnType, effectiveStart, now)
	if err != nil {
		return err
	}
	write := yearEndWrite{event: event, payload: payload, now: now, plan: plan}
	if err := applyDesiredYearEndObligations(ctx, tx, pack, write,
		obligations, desired, hasTransitional); err != nil {
		return err
	}
	desiredKeys := make(map[string]bool, len(desired))
	for _, obligation := range desired {
		desiredKeys[obligationKey(obligation.ReturnType, obligation.PeriodStart)] = true
	}
	if err := cancelSupersededYearEndObligations(ctx, tx, write,
		obligations, desiredKeys); err != nil {
		return err
	}
	return applyYearEndView(ctx, tx, plan, event, now)
}

func yearEndEffectiveStart(obligations []Obligation, transition yearEndTransition) string {
	effectiveStart := transition.Start
	for _, obligation := range obligations {
		if obligation.State == obligationStateFiled &&
			obligation.PeriodStart < transition.End && obligation.PeriodEnd > transition.Start &&
			obligation.PeriodEnd > effectiveStart {
			effectiveStart = obligation.PeriodEnd
		}
	}
	return effectiveStart
}

func yearEndDesired(pack *countrypack.Pack, plan yearEndPlan, returnType countrypack.ReturnType,
	effectiveStart string, now time.Time,
) ([]Obligation, bool, error) {
	desired := make([]Obligation, 0, 4)
	hasTransitional := effectiveStart < plan.Transition.End
	if hasTransitional {
		transitional, err := yearEndObligation(plan.View, plan.ReturnType, returnType, pack,
			effectiveStart, plan.Transition.End)
		if err != nil {
			return nil, false, err
		}
		desired = append(desired, transitional)
	}
	normalStart := plan.Transition.End
	if effectiveStart > normalStart {
		normalStart = effectiveStart
	}
	normal, err := normalYearEndObligations(pack, plan, returnType, normalStart, now)
	if err != nil {
		return nil, false, err
	}
	desired = append(desired, normal...)
	return desired, hasTransitional, nil
}

func normalYearEndObligations(pack *countrypack.Pack, plan yearEndPlan,
	returnType countrypack.ReturnType, normalStart string, now time.Time,
) ([]Obligation, error) {
	asOf, err := pack.LocalDay(now)
	if err != nil {
		return nil, fmt.Errorf("apply year end change local day: %w", err)
	}
	through, err := horizonThrough(asOf, pack.Filing.ObligationHorizonMonths)
	if err != nil || normalStart > through {
		return nil, err
	}
	periods, err := calendar.Periods(calendar.Schedule{
		Frequency: plan.View.Frequency, YearEnd: plan.NewEnd,
		EffectiveStart: normalStart, Through: through,
	})
	if err != nil {
		return nil, fmt.Errorf("derive normal years after year end change: %w", err)
	}
	out := make([]Obligation, 0, len(periods))
	for _, period := range periods {
		obligation, err := yearEndObligation(plan.View, plan.ReturnType, returnType, pack,
			period.Start, period.End)
		if err != nil {
			return nil, err
		}
		out = append(out, obligation)
	}
	return out, nil
}

func applyDesiredYearEndObligations(ctx context.Context, tx pgx.Tx, pack *countrypack.Pack,
	write yearEndWrite, obligations, desired []Obligation, hasTransitional bool,
) error {
	existing := make(map[string]Obligation, len(obligations))
	for _, obligation := range obligations {
		existing[obligationKey(obligation.ReturnType, obligation.PeriodStart)] = obligation
	}
	for index, obligation := range desired {
		key := obligationKey(obligation.ReturnType, obligation.PeriodStart)
		current, found := existing[key]
		if found && current.State == obligationStateFiled {
			continue
		}
		if found {
			if err := updateYearEndObligation(ctx, tx, write.event, write.payload, write.now,
				current, obligation); err != nil {
				return err
			}
			continue
		}
		cause := obligationCauseDerived
		if index == 0 && hasTransitional {
			cause = obligationCauseYearEnd
		}
		if _, err := storeObligationWithCause(ctx, tx, ReconcileInput{
			View: write.plan.View, Pack: pack, AsOf: write.plan.Anchor,
			SourceEvent: write.event.ID, Actor: write.payload.Actor, Now: write.now,
		}, obligation, cause); err != nil {
			return err
		}
	}
	return nil
}

func cancelSupersededYearEndObligations(ctx context.Context, tx pgx.Tx,
	write yearEndWrite, obligations []Obligation, desiredKeys map[string]bool,
) error {
	for _, obligation := range obligations {
		if desiredKeys[obligationKey(obligation.ReturnType, obligation.PeriodStart)] {
			continue
		}
		if obligation.State == obligationStateFiled || obligation.State == ObligationCancelled ||
			obligation.State == obligationStateWaived ||
			obligation.PeriodStart < write.plan.Transition.Start {
			continue
		}
		if err := cancelYearEndObligation(ctx, tx, write.plan.View, write.event,
			write.payload, write.now, obligation); err != nil {
			return err
		}
	}
	return nil
}

func applyYearEndView(ctx context.Context, tx pgx.Tx, plan yearEndPlan, event Event, now time.Time) error {
	_, err := tx.Exec(ctx,
		`UPDATE registration_view SET fiscal_year_end = $2, revision = revision + 1
		 WHERE registration_reference = $1`, plan.View.RegistrationReference, plan.NewEnd)
	if err != nil {
		return fmt.Errorf("update registration view year end %s: %w", plan.View.RegistrationReference, err)
	}
	fact := viewFact{
		Kind: FactYearEnd, EffectiveFrom: plan.Anchor,
		Value:       yearEndFactValue{FiscalYearEnd: plan.NewEnd},
		SourceEvent: event.ID, RecordedAt: now,
	}
	return appendFact(ctx, tx, plan.View.RegistrationReference, fact, now)
}

func yearEndObligation(view RegistrationView, returnTypeCode string,
	returnType countrypack.ReturnType, pack *countrypack.Pack, start, end string,
) (Obligation, error) {
	period := calendar.Period{Start: start, End: end}
	due, err := calendar.ComputeDueDates(period, returnType, pack.Calendar)
	if err != nil {
		return Obligation{}, fmt.Errorf("year end obligation due dates: %w", err)
	}
	return Obligation{
		Reference:             ObligationReference(view.RegistrationReference, returnTypeCode, start),
		RegistrationReference: view.RegistrationReference,
		ReturnType:            returnTypeCode,
		PeriodStart:           start,
		PeriodEnd:             end,
		OpensOn:               due.OpensOn,
		StatutoryDueDate:      due.StatutoryDueDate,
		EffectiveDueDate:      due.EffectiveDueDate,
		State:                 ObligationScheduled,
		Revision:              1,
	}, nil
}

func loadYearEndObligations(ctx context.Context, tx pgx.Tx,
	registrationReference, returnType string,
) ([]Obligation, error) {
	rows, err := tx.Query(ctx,
		`SELECT reference, registration_reference, return_type, period_start, period_end,
		        opens_on, statutory_due_date, effective_due_date, state, cancel_reason, revision
		 FROM obligation
		 WHERE registration_reference = $1 AND return_type = $2
		 ORDER BY period_start FOR UPDATE`, registrationReference, returnType)
	if err != nil {
		return nil, fmt.Errorf("load obligations for year end change %s: %w", registrationReference, err)
	}
	defer rows.Close()
	var out []Obligation
	for rows.Next() {
		var obligation Obligation
		if err := rows.Scan(&obligation.Reference, &obligation.RegistrationReference,
			&obligation.ReturnType, &obligation.PeriodStart, &obligation.PeriodEnd,
			&obligation.OpensOn, &obligation.StatutoryDueDate, &obligation.EffectiveDueDate,
			&obligation.State, &obligation.CancelReason, &obligation.Revision); err != nil {
			return nil, fmt.Errorf("scan obligation for year end change: %w", err)
		}
		out = append(out, obligation)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate obligations for year end change: %w", err)
	}
	return out, nil
}

func updateYearEndObligation(ctx context.Context, tx pgx.Tx, event Event, payload inboxPayload,
	now time.Time, current, desired Obligation,
) error {
	newState := current.State
	if newState == "" || newState == ObligationCancelled || newState == obligationStateWaived {
		newState = ObligationScheduled
	}
	tag, err := tx.Exec(ctx,
		`UPDATE obligation SET period_end = $2, opens_on = $3, statutory_due_date = $4,
		        effective_due_date = $5, cancel_reason = '', state = $6, revision = revision + 1
		 WHERE reference = $1 AND revision = $7`,
		current.Reference, desired.PeriodEnd, desired.OpensOn, desired.StatutoryDueDate,
		desired.EffectiveDueDate, newState, current.Revision)
	if err != nil {
		return fmt.Errorf("update obligation %s for year end change: %w", current.Reference, err)
	}
	if tag.RowsAffected() != 1 {
		return fmt.Errorf("update obligation %s for year end change: state changed concurrently", current.Reference)
	}
	sequence, err := nextObligationHistorySequence(ctx, tx, current.Reference)
	if err != nil {
		return err
	}
	return appendObligationHistoryRow(ctx, tx, obligationHistoryRow{
		reference: current.Reference, sequence: sequence,
		fromState: current.State, toState: newState,
		cause: obligationCauseYearEnd, sourceEvent: event.ID,
		actor: payload.Actor, now: now,
	})
}

func cancelYearEndObligation(ctx context.Context, tx pgx.Tx, view RegistrationView, event Event,
	payload inboxPayload, now time.Time, obligation Obligation,
) error {
	tag, err := tx.Exec(ctx,
		`UPDATE obligation SET state = $2, cancel_reason = $3, revision = revision + 1
		 WHERE reference = $1 AND revision = $4`,
		obligation.Reference, ObligationCancelled, obligationCauseYearEnd, obligation.Revision)
	if err != nil {
		return fmt.Errorf("cancel obligation %s for year end change: %w", obligation.Reference, err)
	}
	if tag.RowsAffected() != 1 {
		return fmt.Errorf("cancel obligation %s for year end change: state changed concurrently", obligation.Reference)
	}
	sequence, err := nextObligationHistorySequence(ctx, tx, obligation.Reference)
	if err != nil {
		return err
	}
	if err := appendObligationHistoryRow(ctx, tx, obligationHistoryRow{
		reference: obligation.Reference, sequence: sequence,
		fromState: obligation.State, toState: ObligationCancelled,
		cause: obligationCauseYearEnd, sourceEvent: event.ID,
		actor: payload.Actor, now: now,
	}); err != nil {
		return err
	}
	payloadCancelled := ObligationCancelledPayload{
		Obligation: obligation.Reference, Cause: obligationCauseYearEnd, SourceEvent: event.ID,
	}
	return publishObligationChange(ctx, tx, view, obligationEventChange{
		eventID:   "obligation-cancelled:" + obligation.Reference + ":" + event.ID,
		action:    ActionObligationCancelled,
		reference: obligation.Reference,
		payload:   payloadCancelled,
		now:       now,
	})
}
