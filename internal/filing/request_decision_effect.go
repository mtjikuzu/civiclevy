package filing

import (
	"context"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/domain"
)

type extensionEffect struct {
	previousDue string
	newDue      string
}

type decisionEvent struct {
	decision string
	reason   string
	previous string
	next     string
}

func requestChanged() error {
	return domain.NewConflict(domain.ReasonRequestChanged, requestPointerSubject,
		"the obligation changed after the request was proposed")
}

func checkWaiverSubjectChanged(ctx context.Context, tx pgx.Tx,
	req Request, record obligationRecord,
) error {
	if record.FiledReturn != "" || !isTimeDrivenObligationState(record.State) {
		return requestChanged()
	}
	if record.Revision != req.SubjectRevision {
		onlyClock, err := onlyClockRevisionChanges(ctx, tx, record.Reference,
			req.SubjectRevision, record.Revision)
		if err != nil {
			return err
		}
		if !onlyClock {
			return requestChanged()
		}
	}
	return nil
}

func applyWaiverApproval(ctx context.Context, tx pgx.Tx, d decisionContext) error {
	newRevision := d.record.Revision + 1
	tag, err := tx.Exec(ctx,
		`UPDATE obligation SET state = $2, revision = $3
		 WHERE reference = $1 AND revision = $4
		   AND state IN ('scheduled', 'open', 'overdue', 'escalated')
		   AND filed_return = ''`,
		d.record.Reference, obligationStateWaived, newRevision, d.record.Revision)
	if err != nil {
		return fmt.Errorf("waive obligation %s: %w", d.record.Reference, err)
	}
	if tag.RowsAffected() != 1 {
		return requestChanged()
	}
	sequence, err := nextObligationHistorySequence(ctx, tx, d.record.Reference)
	if err != nil {
		return err
	}
	if err := appendObligationHistoryRow(ctx, tx, obligationHistoryRow{
		reference: d.record.Reference, sequence: sequence,
		fromState: d.record.State, toState: obligationStateWaived,
		cause: obligationCauseWaiver, sourceEvent: d.req.Reference,
		actor: string(d.actor.ID), now: d.now,
	}); err != nil {
		return err
	}
	return publishObligationWaived(ctx, tx, d, newRevision)
}

func publishObligationWaived(ctx context.Context, tx pgx.Tx,
	d decisionContext, newRevision int,
) error {
	subjectRevision, err := registrationSubjectRevision(ctx, tx, d.record.RegistrationReference)
	if err != nil {
		return err
	}
	sequence, err := nextOutboxSequence(ctx, tx, d.record.RegistrationReference, subjectRevision)
	if err != nil {
		return err
	}
	payload := ObligationWaivedPayload{
		Obligation: d.record.Reference,
		Cause:      obligationCauseWaiver,
	}
	event, err := NewEvent(
		fmt.Sprintf("obligation-waived:%s:%d", d.record.Reference, newRevision),
		ActionObligationWaived, d.record.RegistrationReference,
		subjectRevision, sequence, d.now, payload)
	if err != nil {
		return fmt.Errorf("build obligation_waived event for %s: %w", d.record.Reference, err)
	}
	if _, err := Append(ctx, tx, event); err != nil {
		return fmt.Errorf("append obligation_waived event for %s: %w", d.record.Reference, err)
	}
	return nil
}

func checkExtensionSubjectChanged(ctx context.Context, tx pgx.Tx,
	req Request, payload ExtensionPayload, record obligationRecord,
) error {
	if record.FiledReturn != "" || !isTimeDrivenObligationState(record.State) ||
		record.EffectiveDueDate != payload.CurrentDueDate {
		return requestChanged()
	}
	if record.Revision != req.SubjectRevision {
		onlyClock, err := onlyClockRevisionChanges(ctx, tx, record.Reference,
			req.SubjectRevision, record.Revision)
		if err != nil {
			return err
		}
		if !onlyClock {
			return requestChanged()
		}
	}
	return nil
}

