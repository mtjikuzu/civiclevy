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
	periods := make([]charge.PenaltyPeriod, len(timeline))
	for i, segment := range timeline {
		held := segment.Held.Penalty
		periods[i] = charge.PenaltyPeriod{
			From: segment.From, Until: segment.Until, Unpaid: segment.Unpaid,
			Stopped:   segment.Stops.StopsPenalty && (held == 0 || held == segment.Unpaid.MinorUnits()),
			HeldMinor: held,
		}
	}
	penalty, ok := penaltyFor(pack, latePaymentPenaltyKind)
	if !ok {
		return charge.Result{}, countrypack.ErrMissingPolicy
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
	basis, err := packMoney(pack, timeline[0].Unpaid.MinorUnits()-timeline[0].Held.Penalty)
	if err != nil {
		return 0, err
	}
	return s.PostCharge(ctx, tx, ChargeRequest{
		LiabilityReference: liabilityReference,
		Component:          latePaymentPenaltyComponent,
		CoversFrom:         timeline[0].From,
		CoversTo:           day,
		Basis:              basis,
		Due:                result.Amount,
		Capped:             result.Capped,
		RunID:              runID,
	})
}
