package accounting

import (
	"context"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/audit"
	"github.com/mtjikuzu/civiclevy/internal/clock"
	"github.com/mtjikuzu/civiclevy/internal/domain"
	"github.com/mtjikuzu/civiclevy/internal/paymentcontract"
)

const (
	planStateSettled = "settled"
	planSettled      = "plan_settled"
)

// settledPlan is a plan whose last instalment this journal settled.
type settledPlan struct {
	reference string
	revision  int
}

// settleCompletedPlans completes every active plan that this journal brought
// to its last settled instalment. The marker moves to settled, the plan's
// hold is lifted and plan_settled is published, all in the journal's own
// transaction. A journal that moved no instalment never reads the markers,
// which an import into an older schema does not have.
func (p journalPoster) settleCompletedPlans(ctx context.Context, tx pgx.Tx, j postedJournal) error {
	touched, err := touchedPlans(ctx, tx, j)
	if err != nil {
		return err
	}
	for _, plan := range touched {
		settled, moved, err := plan.settle(ctx, tx)
		if err != nil {
			return err
		}
		if !moved {
			continue
		}
		if err := p.completePlan(ctx, tx, j, settled); err != nil {
			return fmt.Errorf("settle plan %s: %w", plan.reference, err)
		}
	}
	return nil
}

// touchedPlans lists the plans that the journal posted an instalment line for.
// A termination clears the instalments by reversing them. That unwinds the
// plan and never settles it, so its entries are not counted.
func touchedPlans(ctx context.Context, tx pgx.Tx, j postedJournal) ([]touchedPlan, error) {
	rows, err := tx.Query(ctx, `SELECT DISTINCT l.account_id, l.origin_reference
		FROM ledger_entry e JOIN ledger_line n ON n.entry_id=e.id JOIN liability l ON l.id=n.liability_id
		WHERE e.journal_id=$1 AND l.origin=$2 AND e.kind NOT IN ($3,$4)`,
		j.ID, planKind, planCapitalReversalKind, planInterestReversal)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (touchedPlan, error) {
		var plan touchedPlan
		return plan, row.Scan(&plan.accountID, &plan.reference)
	})
}

// touchedPlan is a plan that one journal posted an instalment line for.
type touchedPlan struct {
	accountID int64
	reference string
}

// settle moves the plan's marker to settled when it is active and every
// instalment liability is settled. It reports whether the plan moved.
func (t touchedPlan) settle(ctx context.Context, tx pgx.Tx) (settledPlan, bool, error) {
	settled := settledPlan{reference: t.reference}
	err := tx.QueryRow(ctx, `UPDATE plan_marker m SET state=$3, revision=revision+1
		WHERE m.plan_reference=$2 AND m.account_id=$1 AND m.state=$4
		  AND NOT EXISTS (SELECT FROM liability l
			WHERE l.account_id=m.account_id AND l.origin=$5 AND l.origin_reference=m.plan_reference
			  AND l.settlement<>'settled')
		RETURNING m.revision`, t.accountID, t.reference, planStateSettled, planStateActive, planKind).Scan(&settled.revision)
	if errors.Is(err, pgx.ErrNoRows) {
		return settled, false, nil
	}
	return settled, err == nil, err
}

func (p journalPoster) completePlan(ctx context.Context, tx pgx.Tx, j postedJournal, plan settledPlan) error {
	err := audit.NewWriter(clock.NewFixedClock(j.RecordedAt)).WriteLocalHistory(ctx, tx, audit.HistoryRecord{
		Target: plan.reference, TargetKind: planMarkerKind, TargetRevision: plan.revision, PreviousRevision: plan.revision - 1,
		PreviousState: planStateActive, NextState: planStateSettled, Action: planSettled,
		Actor: accountingSource, Channel: audit.ChannelService, Outcome: audit.OutcomeSuccess,
		CorrelationReference: plan.reference, BasisReference: j.Reference,
	})
	if err != nil {
		return err
	}
	hold, err := findHold(ctx, tx, p.pack, paymentcontract.Source, plan.reference)
	if err != nil {
		return err
	}
	if hold.State == holdStateActive {
		if _, err := hold.lift(ctx, tx, p.pack, j.RecordedAt, accountingSource, plan.reference, j.RecordedAt); err != nil {
			return err
		}
	}
	return publishPlanSettled(ctx, tx, j, plan, p.pack.Currency, p.pack.FractionalDigits)
}

// publishPlanSettled tells Payments the plan is complete. A settled plan has
// nothing accelerated, so the accelerated amount is zero.
func publishPlanSettled(ctx context.Context, tx pgx.Tx, j postedJournal, plan settledPlan, currency string, scale int) error {
	var sequence int
	if err := tx.QueryRow(ctx, `SELECT nextval('outbox_sequence_seq')`).Scan(&sequence); err != nil {
		return err
	}
	none, err := domain.NewMoney(currency, scale, 0)
	if err != nil {
		return err
	}
	return appendPostingEvents(ctx, tx, []accountingEvent[PlanJournal]{{
		SpecVersion: cloudEventsVersion, Source: accountingSource, Type: "io.civiclevy.accounting." + planSettled,
		ID: "plan-settled:" + plan.reference, Subject: plan.reference, Revision: plan.revision, Sequence: sequence, Time: j.RecordedAt,
		Data: PlanJournal{PaymentReply: PaymentReply{PayloadSchema: domain.VersionOne("PlanSettled")},
			PlanReference: plan.reference, JournalReference: j.Reference, AcceleratedAmount: none.String()},
	}})
}
