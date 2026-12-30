package payments

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/audit"
	"github.com/mtjikuzu/civiclevy/internal/clock"
	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/domain"
	"github.com/mtjikuzu/civiclevy/internal/store"
)

type planWatchInstalment struct {
	Number        int
	DueDate       string
	CapitalMinor  int64
	InterestMinor int64
	Settled       bool
	SettledOn     string
}

type planWatchDecision struct {
	NextState string
	Warning   *planWatchInstalment
	Overdue   *planWatchInstalment
	Reminders []planWatchInstalment
}

// PlanWatch reminds upcoming instalments, moves overdue plans into grace and
// restores a plan when its overdue instalments settled inside grace.
type PlanWatch struct {
	Store *Store
	Pack  *countrypack.Pack
	Clock clock.Clock
}

// Name identifies the job in the scheduler and Payments job history.
func (PlanWatch) Name() string { return JobPlanWatch }

// RunDaily watches every active, in-grace or terminating plan at the current local day.
func (j PlanWatch) RunDaily(ctx context.Context, _ string) error {
	if j.Store == nil || j.Pack == nil || j.Clock == nil {
		return domain.ErrUnavailable
	}
	worker, err := NewJobWorker(ctx, j.Store, j.Clock)
	if err != nil {
		return err
	}
	run, err := worker.Start(ctx, j.Name(), j.Clock.Now().UTC())
	if err != nil {
		return err
	}
	return worker.Run(ctx, j.Name(), run.ID, j.watchNext)
}

func (j PlanWatch) watchNext(ctx context.Context, tx pgx.Tx, run JobRun) (string, error) {
	row, found, err := lockNextWatchPlan(ctx, tx, run.Checkpoint)
	if err != nil || !found {
		return "", err
	}
	day, err := j.Pack.LocalDay(run.Cutoff)
	if err != nil {
		return "", err
	}
	record, err := loadPlanRecord(ctx, tx, row)
	if err != nil {
		return "", err
	}
	before, err := record.view()
	if err != nil {
		return "", err
	}
	instalments, err := loadPlanWatchInstalments(ctx, tx, row.Reference)
	if err != nil {
		return "", err
	}
	if row.State == PlanStateTerminating {
		if err := j.watchTerminating(ctx, tx, row, before, instalments, day, run); err != nil {
			return "", err
		}
		return before.Reference, nil
	}
	policy := j.Pack.Payments.Plans
	decision, err := decidePlanWatch(before.State, instalments, day,
		policy.GraceDays, policy.ReminderDays)
	if err != nil {
		return "", err
	}
	if err := j.applyPlanWatchDecision(ctx, tx, row, before, instalments, decision, run); err != nil {
		return "", err
	}
	return before.Reference, nil
}

func lockNextWatchPlan(ctx context.Context, tx pgx.Tx, after string) (storedPlan, bool, error) {
	row, err := scanPlan(tx.QueryRow(ctx, `SELECT `+planColumns+` FROM `+planTable+`
		WHERE state IN ('active', 'in_grace', 'terminating') AND reference > $1
		ORDER BY reference LIMIT 1 FOR UPDATE`, after))
	if errors.Is(err, pgx.ErrNoRows) {
		return storedPlan{}, false, nil
	}
	if err != nil {
		return storedPlan{}, false, err
	}
	return row, true, nil
}

func loadPlanWatchInstalments(ctx context.Context, db store.DBTX,
	reference string,
) ([]planWatchInstalment, error) {
	rows, err := db.Query(ctx, `SELECT i.number, i.due_date::text, i.capital_minor,
			i.interest_minor, COALESCE(f.settlement, ''), COALESCE(i.settled_on::text, '')
		FROM payments.plan_instalment i
		JOIN payments.plan p ON p.reference = i.plan_reference
		LEFT JOIN payments.liability_fact f
		  ON i.number <= cardinality(p.instalment_liability_references)
		 AND f.liability_reference = p.instalment_liability_references[i.number]
		WHERE i.plan_reference = $1
		ORDER BY i.number`, reference)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (planWatchInstalment, error) {
		var item planWatchInstalment
		var settlement string
		err := row.Scan(&item.Number, &item.DueDate, &item.CapitalMinor,
			&item.InterestMinor, &settlement, &item.SettledOn)
		item.Settled = settlement == liabilitySettlementSettled
		if item.Settled && item.SettledOn == "" {
			item.SettledOn = item.DueDate
		}
		return item, err
	})
}

