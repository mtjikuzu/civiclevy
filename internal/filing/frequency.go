package filing

import (
	"context"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/countrypack"
)

type frequencyObligation struct {
	reference    string
	returnType   string
	periodStart  string
	periodEnd    string
	opensOn      string
	effectiveDue string
	state        string
	cancelReason string
	filedReturn  string
	revision     int
}

type frequencyObligations struct {
	items []frequencyObligation
	byKey map[string]int
}

func (o *frequencyObligations) find(returnType, periodStart string) (int, bool) {
	index, found := o.byKey[obligationKey(returnType, periodStart)]
	return index, found
}

func (o *frequencyObligations) overlaps(periodStart, periodEnd string) bool {
	for _, item := range o.items {
		if item.state == ObligationCancelled {
			continue
		}
		if item.periodStart < periodEnd && item.periodEnd > periodStart {
			return true
		}
	}
	return false
}

func (p *ViewProjector) applyFrequencyChange(ctx context.Context, tx pgx.Tx,
	event Event, payload inboxPayload,
) error {
	ref := payload.RegistrationReference
	if ref == "" {
		return malformed("frequency change event is missing a registration reference")
	}
	view, found, err := loadRegistrationViewForUpdate(ctx, tx, ref)
	if err != nil || !found {
		return err
	}
	now := p.clock.Now().UTC()
	actor := payload.Actor
	if actor == "" {
		actor = lifecycleActor
	}
	updated, err := updateFrequencyView(ctx, tx, view, event, payload, now)
	if err != nil {
		return err
	}
	book, err := lockFrequencyObligations(ctx, tx, ref)
	if err != nil {
		return err
	}
	newReturnType := frequencyReturnType(p.pack, updated.TaxType, updated.Frequency)
	if err := cancelFrequencyObligations(ctx, tx, updated, book, newReturnType,
		event.ID, actor, payload.EffectiveDate, now); err != nil {
		return err
	}
	if p.pack == nil || updated.ViewState != ViewReady || !registrationActive(updated) ||
		updated.Dormant || updated.Exempt {
		return nil
	}
	return p.deriveFrequencyObligations(ctx, tx, updated, book, event.ID, actor,
		payload.EffectiveDate, now)
}

func updateFrequencyView(ctx context.Context, tx pgx.Tx, view RegistrationView, event Event,
	payload inboxPayload, now time.Time,
) (RegistrationView, error) {
	updated := view
	if updated.Frequency != payload.FilingCadence {
		_, err := tx.Exec(ctx,
			`UPDATE registration_view SET frequency = $2, revision = revision + 1
			 WHERE registration_reference = $1`,
			view.RegistrationReference, payload.FilingCadence)
		if err != nil {
			return RegistrationView{}, fmt.Errorf("update frequency for registration %s: %w",
				view.RegistrationReference, err)
		}
		updated.Frequency = payload.FilingCadence
		updated.Revision++
	}
	updated.FrequencyStart = payload.EffectiveDate
	fact := viewFact{
		Kind: FactFrequency, EffectiveFrom: payload.EffectiveDate,
		Value:       frequencyFactValue{Frequency: payload.FilingCadence},
		SourceEvent: event.ID, RecordedAt: now,
	}
	if err := appendFact(ctx, tx, view.RegistrationReference, fact, now); err != nil {
		return RegistrationView{}, err
	}
	return updated, nil
}

func frequencyReturnType(pack *countrypack.Pack, taxType, frequency string) string {
	if pack == nil {
		return ""
	}
	returnType, found := returnTypeFor(pack, taxType, frequency)
	if !found {
		return ""
	}
	return returnType.Code
}

func lockFrequencyObligations(ctx context.Context, tx pgx.Tx,
	registration string,
) (*frequencyObligations, error) {
	rows, err := tx.Query(ctx,
		`SELECT reference, return_type, period_start, period_end, opens_on,
		        effective_due_date, state, cancel_reason, filed_return, revision
		 FROM obligation WHERE registration_reference = $1
		 ORDER BY return_type, period_start, reference FOR UPDATE`, registration)
	if err != nil {
		return nil, fmt.Errorf("lock obligations for frequency change of %s: %w", registration, err)
	}
	defer rows.Close()
	book := &frequencyObligations{byKey: map[string]int{}}
	for rows.Next() {
		var item frequencyObligation
		if err := rows.Scan(&item.reference, &item.returnType, &item.periodStart,
			&item.periodEnd, &item.opensOn, &item.effectiveDue, &item.state,
			&item.cancelReason, &item.filedReturn, &item.revision); err != nil {
			return nil, fmt.Errorf("scan obligation for frequency change of %s: %w", registration, err)
		}
		book.byKey[obligationKey(item.returnType, item.periodStart)] = len(book.items)
		book.items = append(book.items, item)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate obligations for frequency change of %s: %w", registration, err)
	}
	return book, nil
}

func cancelFrequencyObligations(ctx context.Context, tx pgx.Tx, view RegistrationView,
	book *frequencyObligations, newReturnType, sourceEvent, actor, day string, now time.Time,
) error {
	for i := range book.items {
		item := &book.items[i]
		if item.periodStart < day || item.filedReturn != "" ||
			!isLiveObligationState(item.state) {
			continue
		}
		if newReturnType != "" && item.returnType == newReturnType {
			continue
		}
		obligation := cancellableObligation{
			reference: item.reference, state: item.state, revision: item.revision,
		}
		if err := cancelObligation(ctx, tx, view, obligation, obligationCauseFrequency,
			sourceEvent, actor, now); err != nil {
			return err
		}
		item.state = ObligationCancelled
		item.cancelReason = obligationCauseFrequency
		item.revision++
	}
	return nil
}

func (p *ViewProjector) deriveFrequencyObligations(ctx context.Context, tx pgx.Tx,
	view RegistrationView, book *frequencyObligations, sourceEvent, actor, day string,
	now time.Time,
) error {
	scheduleStart := day
	if view.EffectiveStart != "" && view.EffectiveStart > scheduleStart {
		scheduleStart = view.EffectiveStart
	}
	scheduleView := view
	scheduleView.EffectiveStart = scheduleStart
	scheduleView.FrequencyStart = scheduleStart
	derived, err := DeriveObligations(scheduleView, p.pack, day)
	if err != nil {
		return err
	}
	action := lifecycleAction{sourceEvent: sourceEvent, actor: actor, day: day, now: now}
	for _, obligation := range derived {
		if err := p.applyDerivedFrequencyObligation(ctx, tx, view, book, obligation,
			action, now); err != nil {
			return err
		}
	}
	return nil
}

func (p *ViewProjector) applyDerivedFrequencyObligation(ctx context.Context, tx pgx.Tx,
	view RegistrationView, book *frequencyObligations, obligation Obligation,
	action lifecycleAction, now time.Time,
) error {
	if index, found := book.find(obligation.ReturnType, obligation.PeriodStart); found {
		existing := book.items[index]
		if existing.state != ObligationCancelled ||
			existing.cancelReason != obligationCauseFrequency {
			return nil
		}
		return restoreObligationWithCause(ctx, tx, view, restorableObligation{
			reference: existing.reference, opensOn: existing.opensOn,
			effectiveDue: existing.effectiveDue, revision: existing.revision,
		}, action, obligationCauseFrequency)
	}
	if book.overlaps(obligation.PeriodStart, obligation.PeriodEnd) {
		return nil
	}
	return storeObligation(ctx, tx, ReconcileInput{
		View: view, Pack: p.pack, AsOf: action.day,
		SourceEvent: action.sourceEvent, Actor: action.actor, Now: now,
	}, obligation)
}
