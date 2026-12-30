package payments

import (
	"context"
	"errors"
	"strconv"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/audit"
	"github.com/mtjikuzu/civiclevy/internal/clock"
	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/domain"
)

// OrderExpiry expires composed, plan and advance orders past their validity
// day. Standing liability orders and account reference orders never expire.
type OrderExpiry struct {
	Store *Store
	Pack  *countrypack.Pack
	Clock clock.Clock
}

// Name identifies the job in the scheduler and Payments job history.
func (OrderExpiry) Name() string { return JobOrderExpiry }

// RunDaily expires every dated order whose validity day has ended.
func (j OrderExpiry) RunDaily(ctx context.Context, _ string) error {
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
	return worker.Run(ctx, j.Name(), run.ID, j.expireNext)
}

func (j OrderExpiry) expireNext(ctx context.Context, tx pgx.Tx, run JobRun) (string, error) {
	day := countrypack.StatutoryDay(j.Pack, run.Cutoff)
	row, found, err := lockNextExpiredOrder(ctx, tx, day, run.Checkpoint)
	if err != nil || !found {
		return "", err
	}
	before, err := row.view(j.Pack.FractionalDigits)
	if err != nil {
		return "", err
	}
	row.State = PaymentOrderStateExpired
	row.Revision++
	row.UpdatedAt = run.Cutoff.UTC()
	if err := updatePaymentOrderState(ctx, tx, row); err != nil {
		return "", err
	}
	after, err := row.view(j.Pack.FractionalDigits)
	if err != nil {
		return "", err
	}
	if err := j.writeExpiredHistory(ctx, tx, before, after, run); err != nil {
		return "", err
	}
	return after.Reference, nil
}

func lockNextExpiredOrder(ctx context.Context, tx pgx.Tx, day, after string,
) (storedPaymentOrder, bool, error) {
	row, err := scanPaymentOrder(tx.QueryRow(ctx, `SELECT `+paymentOrderColumns+`
		FROM `+paymentOrderTable+`
		WHERE kind IN ('composed', 'plan', 'advance')
		  AND state IN ('issued', 'part_paid')
		  AND valid_until IS NOT NULL AND valid_until <= $1::date
		  AND reference > $2
		ORDER BY reference LIMIT 1 FOR UPDATE`, day, after))
	if errors.Is(err, pgx.ErrNoRows) {
		return storedPaymentOrder{}, false, nil
	}
	if err != nil {
		return storedPaymentOrder{}, false, err
	}
	return row, true, nil
}

func (j OrderExpiry) writeExpiredHistory(ctx context.Context, tx pgx.Tx,
	before, after PaymentOrder, run JobRun,
) error {
	runID := strconv.FormatInt(run.ID, 10)
	return WriteHistory(ctx, tx, audit.NewWriter(j.Clock), HistoryChange{
		Record: audit.HistoryRecord{
			Target: after.Reference, TargetKind: paymentOrderTargetKind,
			TargetRevision: after.Revision, PreviousRevision: before.Revision,
			Action: PaymentOrderExpiredAction, Actor: domain.PrincipalID(Source),
			Outcome: audit.OutcomeSuccess, PreviousState: before.State, NextState: after.State,
			ChangedFields: []string{paymentOrderFieldState}, Purpose: paymentOrderPurpose,
			BasisReference: j.Pack.Edition, Channel: audit.ChannelService,
			CorrelationReference: "payments-job-" + runID,
		},
		Before: before, After: after, JobRun: runID,
	})
}