func syncPlanInstalmentSettlement(ctx context.Context, tx pgx.Tx, pack *countrypack.Pack,
	fact LiabilityFact, at time.Time,
) error {
	settled := fact.Settlement == liabilitySettlementSettled
	var day any
	if settled {
		local, err := pack.LocalDay(at)
		if err != nil {
			return err
		}
		day = local
	}
	_, err := tx.Exec(ctx, `UPDATE payments.plan_instalment i
		SET settled_on = CASE WHEN $2 THEN COALESCE(i.settled_on, $3::date) ELSE NULL END
		FROM payments.plan p
		WHERE p.reference = i.plan_reference
		  AND i.number = array_position(p.instalment_liability_references, $1)`,
		fact.LiabilityReference, settled, day)
	if err != nil {
		return fmt.Errorf("track plan instalment %s settlement: %w", fact.LiabilityReference, err)
	}
	return nil
}

func decidePlanWatch(state string, items []planWatchInstalment, day string,
	graceDays, reminderDays int,
) (planWatchDecision, error) {
	if _, err := planWatchDay(day); err != nil {
		return planWatchDecision{}, err
	}
	if graceDays < 0 || reminderDays < 1 {
		return planWatchDecision{}, fmt.Errorf("plan watch policy days invalid")
	}
	decision, err := planWatchState(state, items, day, graceDays)
	if err != nil {
		return planWatchDecision{}, err
	}
	reminders, err := planReminderItems(items, day, reminderDays)
	if err != nil {
		return planWatchDecision{}, err
	}
	decision.Reminders = reminders
	return decision, nil
}

func planWatchState(state string, items []planWatchInstalment, day string,
	graceDays int,
) (planWatchDecision, error) {
	switch state {
	case PlanStateActive:
		overdue, found, err := firstOverdueUnsettled(items, day)
		if err != nil || !found {
			return planWatchDecision{NextState: state}, err
		}
		return planWatchDecision{NextState: PlanStateInGrace, Warning: &overdue}, nil
	case PlanStateInGrace:
		return planInGraceWatchState(items, day, graceDays)
	case PlanStateTerminating:
		paid, err := planTerminationArrearsClear(items, day)
		if err != nil {
			return planWatchDecision{}, err
		}
		if paid {
			return planWatchDecision{NextState: PlanStateActive}, nil
		}
		return planWatchDecision{NextState: state}, nil
	default:
		return planWatchDecision{NextState: state}, nil
	}
}

func planInGraceWatchState(items []planWatchInstalment, day string,
	graceDays int,
) (planWatchDecision, error) {
	cleared, err := planGraceCleared(items, day, graceDays)
	if err != nil {
		return planWatchDecision{}, err
	}
	if cleared {
		return planWatchDecision{NextState: PlanStateActive}, nil
	}
	expired, overdue, err := planGraceExpired(items, day, graceDays)
	if err != nil {
		return planWatchDecision{}, err
	}
	if expired {
		return planWatchDecision{NextState: PlanStateTerminating, Overdue: &overdue}, nil
	}
	return planWatchDecision{NextState: PlanStateInGrace}, nil
}

func planGraceExpired(items []planWatchInstalment, day string,
	graceDays int,
) (bool, planWatchInstalment, error) {
	if _, err := planWatchDay(day); err != nil {
		return false, planWatchInstalment{}, err
	}
	for _, item := range items {
		before, err := planWatchDueBefore(item.DueDate, day)
		if err != nil {
			return false, planWatchInstalment{}, err
		}
		if !before || item.Settled {
			continue
		}
		deadline, err := planAddDays(item.DueDate, graceDays)
		if err != nil {
			return false, planWatchInstalment{}, err
		}
		if day > deadline {
			return true, item, nil
		}
	}
	return false, planWatchInstalment{}, nil
}

func firstOverdueUnsettled(items []planWatchInstalment, day string,
) (planWatchInstalment, bool, error) {
	for _, item := range items {
		before, err := planWatchDueBefore(item.DueDate, day)
		if err != nil {
			return planWatchInstalment{}, false, err
		}
		if before && !item.Settled {
			return item, true, nil
		}
	}
	return planWatchInstalment{}, false, nil
}

