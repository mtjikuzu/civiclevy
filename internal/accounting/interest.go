package accounting

import (
	"context"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/accounting/charge"
	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/domain"
)

const interestComponent = "INTRES"

// InterestDue computes a liability's cumulative interest over its principal
// timeline through an inclusive pack day.
func InterestDue(pack *countrypack.Pack, timeline PrincipalTimeline, through string) (charge.InterestResult, error) {
	if pack == nil || len(timeline) == 0 {
		return charge.InterestResult{}, domain.ErrInvalid
	}
	date, err := time.Parse(time.DateOnly, through)
	if err != nil {
		return charge.InterestResult{}, err
	}
	zero, err := domain.NewMoney(pack.Currency, pack.FractionalDigits, 0)
	if err != nil {
		return charge.InterestResult{}, err
	}
	timeline = timeline.afterExtension(interestComponent)
	periods := interestPeriods(timeline, date.AddDate(0, 0, 1).Format(time.DateOnly))
	if len(periods) == 0 {
		return charge.InterestResult{Amount: zero}, nil
	}
	return charge.EvaluateInterest(periods, interestRates(pack.Accounting.Interest.Rates), interestPolicy(pack), zero)
}

func interestPolicy(pack *countrypack.Pack) charge.InterestPolicy {
	configured := pack.Accounting.Interest
	return charge.InterestPolicy{
		DayCount:      charge.DayCount(configured.DayCount),
		Rounding:      pack.Rounding,
		Compounding:   charge.Compounding(configured.Compounding),
		GraceDays:     configured.GraceDays,
		GraceRunsFrom: charge.GraceStart(configured.GraceRunsFrom),
		CapRatio:      &configured.CapRatio,
	}
}

func interestRates(rows countrypack.DatedTable[domain.Decimal]) []charge.InterestRate {
	rates := make([]charge.InterestRate, 0, len(rows))
	for _, row := range rows {
		rates = append(rates, charge.InterestRate{From: row.From, Until: row.Until, Annual: row.Value})
	}
	// Dated tables validate in chronological order without mutating the pack.
	slices.SortFunc(rates, func(a, b charge.InterestRate) int { return strings.Compare(a.From, b.From) })
	return rates
}

// interestPeriods clips the open-ended principal timeline to the exclusive end
// day, preserving contiguous principal periods for the formula. A held slice
// is excluded from the period's accrual base.
func interestPeriods(timeline PrincipalTimeline, end string) []charge.PrincipalPeriod {
	periods := make([]charge.PrincipalPeriod, 0, len(timeline))
	for _, segment := range timeline {
		if segment.From >= end {
			break
		}
		until := segment.Until
		if until == "" || until > end {
			until = end
		}
		held := segment.Held.Interest
		if segment.Stops.StopsInterest && held == 0 {
			held = segment.Unpaid.MinorUnits()
		}
		periods = append(periods, charge.PrincipalPeriod{
			From: segment.From, Until: until, Unpaid: segment.Unpaid,
			HeldMinor: held,
		})
	}
	return periods
}

// BringInterestUpToDate posts a liability's interest remainder through an
// inclusive pack day, reading lines recorded up to cutoff. A run ID of zero
// records a charge outside a job.
func (s *Service) BringInterestUpToDate(ctx context.Context, tx pgx.Tx, pack *countrypack.Pack,
	liabilityReference, day string, cutoff time.Time, runID int64) (int64, error) {
	timeline, err := BuildPrincipalTimeline(ctx, tx, pack, liabilityReference, cutoff)
	if err != nil {
		return 0, err
	}
	if len(timeline) == 0 {
		return 0, nil
	}
	if _, err := time.Parse(time.DateOnly, day); err != nil {
		return 0, err
	}
	if day < timeline[0].From {
		return 0, nil
	}
	result, err := InterestDue(pack, timeline, day)
	if err != nil {
		return 0, err
	}
	first := timeline.chargeStart(interestComponent, day)
	basis, err := packMoney(pack, first.Unpaid.MinorUnits()-first.Held.Interest)
	if err != nil {
		return 0, err
	}
	return s.PostCharge(ctx, tx, ChargeRequest{
		LiabilityReference: liabilityReference,
		Component:          interestComponent,
		CoversFrom:         first.From,
		CoversTo:           day,
		Basis:              basis,
		Due:                result.Amount,
		Capped:             result.Capped,
		RunID:              runID,
	})
}
