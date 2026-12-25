package filing

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/domain"
	"github.com/mtjikuzu/civiclevy/internal/filing/calendar"
)

// ActionObligationCreated is the Filing event published for each newly
// derived obligation.
const ActionObligationCreated = "obligation_created"

// ActionObligationOverdue is the Filing event published when the daily run
// records that an obligation has become overdue.
const ActionObligationOverdue = "obligation_overdue"

// ActionObligationEscalated is the Filing event published when the daily run
// records that an obligation has reached its escalation day.
const ActionObligationEscalated = "obligation_escalated"

// ObligationScheduled is the state a newly derived obligation starts in.
const ObligationScheduled = "scheduled"

// ObligationOpen is the state of an obligation whose filing window has opened.
const ObligationOpen = "open"

// ObligationOverdue is the state of an open obligation past its effective due
// date with no accepted return.
const ObligationOverdue = "overdue"

// ObligationEscalated is the state of an overdue obligation that reached the
// pack escalation day for its tax type and segment with no accepted return.
const ObligationEscalated = "escalated"

// ObligationCancelled is the state of a period removed by a registry fact.
const ObligationCancelled = "cancelled"

// ActionObligationWaived is the Filing event published when a waiver takes
// effect on an obligation.
const ActionObligationWaived = "obligation_waived"

// ObligationWaived is the state of a period whose filing duty was waived.
const ObligationWaived = "waived"

// ReviewFlagFinalPeriodMismatch marks an obligation whose final period was
// already filed for the full original period when deregistration started.
const ReviewFlagFinalPeriodMismatch = "final_period_mismatch"

const (
	obligationReferencePrefix = "obligation-"
	obligationCauseDerived    = "derived"
	obligationCauseOpened     = "opened"
	obligationCauseOverdue    = "overdue"
	obligationCauseEscalated  = "escalated"
	obligationCauseWaiver     = "waiver"
)

// Obligation is one derived filing duty for a registration, return type and
// period. PeriodEnd is exclusive.
type Obligation struct {
	Reference             string
	RegistrationReference string
	ReturnType            string
	PeriodStart           string
	PeriodEnd             string
	OpensOn               string
	StatutoryDueDate      string
	EffectiveDueDate      string
	ExtendedDueDate       string
	State                 string
	CancelReason          string
	FinalPeriod           bool
	OriginalPeriodEnd     string
	FiledReturn           string
	FirstFiledOn          string
	EscalatedOn           string
	ReviewFlag            string
	Revision              int
}

// ObligationClockState computes the state an obligation has on the given
// statutory local day. Terminal and escalated stored states stay as stored;
// time-driven states follow opens_on, the effective due date and the optional
// pack escalation day (default 90) without writing.
func ObligationClockState(obligation Obligation, day string, escalationDays ...int) string {
	switch obligation.State {
	case "filed", "cancelled", "waived":
		return obligation.State
	}
	if day < obligation.OpensOn {
		return ObligationScheduled
	}
	if day <= obligation.EffectiveDueDate {
		return ObligationOpen
	}
	if obligation.State == ObligationEscalated {
		return obligation.State
	}
	threshold := escalationThreshold(escalationDays)
	if threshold > 0 {
		days, err := daysOverdue(day, obligation.EffectiveDueDate)
		if err == nil && days > threshold {
			return ObligationEscalated
		}
	}
	return ObligationOverdue
}

// ObligationWaivedPayload is the typed payload of an obligation_waived Filing
// event.
type ObligationWaivedPayload struct {
	Obligation string `json:"obligation"`
	Cause      string `json:"cause"`
}

// Schema names the version 1 obligation_waived payload.
func (ObligationWaivedPayload) Schema() domain.PayloadSchema {
	return domain.VersionOne("ObligationWaived")
}

