package accounting

import (
	"context"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/accounting/charge"
	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/domain"
)

const (
	latePaymentPenaltyKind      = "late_payment"
	latePaymentPenaltyComponent = "LPPEN"
)

// LatePaymentPenalty computes a liability's cumulative late-payment penalty
// over its principal timeline through an inclusive pack day.
func LatePaymentPenalty(pack *countrypack.Pack, timeline PrincipalTimeline, through string) (charge.Result, error) {
	if pack == nil || len(timeline) == 0 {
		return charge.Result{}, domain.ErrInvalid
	}
	penalty, ok := penaltyFor(pack, latePaymentPenaltyKind)
	if !ok {
		return charge.Result{}, countrypack.ErrMissingPolicy
	}
	original := timeline[0].From
	timeline = timeline.afterExtension(latePaymentPenaltyComponent)
	// The job can already be accruing interest on the new due day.
	// Tax is only overdue after that day, as for an unextended liability.
	if through == timeline[0].From && through > original {
		zero, err := packMoney(pack, 0)
		return charge.Result{Amount: zero}, err
	}
	periods := make([]charge.PenaltyPeriod, len(timeline))
	for i, segment := range timeline {
		held := segment.Held.Penalty
		periods[i] = charge.PenaltyPeriod{
			From: segment.From, Until: segment.Until, Unpaid: segment.Unpaid,
			Stopped:   segment.Stops.StopsPenalty && (held == 0 || held == segment.Unpaid.MinorUnits()),
			HeldMinor: held,
		}
	}
	return penalty.MonthlyPenalty(periods, through)
}

// BringLatePaymentPenaltyUpToDate posts a liability's late-payment penalty
// remainder through an inclusive pack day, reading lines recorded up to
// cutoff. A run ID of zero records a charge outside a job.
func (s *Service) BringLatePaymentPenaltyUpToDate(ctx context.Context, tx pgx.Tx, pack *countrypack.Pack, liabilityReference, day string, cutoff time.Time, runID int64) (int64, error) {
	timeline, err := BuildPrincipalTimeline(ctx, tx, pack, liabilityReference, cutoff)
	if err != nil {
		return 0, err
	}
	if len(timeline) == 0 {
		return 0, nil
	}
	result, err := LatePaymentPenalty(pack, timeline, day)
	if err != nil {
		return 0, err
	}
	if day < timeline[0].From {
		return 0, nil
	}
	first := timeline.chargeStart(latePaymentPenaltyComponent, day)
	basis, err := packMoney(pack, first.Unpaid.MinorUnits()-first.Held.Penalty)
	if err != nil {
		return 0, err
	}
	return s.PostCharge(ctx, tx, ChargeRequest{
		LiabilityReference: liabilityReference,
		Component:          latePaymentPenaltyComponent,
		CoversFrom:         first.From,
		CoversTo:           day,
		Basis:              basis,
		Due:                result.Amount,
		Capped:             result.Capped,
		RunID:              runID,
	})
}
