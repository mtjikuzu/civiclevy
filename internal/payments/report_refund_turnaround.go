package payments

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"sort"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/audit"
	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/domain"
	"github.com/mtjikuzu/civiclevy/internal/payments/delay"
)

const (
	// ReportKindRefundTurnaround is the refund claim turnaround report.
	ReportKindRefundTurnaround = "refund_turnaround"
	refundTurnaroundPeriod     = "2006-01"
)

var refundTurnaroundTerminalStates = []string{
	RefundClaimStatePaid,
	RefundClaimStateSettledBySetOff,
	RefundClaimStateRejected,
}

type refundTurnaroundRow struct {
	Period            string `json:"period"`
	TaxType           string `json:"tax_type"`
	Count             int    `json:"count"`
	Value             string `json:"value"`
	WithinCount       int    `json:"within_count"`
	WithinValue       string `json:"within_value"`
	OutsideCount      int    `json:"outside_count"`
	OutsideValue      string `json:"outside_value"`
	WithinShareCount  string `json:"within_share_count"`
	WithinShareValue  string `json:"within_share_value"`
	OutsideShareCount string `json:"outside_share_count"`
	OutsideShareValue string `json:"outside_share_value"`
	LimitDays         int    `json:"limit_days"`
	PausedDays        int    `json:"paused_days"`
}

type refundTurnaroundClaim struct {
	Reference  string
	TaxType    string
	ValueMinor int64
	CreatedAt  time.Time
	OutcomeAt  *time.Time
	Pauses     []RefundClockPause
}

type refundTurnaroundKey struct {
	period  string
	taxType string
}

type refundTurnaroundTotals struct {
	count        int
	value        int64
	withinCount  int
	withinValue  int64
	outsideCount int
	outsideValue int64
	limitDays    int
	pausedDays   int
}

type refundTurnaroundResult struct {
	Period      string
	ElapsedDays int
	PausedDays  int
	Within      bool
	LimitDays   int
}

// refundTurnaroundEvaluate classifies one claim as of the cutoff day. Elapsed
// and paused days both use local calendar days; pauses are reported beside
// the measure and never subtracted from it.
func refundTurnaroundEvaluate(pack *countrypack.Pack, cutoff time.Time,
	claim refundTurnaroundClaim,
) (refundTurnaroundResult, error) {
	policy, ok := pack.RefundTaxPolicy(claim.TaxType)
	if !ok || policy.LimitDays < 1 {
		return refundTurnaroundResult{}, fmt.Errorf(
			"refund turnaround claim %q has no refund policy for tax type %q",
			claim.Reference, claim.TaxType)
	}
	claimDay, err := refundTurnaroundLocalDay(pack, claim.CreatedAt)
	if err != nil {
		return refundTurnaroundResult{}, err
	}
	endDay, closed, err := refundTurnaroundEndDay(pack, cutoff, claim)
	if err != nil {
		return refundTurnaroundResult{}, err
	}
	if endDay.Before(claimDay) {
		endDay = claimDay
	}
	paused, err := refundTurnaroundPausedDays(pack, claimDay, endDay, claim.Pauses)
	if err != nil {
		return refundTurnaroundResult{}, err
	}
	elapsed := int(endDay.Sub(claimDay) / (24 * time.Hour))
	return refundTurnaroundResult{
		Period:      claimDay.Format(refundTurnaroundPeriod),
		ElapsedDays: elapsed,
		PausedDays:  paused,
		Within:      closed && elapsed <= policy.LimitDays,
		LimitDays:   policy.LimitDays,
	}, nil
}

func refundTurnaroundLocalDay(pack *countrypack.Pack, at time.Time) (time.Time, error) {
	text, err := pack.LocalDay(at)
	if err != nil {
		return time.Time{}, err
	}
	return time.Parse(time.DateOnly, text)
}

func refundTurnaroundEndDay(pack *countrypack.Pack, cutoff time.Time,
	claim refundTurnaroundClaim,
) (time.Time, bool, error) {
	if claim.OutcomeAt == nil {
		return cutoff, false, nil
	}
	outcomeDay, err := refundTurnaroundLocalDay(pack, *claim.OutcomeAt)
	if err != nil {
		return time.Time{}, false, err
	}
	if outcomeDay.After(cutoff) {
		return cutoff, false, nil
	}
	return outcomeDay, true, nil
}