// ObligationOverduePayload is the typed payload of an obligation_overdue
// Filing event.
type ObligationOverduePayload struct {
	Obligation            string `json:"obligation"`
	RegistrationReference string `json:"registration_reference"`
	DueDate               string `json:"due_date"`
	DaysOverdue           int    `json:"days_overdue"`
}

// Schema names the version 1 obligation_overdue payload.
func (ObligationOverduePayload) Schema() domain.PayloadSchema {
	return domain.VersionOne("ObligationOverdue")
}

// ObligationEscalatedPayload is the typed payload of an obligation_escalated
// Filing event.
type ObligationEscalatedPayload struct {
	Obligation            string `json:"obligation"`
	RegistrationReference string `json:"registration_reference"`
	DueDate               string `json:"due_date"`
	DaysOverdue           int    `json:"days_overdue"`
}

// Schema names the version 1 obligation_escalated payload.
func (ObligationEscalatedPayload) Schema() domain.PayloadSchema {
	return domain.VersionOne("ObligationEscalated")
}

// ObligationCreatedPayload is the typed payload of an obligation_created
// Filing event.
type ObligationCreatedPayload struct {
	Obligation            string `json:"obligation"`
	RegistrationReference string `json:"registration_reference"`
	ReturnType            string `json:"return_type"`
	PeriodStart           string `json:"period_start"`
	PeriodEnd             string `json:"period_end"`
	OpensOn               string `json:"opens_on"`
	StatutoryDueDate      string `json:"statutory_due_date"`
	EffectiveDueDate      string `json:"effective_due_date"`
}

// Schema names the version 1 obligation_created payload.
func (ObligationCreatedPayload) Schema() domain.PayloadSchema {
	return domain.VersionOne("ObligationCreated")
}

// ObligationReference returns the stable reference for one registration,
// return type and period start.
func ObligationReference(registrationReference, returnType, periodStart string) string {
	sum := sha256.Sum256([]byte(registrationReference + "\x00" + returnType + "\x00" + periodStart))
	return obligationReferencePrefix + hex.EncodeToString(sum[:16])
}

// DeriveObligations computes the periods an active, scheduled, non-exempt,
// non-dormant registration owes from its effective start through the pack's
// horizon. Periods whose window had opened when Filing learned of the
// registration are back periods: they are returned open with the pack grace
// due date. It is a pure function of the view facts, the pack and the
// statutory local day.
func DeriveObligations(view RegistrationView, pack *countrypack.Pack, asOf string) ([]Obligation, error) {
	return deriveObligations(view, pack, asOf, "")
}

func deriveObligations(view RegistrationView, pack *countrypack.Pack, asOf, learnedOn string) ([]Obligation, error) {
	return deriveObligationsThrough(view, pack, asOf, "", learnedOn)
}

func deriveObligationsThrough(view RegistrationView, pack *countrypack.Pack, asOf, through, learnedOn string) ([]Obligation, error) {
	if learnedOn == "" {
		learnedOn = viewLearnedOn(pack, view, asOf)
	}
	if view.ViewState != "" && view.ViewState != ViewReady {
		return nil, domain.NewConflict(domain.ReasonRegistrationViewNotReady, "/registration_reference",
			"registration view is missing or stale; repair it from the registry snapshot before deriving obligations")
	}
	if view.RegistrationReference == "" {
		return nil, fmt.Errorf("derive obligations: registration reference is missing")
	}
	eligible, err := derivationEligible(view, pack)
	if err != nil {
		return nil, err
	}
	if !eligible {
		return nil, nil
	}
	tax, found := pack.TaxDefinition(view.TaxType)
	if !found || !tax.Scheduled {
		return nil, nil
	}
	returnType, found := returnTypeFor(pack, view.TaxType, view.Frequency)
	if !found {
		return nil, nil
	}
	if pack.Filing.ObligationHorizonMonths <= 0 {
		return nil, fmt.Errorf("derive obligations: pack obligation horizon is invalid")
	}
	limit := through
	if limit == "" {
		limit, err = horizonThrough(asOf, pack.Filing.ObligationHorizonMonths)
		if err != nil {
			return nil, err
		}
	} else if !validDay(limit) {
		return nil, fmt.Errorf("derive obligations: invalid through day %q", limit)
	}
	return derivePeriods(view, pack, returnType, limit, learnedOn)
}