func planGraceCleared(items []planWatchInstalment, day string, graceDays int) (bool, error) {
	checked := false
	for _, item := range items {
		before, err := planWatchDueBefore(item.DueDate, day)
		if err != nil {
			return false, err
		}
		if !before {
			continue
		}
		checked = true
		inside, err := planInstalmentWithinGrace(item, graceDays)
		if err != nil || !inside {
			return false, err
		}
	}
	return checked, nil
}

func planInstalmentWithinGrace(item planWatchInstalment, graceDays int) (bool, error) {
	if !item.Settled || item.SettledOn == "" {
		return false, nil
	}
	deadline, err := planAddDays(item.DueDate, graceDays)
	if err != nil {
		return false, err
	}
	if _, err := planWatchDay(item.SettledOn); err != nil {
		return false, err
	}
	return item.SettledOn <= deadline, nil
}

func planReminderItems(items []planWatchInstalment, day string, reminderDays int,
) ([]planWatchInstalment, error) {
	var reminders []planWatchInstalment
	for _, item := range items {
		if item.Settled {
			continue
		}
		reminderDay, err := planAddDays(item.DueDate, -reminderDays)
		if err != nil {
			return nil, err
		}
		if reminderDay == day {
			reminders = append(reminders, item)
		}
	}
	return reminders, nil
}

func planWatchDueBefore(due, day string) (bool, error) {
	if _, err := planWatchDay(due); err != nil {
		return false, err
	}
	return due < day, nil
}

func planWatchDay(day string) (time.Time, error) {
	parsed, err := time.Parse(time.DateOnly, day)
	if err != nil {
		return time.Time{}, fmt.Errorf("plan watch day %q: %w", day, err)
	}
	return parsed, nil
}

func planAddDays(day string, days int) (string, error) {
	parsed, err := planWatchDay(day)
	if err != nil {
		return "", err
	}
	return parsed.AddDate(0, 0, days).Format(time.DateOnly), nil
}

func (j PlanWatch) applyPlanWatchDecision(ctx context.Context, tx pgx.Tx, row storedPlan,
	before Plan, items []planWatchInstalment, decision planWatchDecision, run JobRun,
) error {
	plan := before
	if decision.NextState != before.State {
		var err error
		plan, err = j.moveWatchedPlan(ctx, tx, row, before, decision.NextState, run)
		if err != nil {
			return err
		}
		if decision.Warning != nil {
			if err := j.publishPlanWarning(ctx, tx, plan, *decision.Warning,
				row.FractionalDigits, run.Cutoff); err != nil {
				return err
			}
		}
		if plan.State == PlanStateTerminating {
			if decision.Overdue == nil {
				return fmt.Errorf("plan default without overdue instalment")
			}
			return j.openDefaultTermination(ctx, tx, plan, *decision.Overdue, items,
				row.FractionalDigits, run)
		}
	}
	return j.sendPlanReminders(ctx, tx, plan, decision.Reminders, row.FractionalDigits, run.Cutoff)
}

func (j PlanWatch) moveWatchedPlan(ctx context.Context, tx pgx.Tx, row storedPlan,
	before Plan, next string, run JobRun,
) (Plan, error) {
	action := planWatchTransitionAction(before.State, next)
	if _, err := planStateTransition(before.State, action); err != nil {
		return Plan{}, err
	}
	now := j.Clock.Now().UTC()
	plan := before
	plan.State = next
	plan.Revision++
	plan.UpdatedAt = now
	updated := planUpdatedRow(row, plan, now)
	if err := updatePlanRow(ctx, tx, updated, before.Revision); err != nil {
		return Plan{}, err
	}
	if err := j.writePlanWatchHistory(ctx, tx, before, plan, action, run); err != nil {
		return Plan{}, err
	}
	return plan, nil
}

func planWatchTransitionAction(from, to string) string {
	switch {
	case from == PlanStateActive && to == PlanStateInGrace:
		return planActionInGrace
	case from == PlanStateInGrace && to == PlanStateActive:
		return planActionGraceCleared
	case from == PlanStateTerminating && to == PlanStateActive:
		return planActionTerminationCancelled
	case to == PlanStateTerminating:
		return planActionTerminating
	default:
		return ""
	}
}