func refundTurnaroundPausedDays(pack *countrypack.Pack, claimDay, endDay time.Time,
	pauses []RefundClockPause,
) (int, error) {
	converted, err := delayPauses(pack, pauses)
	if err != nil {
		return 0, err
	}
	summary := delay.Compute(delay.Input{
		AcceptedAt: claimDay,
		AsOf:       endDay,
		Pauses:     converted,
	})
	return summary.PausedDays, nil
}

func buildRefundTurnaroundRows(pack *countrypack.Pack, day string,
	claims []refundTurnaroundClaim,
) ([]refundTurnaroundRow, error) {
	if pack == nil {
		return nil, domain.ErrUnavailable
	}
	if err := validateReportDay(day); err != nil {
		return nil, err
	}
	cutoff, err := time.Parse(time.DateOnly, day)
	if err != nil {
		return nil, err
	}
	totals, err := refundTurnaroundTotalsByGroup(pack, cutoff, claims)
	if err != nil {
		return nil, err
	}
	return refundTurnaroundRowsFromTotals(pack, totals)
}

func refundTurnaroundTotalsByGroup(pack *countrypack.Pack, cutoff time.Time,
	claims []refundTurnaroundClaim,
) (map[refundTurnaroundKey]refundTurnaroundTotals, error) {
	totals := make(map[refundTurnaroundKey]refundTurnaroundTotals)
	for _, claim := range claims {
		if claim.ValueMinor <= 0 {
			return nil, domain.ErrUnavailable
		}
		result, err := refundTurnaroundEvaluate(pack, cutoff, claim)
		if err != nil {
			return nil, err
		}
		key := refundTurnaroundKey{period: result.Period, taxType: claim.TaxType}
		cell := totals[key]
		if cell.value > math.MaxInt64-claim.ValueMinor {
			return nil, domain.ErrUnavailable
		}
		cell.count++
		cell.value += claim.ValueMinor
		cell.limitDays = result.LimitDays
		cell.pausedDays += result.PausedDays
		if result.Within {
			cell.withinCount++
			cell.withinValue += claim.ValueMinor
		} else {
			cell.outsideCount++
			cell.outsideValue += claim.ValueMinor
		}
		totals[key] = cell
	}
	return totals, nil
}

func refundTurnaroundRowsFromTotals(pack *countrypack.Pack,
	totals map[refundTurnaroundKey]refundTurnaroundTotals,
) ([]refundTurnaroundRow, error) {
	keys := make([]refundTurnaroundKey, 0, len(totals))
	for key := range totals {
		keys = append(keys, key)
	}
	sort.Slice(keys, func(i, j int) bool {
		if keys[i].period == keys[j].period {
			return keys[i].taxType < keys[j].taxType
		}
		return keys[i].period < keys[j].period
	})
	rows := make([]refundTurnaroundRow, 0, len(keys))
	for _, key := range keys {
		row, err := refundTurnaroundRowFromTotals(pack, key, totals[key])
		if err != nil {
			return nil, err
		}
		rows = append(rows, row)
	}
	return rows, nil
}

func refundTurnaroundRowFromTotals(pack *countrypack.Pack, key refundTurnaroundKey,
	cell refundTurnaroundTotals,
) (refundTurnaroundRow, error) {
	var formatted [3]string
	for index, minor := range [3]int64{cell.value, cell.withinValue, cell.outsideValue} {
		money, err := domain.NewMoney(pack.Currency, pack.FractionalDigits, minor)
		if err != nil {
			return refundTurnaroundRow{}, err
		}
		formatted[index] = money.String()
	}
	return refundTurnaroundRow{
		Period:            key.period,
		TaxType:           key.taxType,
		Count:             cell.count,
		Value:             formatted[0],
		WithinCount:       cell.withinCount,
		WithinValue:       formatted[1],
		OutsideCount:      cell.outsideCount,
		OutsideValue:      formatted[2],
		WithinShareCount:  reportShare(int64(cell.withinCount), int64(cell.count)),
		WithinShareValue:  reportShare(cell.withinValue, cell.value),
		OutsideShareCount: reportShare(int64(cell.outsideCount), int64(cell.count)),
		OutsideShareValue: reportShare(cell.outsideValue, cell.value),
		LimitDays:         cell.limitDays,
		PausedDays:        cell.pausedDays,
	}, nil
}