func registrationActive(view RegistrationView) bool {
	if view.State != registrationStateActive {
		return false
	}
	return view.ParentState == "" || view.ParentState == registrationStateActive
}

const (
	parentStateDormant   = "dormant"
	parentStateSuspended = "suspended"
)

func derivationEligible(view RegistrationView, pack *countrypack.Pack) (bool, error) {
	if pack == nil {
		return false, fmt.Errorf("derive obligations: pack is unavailable")
	}
	if view.ParentState == parentStateDormant && pack.WaivesDormantDuties() {
		return false, nil
	}
	if !registrationDerivable(view, pack) {
		return false, domain.NewConflict(domain.ReasonRegistrationNotEligible,
			"/registration_reference", "the registration is not active for that period")
	}
	if view.Exempt || (view.Dormant && !dormantDutiesKept(view, pack)) {
		return false, nil
	}
	return true, nil
}

func dormantDutiesKept(view RegistrationView, pack *countrypack.Pack) bool {
	return view.ParentState == parentStateDormant && pack.KeepsDormantDuties()
}

func registrationDerivable(view RegistrationView, pack *countrypack.Pack) bool {
	if view.State != registrationStateActive {
		return false
	}
	if view.ParentState == "" || view.ParentState == registrationStateActive {
		return true
	}
	return view.ParentState == parentStateDormant && pack.KeepsDormantDuties()
}

func returnTypeFor(pack *countrypack.Pack, taxType, frequency string) (countrypack.ReturnType, bool) {
	for _, returnType := range pack.Filing.ReturnTypes {
		if returnType.TaxType != taxType {
			continue
		}
		for _, cadence := range returnType.Cadences {
			if cadence == frequency {
				return returnType, true
			}
		}
	}
	return countrypack.ReturnType{}, false
}

func horizonThrough(asOf string, months int) (string, error) {
	day, err := time.Parse(time.DateOnly, asOf)
	if err != nil {
		return "", fmt.Errorf("derive obligations: invalid statutory day %q: %w", asOf, err)
	}
	firstOfMonth := time.Date(day.Year(), day.Month(), 1, 0, 0, 0, 0, time.UTC)
	horizonEnd := firstOfMonth.AddDate(0, months, 0).AddDate(0, 0, -1)
	return horizonEnd.Format(time.DateOnly), nil
}

func derivePeriods(view RegistrationView, pack *countrypack.Pack, returnType countrypack.ReturnType, through, learnedOn string) ([]Obligation, error) {
	yearEnd := view.FiscalYearEnd
	if yearEnd == "" {
		yearEnd = pack.Taxes.FiscalYearEnd
	}
	start := view.EffectiveStart
	if view.FrequencyStart != "" && (start == "" || view.FrequencyStart > start) {
		start = view.FrequencyStart
	}
	periods, err := calendar.Periods(calendar.Schedule{
		Frequency:      view.Frequency,
		YearEnd:        yearEnd,
		EffectiveStart: start,
		Through:        through,
	})
	if err != nil {
		return nil, fmt.Errorf("derive obligations for %s: %w", view.RegistrationReference, err)
	}
	obligations := make([]Obligation, 0, len(periods))
	for _, period := range periods {
		due, err := calendar.ComputeDueDates(period, returnType, pack.Calendar)
		if err != nil {
			return nil, fmt.Errorf("derive obligations for %s: %w", view.RegistrationReference, err)
		}
		state := ObligationScheduled
		effectiveDue := due.EffectiveDueDate
		if learnedOn != "" && due.OpensOn <= learnedOn {
			state = ObligationOpen
			effectiveDue, err = backPeriodDueDate(due, returnType.BackPeriodGraceDays, learnedOn)
			if err != nil {
				return nil, fmt.Errorf("derive obligations for %s: %w", view.RegistrationReference, err)
			}
		}
		obligations = append(obligations, Obligation{
			Reference:             ObligationReference(view.RegistrationReference, returnType.Code, period.Start),
			RegistrationReference: view.RegistrationReference,
			ReturnType:            returnType.Code,
			PeriodStart:           period.Start,
			PeriodEnd:             period.End,
			OpensOn:               due.OpensOn,
			StatutoryDueDate:      due.StatutoryDueDate,
			EffectiveDueDate:      effectiveDue,
			State:                 state,
			Revision:              1,
		})
	}
	return obligations, nil
}