func (j PlanWatch) writePlanWatchHistory(ctx context.Context, tx pgx.Tx,
	before, after Plan, action string, run JobRun,
) error {
	runID := strconv.FormatInt(run.ID, 10)
	return WriteHistory(ctx, tx, audit.NewWriter(j.Clock), HistoryChange{
		Record: audit.HistoryRecord{
			Target: after.Reference, TargetKind: planTargetKind,
			TargetRevision: after.Revision, PreviousRevision: before.Revision,
			Action: action, Actor: domain.PrincipalID(Source),
			Outcome: audit.OutcomeSuccess, PreviousState: before.State, NextState: after.State,
			ChangedFields: []string{planFieldState, planFieldRevision},
			Purpose:       planPurpose, BasisReference: j.Pack.Edition,
			Channel: audit.ChannelService, CorrelationReference: "payments-job-" + runID,
			TaxpayerReference: after.TaxpayerReference,
		},
		Before: before, After: after, JobRun: runID,
	})
}

func (j PlanWatch) publishPlanWarning(ctx context.Context, tx pgx.Tx,
	plan Plan, item planWatchInstalment, scale int, at time.Time,
) error {
	amount, err := planWatchAmount(plan, item, scale)
	if err != nil {
		return err
	}
	graceUntil, err := planAddDays(item.DueDate, j.Pack.Payments.Plans.GraceDays)
	if err != nil {
		return err
	}
	data, err := json.Marshal(PlanInGrace{
		PayloadSchema: domain.VersionOne(SchemaPlanInGrace),
		Reference:     plan.Reference, AccountReference: plan.AccountReference,
		TaxpayerReference: plan.TaxpayerReference, Currency: plan.Currency,
		InstalmentNumber: item.Number, DueDate: item.DueDate,
		Amount: amount, GraceUntil: graceUntil,
	})
	if err != nil {
		return fmt.Errorf("encode plan in grace payload: %w", err)
	}
	id := PlanInGraceAction + ":" + plan.Reference + ":" + strconv.Itoa(plan.Revision)
	return appendPaymentEvent(ctx, tx, Event{
		ID: id, Type: PlanInGraceType, Subject: plan.Reference, Time: at.UTC(), Data: data,
	}, plan.Revision)
}

func (j PlanWatch) sendPlanReminders(ctx context.Context, tx pgx.Tx, plan Plan,
	items []planWatchInstalment, scale int, at time.Time,
) error {
	for _, item := range items {
		if err := j.sendPlanReminder(ctx, tx, plan, item, scale, at); err != nil {
			return err
		}
	}
	return nil
}

func (j PlanWatch) sendPlanReminder(ctx context.Context, tx pgx.Tx, plan Plan,
	item planWatchInstalment, scale int, at time.Time,
) error {
	id := PlanInstalmentReminderAction + ":" + plan.Reference + ":" +
		strconv.Itoa(item.Number) + ":" + item.DueDate
	sent, err := paymentEventExists(ctx, tx, id)
	if err != nil || sent {
		return err
	}
	amount, err := planWatchAmount(plan, item, scale)
	if err != nil {
		return err
	}
	data, err := json.Marshal(PlanInstalmentReminder{
		PayloadSchema: domain.VersionOne(SchemaPlanInstalmentReminder),
		Reference:     plan.Reference, AccountReference: plan.AccountReference,
		TaxpayerReference: plan.TaxpayerReference, Currency: plan.Currency,
		InstalmentNumber: item.Number, DueDate: item.DueDate, Amount: amount,
	})
	if err != nil {
		return fmt.Errorf("encode plan instalment reminder payload: %w", err)
	}
	return appendPaymentEvent(ctx, tx, Event{
		ID: id, Type: PlanInstalmentReminderType, Subject: plan.Reference,
		Time: at.UTC(), Data: data,
	}, plan.Revision)
}

func paymentEventExists(ctx context.Context, tx pgx.Tx, id string) (bool, error) {
	var exists bool
	err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT FROM payments.outbox WHERE event_id = $1)`,
		id).Scan(&exists)
	return exists, err
}

func planWatchAmount(plan Plan, item planWatchInstalment, scale int) (string, error) {
	money, err := domain.NewMoney(plan.Currency, scale, item.CapitalMinor+item.InterestMinor)
	if err != nil {
		return "", err
	}
	return money.String(), nil
}
