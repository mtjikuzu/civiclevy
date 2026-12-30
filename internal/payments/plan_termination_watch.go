package payments

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/audit"
	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/domain"
)

func (j PlanWatch) watchTerminating(ctx context.Context, tx pgx.Tx, row storedPlan,
	before Plan, items []planWatchInstalment, day string, run JobRun,
) error {
	termination, found, err := lockOpenPlanTermination(ctx, tx, row.Reference)
	if err != nil || !found || termination.State != PlanTerminationProposed ||
		!termination.Defaulted {
		return err
	}
	paid, err := planTerminationArrearsClear(items, day)
	if err != nil || !paid {
		return err
	}
	return j.cancelDefaultTermination(ctx, tx, row, before, termination, run)
}

func (j PlanWatch) cancelDefaultTermination(ctx context.Context, tx pgx.Tx,
	row storedPlan, before Plan, termination storedPlanTermination, run JobRun,
) error {
	now := j.Clock.Now().UTC()
	if termination.ApprovalID > 0 {
		if err := closeOpenApproval(ctx, tx, termination.ApprovalID, now); err != nil {
			return err
		}
	}
	previous := termination
	termination.State = PlanTerminationCancel
	termination.DecisionReason = planTerminationReasonPaid
	termination.DecidedBy = domain.PrincipalID(Source)
	termination.Revision++
	termination.UpdatedAt = now
	if err := updatePlanTermination(ctx, tx, termination, previous.Revision); err != nil {
		return err
	}
	runID := strconv.FormatInt(run.ID, 10)
	if err := writePlanTerminationHistory(ctx, tx, audit.NewWriter(j.Clock),
		planTerminationHistory{Before: &previous, After: termination,
			Action: planActionTerminationCancelled, Actor: domain.PrincipalID(Source),
			Channel: audit.ChannelService, Reason: planTerminationReasonPaid,
			Basis: j.Pack.Edition, Correlation: "payments-job-" + runID, JobRun: runID}); err != nil {
		return err
	}
	_, err := j.moveWatchedPlan(ctx, tx, row, before, PlanStateActive, run)
	return err
}

func (j PlanWatch) openDefaultTermination(ctx context.Context, tx pgx.Tx,
	plan Plan, overdue planWatchInstalment, items []planWatchInstalment, scale int, run JobRun,
) error {
	now := j.Clock.Now().UTC()
	reference := planTerminationReference + strings.ToLower(rand.Text())
	row := storedPlanTermination{
		Reference: reference, PlanReference: plan.Reference,
		State: PlanTerminationProposed, Defaulted: true,
		Maker: domain.PrincipalID(Source), Revision: 1,
		CreatedAt: now, UpdatedAt: now,
	}
	if err := j.prepareDefaultReview(ctx, tx, &row, plan, now); err != nil {
		return err
	}
	if err := insertPlanTermination(ctx, tx, row); err != nil {
		return err
	}
	runID := strconv.FormatInt(run.ID, 10)
	action := planActionTerminationProposed
	if row.State == PlanTerminationApproved {
		action = planActionTerminationApproved
	}
	if err := writePlanTerminationHistory(ctx, tx, audit.NewWriter(j.Clock),
		planTerminationHistory{After: row, Action: action, Actor: domain.PrincipalID(Source),
			Channel: audit.ChannelService, Basis: j.Pack.Edition,
			Correlation: "payments-job-" + runID, JobRun: runID}); err != nil {
		return err
	}
	if err := j.publishPlanDefaulted(ctx, tx, plan, overdue, reference, scale, run); err != nil {
		return err
	}
	if row.State != PlanTerminationApproved {
		return nil
	}
	return appendPlanTerminatedInstruction(ctx, tx, j.Pack, plan, items, now)
}

func (j PlanWatch) prepareDefaultReview(ctx context.Context, tx pgx.Tx,
	row *storedPlanTermination, plan Plan, now time.Time,
) error {
	switch j.Pack.Payments.Plans.DefaultAction {
	case countrypack.PlanDefaultTerminate:
		row.State = PlanTerminationApproved
		row.DecidedBy = domain.PrincipalID(Source)
		return nil
	case countrypack.PlanDefaultPropose:
		review, err := NewApprovalService(j.Store, j.Pack, j.Clock).openTx(ctx, tx, OpenReview{
			TargetKind: planTerminationApprovalKind, TargetReference: row.Reference,
			Maker: domain.PrincipalID(Source), Amount: plan.Arrears,
		}, now)
		if err != nil {
			return err
		}
		row.ApprovalID = review.ID
		return nil
	default:
		return fmt.Errorf("unknown plan default action")
	}
}

func (j PlanWatch) publishPlanDefaulted(ctx context.Context, tx pgx.Tx,
	plan Plan, overdue planWatchInstalment, terminationReference string, scale int, run JobRun,
) error {
	amount, err := planWatchAmount(plan, overdue, scale)
	if err != nil {
		return err
	}
	graceUntil, err := planAddDays(overdue.DueDate, j.Pack.Payments.Plans.GraceDays)
	if err != nil {
		return err
	}
	day, err := j.Pack.LocalDay(run.Cutoff)
	if err != nil {
		return err
	}
	data, err := json.Marshal(PlanDefaulted{
		PayloadSchema: domain.VersionOne(SchemaPlanDefaulted),
		Reference:     plan.Reference, AccountReference: plan.AccountReference,
		RegistrationReference: plan.RegistrationReference,
		TaxpayerReference:     plan.TaxpayerReference, TaxType: plan.TaxType,
		Currency: plan.Currency, InstalmentNumber: overdue.Number,
		DueDate: overdue.DueDate, Amount: amount, GraceUntil: graceUntil,
		DefaultedOn: day,
	})
	if err != nil {
		return fmt.Errorf("encode plan defaulted payload: %w", err)
	}
	id := PlanDefaultedAction + ":" + plan.Reference + ":" + terminationReference
	return appendPaymentEvent(ctx, tx, Event{
		ID: id, Type: PlanDefaultedType, Subject: plan.Reference,
		Time: run.Cutoff.UTC(), Data: data,
	}, plan.Revision)
}