// backPeriodDueDate gives a period Filing learned after it opened the later
// of its normal effective due date and the learning day plus the pack grace.
// The statutory due date is retained separately for lateness facts.
func backPeriodDueDate(due calendar.DueDates, graceDays int, learnedOn string) (string, error) {
	if graceDays < 0 {
		return "", fmt.Errorf("back period grace days %d is negative", graceDays)
	}
	grace, err := addCalendarDays(learnedOn, graceDays)
	if err != nil {
		return "", err
	}
	if grace > due.StatutoryDueDate && grace > due.EffectiveDueDate {
		return grace, nil
	}
	return due.EffectiveDueDate, nil
}

// ReconcileInput supplies the facts and origin of one obligation derivation.
type ReconcileInput struct {
	View RegistrationView
	Pack *countrypack.Pack
	AsOf string
	// Through, when set, derives periods starting on or before this day instead
	// of the pack horizon for AsOf. The registry's PrepareReturns port uses it
	// to extend obligations to a requested day.
	Through   string
	LearnedOn string
	// PeriodsEndingAfter excludes newly derived periods that end on or before
	// this day. Resumption uses it to derive forward without recreating
	// periods that ended while filing was suspended.
	PeriodsEndingAfter string
	SourceEvent        string
	Actor              string
	Now                time.Time
}

// ReconcileObligations derives the registration's periods and stores every
// missing obligation with its history and obligation_created event. Existing
// obligations are left untouched.
func ReconcileObligations(ctx context.Context, tx pgx.Tx, in ReconcileInput) error {
	_, err := reconcileObligations(ctx, tx, in)
	return err
}

func reconcileObligations(ctx context.Context, tx pgx.Tx, in ReconcileInput) ([]Obligation, error) {
	derived, err := deriveObligationsThrough(in.View, in.Pack, in.AsOf, in.Through, in.LearnedOn)
	if err != nil {
		return nil, err
	}
	if len(derived) == 0 {
		return nil, nil
	}
	existing, err := obligationSpans(ctx, tx, in.View.RegistrationReference)
	if err != nil {
		return nil, err
	}
	created := make([]Obligation, 0, len(derived))
	for _, obligation := range derived {
		if in.PeriodsEndingAfter != "" && obligation.PeriodEnd <= in.PeriodsEndingAfter {
			continue
		}
		if existing.blocks(obligation) {
			continue
		}
		inserted, err := storeObligation(ctx, tx, in, obligation)
		if err != nil {
			return nil, err
		}
		if inserted {
			created = append(created, obligation)
		}
	}
	return created, nil
}

func obligationKey(returnType, periodStart string) string {
	return returnType + "\x00" + periodStart
}

type obligationSpan struct {
	returnType, periodStart, periodEnd, state string
}

type obligationSet struct {
	keys  map[string]bool
	spans []obligationSpan
}

func (o obligationSet) blocks(obligation Obligation) bool {
	if o.keys[obligationKey(obligation.ReturnType, obligation.PeriodStart)] {
		return true
	}
	for _, span := range o.spans {
		if span.returnType != obligation.ReturnType || span.state == ObligationCancelled || span.state == obligationStateWaived {
			continue
		}
		if span.periodStart < obligation.PeriodEnd && span.periodEnd > obligation.PeriodStart {
			return true
		}
	}
	return false
}