func (r ReportBuild) refundTurnaroundRows(ctx context.Context, tx pgx.Tx,
	day string,
) (json.RawMessage, error) {
	if r.Pack == nil {
		return nil, domain.ErrUnavailable
	}
	if err := validateReportDay(day); err != nil {
		return nil, err
	}
	_, cutoffEnd, err := r.Pack.LocalDayBounds(day)
	if err != nil {
		return nil, err
	}
	claims, err := loadRefundTurnaroundClaims(ctx, tx, r.Pack, cutoffEnd)
	if err != nil {
		return nil, err
	}
	rows, err := buildRefundTurnaroundRows(r.Pack, day, claims)
	if err != nil {
		return nil, err
	}
	return json.Marshal(rows)
}

const refundTurnaroundClaimsSQL = `SELECT c.reference, c.tax_type, c.amount_minor, c.created_at,
	c.currency, c.fractional_digits,
	(SELECT min(h.recorded_at) FROM history_record h
	 WHERE h.target_kind = $2 AND h.target = c.reference AND h.outcome = $3
		AND h.next_state = ANY($4::text[]) AND h.recorded_at <= $1) AS outcome_at
	FROM payments.refund_claim c
	WHERE c.created_at <= $1
	ORDER BY c.reference`

const refundTurnaroundPausesSQL = `SELECT p.claim_reference, p.reason, p.opened_at, p.closed_at
	FROM payments.refund_clock_pause p
	JOIN payments.refund_claim c ON c.reference = p.claim_reference
	WHERE c.created_at <= $1
	ORDER BY p.claim_reference, p.opened_at, p.id`

func loadRefundTurnaroundClaims(ctx context.Context, tx pgx.Tx, pack *countrypack.Pack,
	cutoff time.Time,
) ([]refundTurnaroundClaim, error) {
	claims, err := scanRefundTurnaroundClaims(ctx, tx, pack, cutoff)
	if err != nil || len(claims) == 0 {
		return claims, err
	}
	pauses, err := loadRefundTurnaroundPauses(ctx, tx, cutoff)
	if err != nil {
		return nil, err
	}
	for index := range claims {
		claims[index].Pauses = pauses[claims[index].Reference]
	}
	return claims, nil
}

func scanRefundTurnaroundClaims(ctx context.Context, tx pgx.Tx, pack *countrypack.Pack,
	cutoff time.Time,
) ([]refundTurnaroundClaim, error) {
	rows, err := tx.Query(ctx, refundTurnaroundClaimsSQL,
		cutoff, refundClaimKind, audit.OutcomeSuccess, refundTurnaroundTerminalStates)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var claims []refundTurnaroundClaim
	for rows.Next() {
		var claim refundTurnaroundClaim
		var currency string
		var fractionalDigits int
		if err := rows.Scan(&claim.Reference, &claim.TaxType, &claim.ValueMinor,
			&claim.CreatedAt, &currency, &fractionalDigits, &claim.OutcomeAt); err != nil {
			return nil, err
		}
		if currency != pack.Currency || fractionalDigits != pack.FractionalDigits {
			return nil, domain.ErrUnavailable
		}
		claim.CreatedAt = claim.CreatedAt.UTC()
		if claim.OutcomeAt != nil {
			outcome := claim.OutcomeAt.UTC()
			claim.OutcomeAt = &outcome
		}
		claims = append(claims, claim)
	}
	return claims, rows.Err()
}

func loadRefundTurnaroundPauses(ctx context.Context, tx pgx.Tx, cutoff time.Time,
) (map[string][]RefundClockPause, error) {
	rows, err := tx.Query(ctx, refundTurnaroundPausesSQL, cutoff)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	pauses := make(map[string][]RefundClockPause)
	for rows.Next() {
		var reference string
		var pause RefundClockPause
		if err := rows.Scan(&reference, &pause.Reason, &pause.OpenedAt, &pause.ClosedAt); err != nil {
			return nil, err
		}
		pauses[reference] = append(pauses[reference], normalizePause(pause))
	}
	return pauses, rows.Err()
}