func onlyClockRevisionChanges(ctx context.Context, tx pgx.Tx,
	ref string, fromRevision, toRevision int,
) (bool, error) {
	return onlyClockRevisionChangesAllow(ctx, tx, ref, fromRevision, toRevision,
		obligationCauseOpened, obligationCauseOverdue)
}

func onlyClockRevisionChangesAllow(ctx context.Context, tx pgx.Tx,
	ref string, fromRevision, toRevision int, allowed ...string,
) (bool, error) {
	var maxSequence, nonClock int
	if err := tx.QueryRow(ctx,
		`SELECT COALESCE(MAX(sequence), 0),
		        COALESCE(SUM(CASE WHEN sequence > $2 AND cause <> ALL($3::text[])
		                          THEN 1 ELSE 0 END), 0)
		 FROM obligation_history WHERE obligation = $1`,
		ref, fromRevision, allowed).Scan(&maxSequence, &nonClock); err != nil {
		return false, fmt.Errorf("inspect obligation history for %s: %w", ref, err)
	}
	return maxSequence >= toRevision && nonClock == 0, nil
}

func applyExtensionApproval(ctx context.Context, tx pgx.Tx,
	d decisionContext, payload ExtensionPayload,
) (extensionEffect, error) {
	newDue := payload.ProposedDueDate
	if _, err := parseStatutoryDay(newDue); err != nil {
		return extensionEffect{}, fmt.Errorf("invalid proposed due date for %s: %w", d.req.Reference, err)
	}
	updated := d.record.Obligation
	updated.EffectiveDueDate = newDue
	updated.ExtendedDueDate = newDue
	newState := d.record.State
	if d.record.State == obligationStateOverdue || d.record.State == obligationStateEscalated {
		newState = ObligationClockState(updated, d.day)
	}
	newRevision := d.record.Revision + 1
	tag, err := tx.Exec(ctx,
		`UPDATE obligation
		 SET effective_due_date = $2, extended_due_date = $3, state = $4, revision = $5
		 WHERE reference = $1 AND revision = $6`,
		d.record.Reference, newDue, newDue, newState, newRevision, d.record.Revision)
	if err != nil {
		return extensionEffect{}, fmt.Errorf("move obligation %s due date: %w", d.record.Reference, err)
	}
	if tag.RowsAffected() != 1 {
		return extensionEffect{}, requestChanged()
	}
	if err := appendExtensionHistory(ctx, tx, d, newState); err != nil {
		return extensionEffect{}, err
	}
	if err := insertObligationExtension(ctx, tx, d, newDue); err != nil {
		return extensionEffect{}, err
	}
	if err := publishExtensionDueDateChanged(ctx, tx, d, newDue, newRevision); err != nil {
		return extensionEffect{}, err
	}
	return extensionEffect{previousDue: d.record.EffectiveDueDate, newDue: newDue}, nil
}

func appendExtensionHistory(ctx context.Context, tx pgx.Tx,
	d decisionContext, newState string,
) error {
	sequence, err := nextObligationHistorySequence(ctx, tx, d.record.Reference)
	if err != nil {
		return err
	}
	return appendObligationHistoryRow(ctx, tx, obligationHistoryRow{
		reference: d.record.Reference, sequence: sequence,
		fromState: d.record.State, toState: newState,
		cause: obligationCauseExtension, sourceEvent: d.req.Reference,
		actor: string(d.actor.ID), now: d.now,
	})
}

func insertObligationExtension(ctx context.Context, tx pgx.Tx,
	d decisionContext, newDue string,
) error {
	override := d.req.Kind == RequestKindExtensionOverride
	category := ExtensionReasonCategoryExtension
	if override {
		category = ExtensionReasonCategoryOverride
	}
	_, err := tx.Exec(ctx,
		`INSERT INTO obligation_extension
		 (request, obligation, previous_due_date, new_due_date, recorded_at,
		  override, reason_category)
		 VALUES ($1, $2, $3, $4, $5, $6, $7)`,
		d.req.Reference, d.record.Reference, d.record.EffectiveDueDate,
		newDue, d.now.UTC(), override, category)
	if err != nil {
		return fmt.Errorf("record extension for %s: %w", d.req.Reference, err)
	}
	return nil
}