func obligationSpans(ctx context.Context, tx pgx.Tx, registrationReference string) (obligationSet, error) {
	rows, err := tx.Query(ctx,
		`SELECT return_type, period_start, period_end, state FROM obligation WHERE registration_reference = $1`,
		registrationReference)
	if err != nil {
		return obligationSet{}, fmt.Errorf("list obligations for %s: %w", registrationReference, err)
	}
	defer rows.Close()
	out := obligationSet{keys: make(map[string]bool)}
	for rows.Next() {
		var span obligationSpan
		if err := rows.Scan(&span.returnType, &span.periodStart, &span.periodEnd, &span.state); err != nil {
			return obligationSet{}, fmt.Errorf("scan obligation key for %s: %w", registrationReference, err)
		}
		out.keys[obligationKey(span.returnType, span.periodStart)] = true
		out.spans = append(out.spans, span)
	}
	if err := rows.Err(); err != nil {
		return obligationSet{}, fmt.Errorf("iterate obligations for %s: %w", registrationReference, err)
	}
	return out, nil
}

func storeObligation(ctx context.Context, tx pgx.Tx, in ReconcileInput, obligation Obligation) (bool, error) {
	return storeObligationWithCause(ctx, tx, in, obligation, obligationCauseDerived)
}

func storeObligationWithCause(ctx context.Context, tx pgx.Tx, in ReconcileInput,
	obligation Obligation, cause string,
) (bool, error) {
	tag, err := tx.Exec(ctx,
		`INSERT INTO obligation
		 (reference, registration_reference, return_type, period_start, period_end,
		  opens_on, statutory_due_date, effective_due_date, state, revision)
		 VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10)
		 ON CONFLICT (registration_reference, return_type, period_start) DO NOTHING`,
		obligation.Reference, obligation.RegistrationReference, obligation.ReturnType,
		obligation.PeriodStart, obligation.PeriodEnd, obligation.OpensOn,
		obligation.StatutoryDueDate, obligation.EffectiveDueDate, ObligationScheduled,
		1)
	if err != nil {
		return false, fmt.Errorf("insert obligation %s: %w", obligation.Reference, err)
	}
	if tag.RowsAffected() == 0 {
		return false, nil
	}
	if err := appendObligationHistoryWithCause(ctx, tx, obligation.Reference, cause,
		in.SourceEvent, in.Actor, in.Now); err != nil {
		return false, err
	}
	if obligation.State == ObligationOpen {
		if err := openDerivedObligation(ctx, tx, obligation.Reference, in.SourceEvent, in.Actor, in.Now); err != nil {
			return false, err
		}
	}
	if err := publishObligationCreated(ctx, tx, in.View, obligation, in.Now); err != nil {
		return false, err
	}
	return true, nil
}

func appendObligationHistoryWithCause(ctx context.Context, tx pgx.Tx, reference, cause,
	sourceEvent, actor string, now time.Time,
) error {
	return appendObligationHistoryRow(ctx, tx, obligationHistoryRow{
		reference: reference, sequence: 1, toState: ObligationScheduled,
		cause: cause, sourceEvent: sourceEvent, actor: actor, now: now,
	})
}

