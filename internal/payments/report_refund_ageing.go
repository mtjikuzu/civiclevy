package payments

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/domain"
)

const (
	// ReportKindRefundAgeing is the open refund claim ageing report.
	ReportKindRefundAgeing = "refund_ageing"

	refundAgeingStageVerification    = "verification"
	refundAgeingStageApproval        = "approval"
	refundAgeingStageAwaitingFunding = "awaiting_funding"
	refundAgeingStageQueued          = "queued"
)

var refundAgeingStages = []string{
	refundAgeingStageVerification,
	refundAgeingStageApproval,
	refundAgeingStageAwaitingFunding,
	refundAgeingStageQueued,
}

type refundAgeingRow struct {
	Stage   string `json:"stage"`
	AgeBand string `json:"age_band"`
	Count   int    `json:"count"`
	Value   string `json:"value"`
}

type refundAgeingClaim struct {
	State               string
	CancellationPending bool
	ValueMinor          int64
	CreatedAt           time.Time
}

type refundAgeingKey struct {
	stage string
	band  string
}

type refundAgeingTotals struct {
	count int
	value int64
}

// refundAgeingStage groups open claim states into the queue stages. Closed
// claims are open only while a ledger cancellation is pending; they stay in
// the verification stage until that answer arrives.
func refundAgeingStage(state string, cancellationPending bool) (string, bool) {
	switch state {
	case refundSubmitted, refundVerifying:
		return refundAgeingStageVerification, true
	case refundReserved, refundPendingApproval, RefundClaimStateReducing, refundApproved:
		return refundAgeingStageApproval, true
	case RefundClaimStateAwaitingFunding, RefundClaimStateOffsetting:
		return refundAgeingStageAwaitingFunding, true
	case RefundClaimStateQueued:
		return refundAgeingStageQueued, true
	case RefundClaimStateWithdrawn, RefundClaimStateRejected:
		if cancellationPending {
			return refundAgeingStageVerification, true
		}
	}
	return "", false
}

func refundAgeingBand(age int, bands []countrypack.AgeBand) (string, error) {
	if len(bands) == 0 {
		return "", errors.New("refund ageing report has no age bands")
	}
	for _, band := range bands {
		if age >= band.FromDays && (band.ToDays == nil || age <= *band.ToDays) {
			return band.Code, nil
		}
	}
	return "", fmt.Errorf("refund ageing age %d is outside the pack age bands", age)
}

func refundAgeingAgeDays(pack *countrypack.Pack, day string, createdAt time.Time) (int, error) {
	createdDay, err := pack.LocalDay(createdAt)
	if err != nil {
		return 0, err
	}
	created, err := time.Parse(time.DateOnly, createdDay)
	if err != nil {
		return 0, err
	}
	cutoff, err := time.Parse(time.DateOnly, day)
	if err != nil {
		return 0, err
	}
	age := int(cutoff.Sub(created) / (24 * time.Hour))
	if age < 0 {
		return 0, nil
	}
	return age, nil
}

func buildRefundAgeingRows(pack *countrypack.Pack, day string, claims []refundAgeingClaim) ([]refundAgeingRow, error) {
	if pack == nil {
		return nil, domain.ErrUnavailable
	}
	bands := pack.Accounting.Reports.RefundAgeBands
	totals, err := refundAgeingTotalsByCell(pack, day, bands, claims)
	if err != nil {
		return nil, err
	}
	rows := make([]refundAgeingRow, 0, len(refundAgeingStages)*len(bands))
	for _, stage := range refundAgeingStages {
		for _, band := range bands {
			cell := totals[refundAgeingKey{stage: stage, band: band.Code}]
			value, moneyErr := domain.NewMoney(pack.Currency, pack.FractionalDigits, cell.value)
			if moneyErr != nil {
				return nil, moneyErr
			}
			rows = append(rows, refundAgeingRow{
				Stage: stage, AgeBand: band.Code, Count: cell.count, Value: value.String(),
			})
		}
	}
	return rows, nil
}

func refundAgeingTotalsByCell(pack *countrypack.Pack, day string, bands []countrypack.AgeBand,
	claims []refundAgeingClaim,
) (map[refundAgeingKey]refundAgeingTotals, error) {
	if len(bands) == 0 {
		return nil, errors.New("refund ageing report has no age bands")
	}
	if _, err := time.Parse(time.DateOnly, day); err != nil {
		return nil, err
	}
	totals := make(map[refundAgeingKey]refundAgeingTotals)
	for _, claim := range claims {
		stage, open := refundAgeingStage(claim.State, claim.CancellationPending)
		if !open {
			continue
		}
		age, err := refundAgeingAgeDays(pack, day, claim.CreatedAt)
		if err != nil {
			return nil, err
		}
		band, err := refundAgeingBand(age, bands)
		if err != nil {
			return nil, err
		}
		key := refundAgeingKey{stage: stage, band: band}
		cell := totals[key]
		if claim.ValueMinor < 0 || cell.value > math.MaxInt64-claim.ValueMinor {
			return nil, domain.ErrUnavailable
		}
		cell.count++
		cell.value += claim.ValueMinor
		totals[key] = cell
	}
	return totals, nil
}

func (r ReportBuild) refundAgeingRows(ctx context.Context, tx pgx.Tx, day string) (json.RawMessage, error) {
	if r.Pack == nil {
		return nil, domain.ErrUnavailable
	}
	_, end, err := r.Pack.LocalDayBounds(day)
	if err != nil {
		return nil, err
	}
	rows, err := tx.Query(ctx, `SELECT state, cancellation_pending,
		CASE WHEN net_residual_minor IS NOT NULL THEN net_residual_minor ELSE amount_minor END,
		created_at, currency, fractional_digits
		FROM payments.refund_claim
		WHERE `+openRefundClaim+` AND created_at <= $1`, end)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	claims, err := scanRefundAgeingClaims(rows, r.Pack)
	if err != nil {
		return nil, err
	}
	reportRows, err := buildRefundAgeingRows(r.Pack, day, claims)
	if err != nil {
		return nil, err
	}
	return json.Marshal(reportRows)
}

func scanRefundAgeingClaims(rows pgx.Rows, pack *countrypack.Pack) ([]refundAgeingClaim, error) {
	var claims []refundAgeingClaim
	for rows.Next() {
		var state, currency string
		var cancellationPending bool
		var valueMinor int64
		var fractionalDigits int
		var createdAt time.Time
		if err := rows.Scan(&state, &cancellationPending, &valueMinor, &createdAt,
			&currency, &fractionalDigits); err != nil {
			return nil, err
		}
		if currency != pack.Currency || fractionalDigits != pack.FractionalDigits {
			return nil, domain.ErrUnavailable
		}
		claims = append(claims, refundAgeingClaim{
			State: state, CancellationPending: cancellationPending,
			ValueMinor: valueMinor, CreatedAt: createdAt,
		})
	}
	return claims, rows.Err()
}