func publishExtensionDueDateChanged(ctx context.Context, tx pgx.Tx,
	d decisionContext, newDue string, newRevision int,
) error {
	revision, err := registrationSubjectRevision(ctx, tx, d.record.RegistrationReference)
	if err != nil {
		return err
	}
	sequence, err := nextOutboxSequence(ctx, tx, d.record.RegistrationReference, revision)
	if err != nil {
		return err
	}
	payload := ObligationDueDateChangedPayload{
		Obligation:      d.record.Reference,
		PreviousDueDate: d.record.EffectiveDueDate,
		NewDueDate:      newDue,
		Cause:           ObligationDueDateCauseExtension,
	}
	event, err := NewEvent(
		fmt.Sprintf("obligation-due-date-changed:%s:%d", d.record.Reference, newRevision),
		ActionObligationDueDateChanged, d.record.RegistrationReference,
		revision, sequence, d.now, payload)
	if err != nil {
		return fmt.Errorf("build obligation_due_date_changed event for %s: %w", d.record.Reference, err)
	}
	if _, err := Append(ctx, tx, event); err != nil {
		return fmt.Errorf("append obligation_due_date_changed event for %s: %w", d.record.Reference, err)
	}
	return nil
}

func publishExtensionDecision(ctx context.Context, tx pgx.Tx,
	d decisionContext, ev decisionEvent,
) error {
	taxpayer, err := registrationTaxpayerReference(ctx, tx, d.record.RegistrationReference)
	if err != nil {
		return err
	}
	revision, err := registrationSubjectRevision(ctx, tx, d.record.RegistrationReference)
	if err != nil {
		return err
	}
	sequence, err := nextOutboxSequence(ctx, tx, d.record.RegistrationReference, revision)
	if err != nil {
		return err
	}
	payload := ExtensionDecisionPayload{
		Request:               d.req.Reference,
		Obligation:            d.record.Reference,
		RegistrationReference: d.record.RegistrationReference,
		TaxpayerReference:     taxpayer,
		ReturnType:            d.record.ReturnType,
		PeriodStart:           d.record.PeriodStart,
		PeriodEnd:             d.record.PeriodEnd,
		Decision:              ev.decision,
		Reason:                ev.reason,
		PreviousDueDate:       ev.previous,
		NewDueDate:            ev.next,
	}
	eventID := fmt.Sprintf("filing-extension-decision:%s:%d",
		d.req.Reference, d.req.Revision)
	if d.req.Kind == RequestKindGroupExtension {
		eventID = fmt.Sprintf("filing-extension-decision:%s:%d:%s",
			d.req.Reference, d.req.Revision, d.record.Reference)
	}
	event, err := NewEvent(eventID,
		ActionFilingExtensionDecision, d.record.RegistrationReference,
		revision, sequence, d.now, payload)
	if err != nil {
		return fmt.Errorf("build filing_extension_decision event for %s: %w", d.req.Reference, err)
	}
	if _, err := Append(ctx, tx, event); err != nil {
		return fmt.Errorf("append filing_extension_decision event for %s: %w", d.req.Reference, err)
	}
	return nil
}

func nextOutboxSequence(ctx context.Context, tx pgx.Tx,
	subject string, revision int,
) (int, error) {
	var sequence int
	if err := tx.QueryRow(ctx,
		`SELECT COALESCE(MAX(sequence), 0) + 1 FROM outbox
		 WHERE subject = $1 AND revision = $2`, subject, revision).Scan(&sequence); err != nil {
		return 0, fmt.Errorf("next outbox sequence for %s: %w", subject, err)
	}
	return sequence, nil
}

func registrationTaxpayerReference(ctx context.Context, tx pgx.Tx,
	ref string,
) (string, error) {
	var taxpayer string
	err := tx.QueryRow(ctx,
		`SELECT taxpayer_reference FROM registration_view
		 WHERE registration_reference = $1`, ref).Scan(&taxpayer)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", nil
	}
	if err != nil {
		return "", fmt.Errorf("read taxpayer reference for %s: %w", ref, err)
	}
	return taxpayer, nil
}