func openDerivedObligation(ctx context.Context, tx pgx.Tx, reference, sourceEvent, actor string, now time.Time) error {
	tag, err := tx.Exec(ctx,
		`UPDATE obligation SET state = $2, revision = revision + 1
		 WHERE reference = $1 AND state = $3 AND revision = 1`,
		reference, ObligationOpen, ObligationScheduled)
	if err != nil {
		return fmt.Errorf("open derived obligation %s: %w", reference, err)
	}
	if tag.RowsAffected() != 1 {
		return fmt.Errorf("open derived obligation %s: state changed concurrently", reference)
	}
	sequence, err := nextObligationHistorySequence(ctx, tx, reference)
	if err != nil {
		return err
	}
	return appendObligationHistoryRow(ctx, tx, obligationHistoryRow{
		reference: reference, sequence: sequence,
		fromState: ObligationScheduled, toState: ObligationOpen,
		cause: obligationCauseOpened, sourceEvent: sourceEvent, actor: actor, now: now,
	})
}

type obligationHistoryRow struct {
	reference   string
	sequence    int
	fromState   string
	toState     string
	cause       string
	sourceEvent string
	actor       string
	now         time.Time
}

func appendObligationHistoryRow(ctx context.Context, tx pgx.Tx, row obligationHistoryRow) error {
	_, err := tx.Exec(ctx,
		`INSERT INTO obligation_history
		 (obligation, sequence, from_state, to_state, cause, source_event, actor, recorded_at)
		 VALUES ($1, $2, $3, $4, $5, $6, $7, $8)`,
		row.reference, row.sequence, row.fromState, row.toState, row.cause,
		row.sourceEvent, row.actor, row.now.UTC())
	if err != nil {
		return fmt.Errorf("append obligation history for %s: %w", row.reference, err)
	}
	return nil
}

func nextObligationHistorySequence(ctx context.Context, tx pgx.Tx, reference string) (int, error) {
	var sequence int
	if err := tx.QueryRow(ctx,
		`SELECT COALESCE(MAX(sequence), 0) + 1 FROM obligation_history WHERE obligation = $1`,
		reference).Scan(&sequence); err != nil {
		return 0, fmt.Errorf("next obligation history sequence for %s: %w", reference, err)
	}
	return sequence, nil
}

func publishObligationCreated(ctx context.Context, tx pgx.Tx, view RegistrationView, obligation Obligation, now time.Time) error {
	revision := obligationEventRevision(view)
	sequence, err := nextObligationEventSequence(ctx, tx, view.RegistrationReference, revision)
	if err != nil {
		return err
	}
	payload := ObligationCreatedPayload{
		Obligation:            obligation.Reference,
		RegistrationReference: obligation.RegistrationReference,
		ReturnType:            obligation.ReturnType,
		PeriodStart:           obligation.PeriodStart,
		PeriodEnd:             obligation.PeriodEnd,
		OpensOn:               obligation.OpensOn,
		StatutoryDueDate:      obligation.StatutoryDueDate,
		EffectiveDueDate:      obligation.EffectiveDueDate,
	}
	event, err := NewEvent("obligation-created:"+obligation.Reference, ActionObligationCreated,
		view.RegistrationReference, revision, sequence, now.UTC(), payload)
	if err != nil {
		return fmt.Errorf("build obligation_created event for %s: %w", obligation.Reference, err)
	}
	if _, err := Append(ctx, tx, event); err != nil {
		return fmt.Errorf("append obligation_created event for %s: %w", obligation.Reference, err)
	}
	return nil
}

func obligationEventRevision(view RegistrationView) int {
	if view.Revision < 1 {
		return 1
	}
	return view.Revision
}

func nextObligationEventSequence(ctx context.Context, tx pgx.Tx, subject string, revision int) (int, error) {
	var sequence int
	if err := tx.QueryRow(ctx,
		`SELECT COALESCE(MAX(sequence), 0) + 1 FROM outbox
		 WHERE subject = $1 AND revision = $2`,
		subject, revision).Scan(&sequence); err != nil {
		return 0, fmt.Errorf("next obligation event sequence for %s: %w", subject, err)
	}
	return sequence, nil
}

func isRegistrationNotEligible(err error) bool {
	var conflict domain.ConflictError
	return errors.As(err, &conflict) &&
		conflict.Conflict().Reason == domain.ReasonRegistrationNotEligible
}
