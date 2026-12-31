package payments

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"sort"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/domain"
)

const (
	// ReportKindServiceCharter is the quarterly service charter report.
	ReportKindServiceCharter = "service_charter"

	serviceCharterMeasureTurnaround    = "turnaround"
	serviceCharterMeasureChannelMix    = "channel_mix"
	serviceCharterMeasureDelayInterest = "delay_interest"
	serviceCharterWithheldSmallCell    = "small_cell"
	serviceCharterQuarterLayout        = "%04d-Q%d"
)

type serviceCharterRow struct {
	Quarter           string `json:"quarter"`
	Measure           string `json:"measure"`
	TaxType           string `json:"tax_type,omitempty"`
	ChannelKind       string `json:"channel_kind,omitempty"`
	Electronic        *bool  `json:"electronic,omitempty"`
	Count             int    `json:"count,omitempty"`
	Value             string `json:"value,omitempty"`
	WithinCount       int    `json:"within_count,omitempty"`
	WithinValue       string `json:"within_value,omitempty"`
	OutsideCount      int    `json:"outside_count,omitempty"`
	OutsideValue      string `json:"outside_value,omitempty"`
	WithinShareCount  string `json:"within_share_count,omitempty"`
	WithinShareValue  string `json:"within_share_value,omitempty"`
	OutsideShareCount string `json:"outside_share_count,omitempty"`
	OutsideShareValue string `json:"outside_share_value,omitempty"`
	LimitDays         int    `json:"limit_days,omitempty"`
	PausedDays        int    `json:"paused_days,omitempty"`
	ShareCount        string `json:"share_count,omitempty"`
	ShareValue        string `json:"share_value,omitempty"`
	Withheld          bool   `json:"withheld"`
	WithheldReason    string `json:"withheld_reason,omitempty"`
}

type serviceCharterQuarter struct {
	Label    string
	StartDay string
	EndDay   string
	Start    time.Time
	End      time.Time
}

type serviceCharterData struct {
	Claims   []refundTurnaroundClaim
	Payments []electronicSharePayment
	Interest []serviceCharterInterest
	Reversed map[string]bool
}

type serviceCharterInterest struct {
	TaxType       string
	InterestMinor int64
}

type serviceCharterInterestTotals struct {
	count int
	value int64
}

func serviceCharterQuarterBounds(pack *countrypack.Pack, day string) (serviceCharterQuarter, error) {
	if pack == nil {
		return serviceCharterQuarter{}, domain.ErrUnavailable
	}
	if err := validateReportDay(day); err != nil {
		return serviceCharterQuarter{}, err
	}
	parsed, err := time.Parse(time.DateOnly, day)
	if err != nil {
		return serviceCharterQuarter{}, err
	}
	quarter := (int(parsed.Month())-1)/3 + 1
	firstMonth := time.Month((quarter-1)*3 + 1)
	start := time.Date(parsed.Year(), firstMonth, 1, 0, 0, 0, 0, time.UTC)
	startDay := start.Format(time.DateOnly)
	startInstant, _, err := pack.LocalDayBounds(startDay)
	if err != nil {
		return serviceCharterQuarter{}, err
	}
	_, endInstant, err := pack.LocalDayBounds(day)
	if err != nil {
		return serviceCharterQuarter{}, err
	}
	return serviceCharterQuarter{
		Label:    fmt.Sprintf(serviceCharterQuarterLayout, parsed.Year(), quarter),
		StartDay: startDay,
		EndDay:   day,
		Start:    startInstant,
		End:      endInstant,
	}, nil
}

func buildServiceCharterRows(pack *countrypack.Pack, day string,
	data serviceCharterData,
) ([]serviceCharterRow, error) {
	if pack == nil {
		return nil, domain.ErrUnavailable
	}
	limit := pack.Payments.Reports.SmallCellLimit
	if limit < 1 {
		return nil, errors.New("service charter report has no small-cell limit")
	}
	quarter, err := serviceCharterQuarterBounds(pack, day)
	if err != nil {
		return nil, err
	}
	rows, err := serviceCharterTurnaroundRows(pack, quarter, data.Claims, limit)
	if err != nil {
		return nil, err
	}
	channels, err := serviceCharterChannelRows(pack, quarter.Label, data.Payments,
		data.Reversed, limit)
	if err != nil {
		return nil, err
	}
	interest, err := serviceCharterInterestRows(pack, quarter.Label, data.Interest, limit)
	if err != nil {
		return nil, err
	}
	rows = append(rows, channels...)
	rows = append(rows, interest...)
	return rows, nil
}

func serviceCharterTurnaroundRows(pack *countrypack.Pack, quarter serviceCharterQuarter,
	claims []refundTurnaroundClaim, limit int,
) ([]serviceCharterRow, error) {
	selected := serviceCharterClaimsInQuarter(quarter, claims)
	grouped, err := refundTurnaroundTotalsByGroup(pack, quarter.End, selected)
	if err != nil {
		return nil, err
	}
	byTaxType := make(map[string]refundTurnaroundTotals)
	for key, cell := range grouped {
		merged := byTaxType[key.taxType]
		if err := addRefundTurnaroundTotals(&merged, cell); err != nil {
			return nil, err
		}
		byTaxType[key.taxType] = merged
	}
	rows := make([]serviceCharterRow, 0, len(byTaxType))
	for _, taxType := range sortedServiceCharterKeys(byTaxType) {
		cell := byTaxType[taxType]
		if cell.count < limit {
			row := withheldServiceCharterRow(quarter.Label, serviceCharterMeasureTurnaround)
			row.TaxType = taxType
			rows = append(rows, row)
			continue
		}
		formatted, err := refundTurnaroundRowFromTotals(pack,
			refundTurnaroundKey{period: quarter.Label, taxType: taxType}, cell)
		if err != nil {
			return nil, err
		}
		rows = append(rows, serviceCharterTurnaroundRow(quarter.Label, taxType, formatted))
	}
	return rows, nil
}

func serviceCharterClaimsInQuarter(quarter serviceCharterQuarter,
	claims []refundTurnaroundClaim,
) []refundTurnaroundClaim {
	selected := make([]refundTurnaroundClaim, 0, len(claims))
	for _, claim := range claims {
		if claim.CreatedAt.Before(quarter.Start) || claim.CreatedAt.After(quarter.End) {
			continue
		}
		selected = append(selected, claim)
	}
	return selected
}

func addRefundTurnaroundTotals(dst *refundTurnaroundTotals,
	add refundTurnaroundTotals,
) error {
	if add.value > math.MaxInt64-dst.value ||
		add.withinValue > math.MaxInt64-dst.withinValue ||
		add.outsideValue > math.MaxInt64-dst.outsideValue {
		return domain.ErrUnavailable
	}
	dst.count += add.count
	dst.value += add.value
	dst.withinCount += add.withinCount
	dst.withinValue += add.withinValue
	dst.outsideCount += add.outsideCount
	dst.outsideValue += add.outsideValue
	dst.limitDays = add.limitDays
	dst.pausedDays += add.pausedDays
	return nil
}

func serviceCharterTurnaroundRow(quarter, taxType string,
	formatted refundTurnaroundRow,
) serviceCharterRow {
	return serviceCharterRow{
		Quarter: quarter, Measure: serviceCharterMeasureTurnaround,
		TaxType: taxType, Count: formatted.Count, Value: formatted.Value,
		WithinCount: formatted.WithinCount, WithinValue: formatted.WithinValue,
		OutsideCount: formatted.OutsideCount, OutsideValue: formatted.OutsideValue,
		WithinShareCount: formatted.WithinShareCount, WithinShareValue: formatted.WithinShareValue,
		OutsideShareCount: formatted.OutsideShareCount, OutsideShareValue: formatted.OutsideShareValue,
		LimitDays: formatted.LimitDays, PausedDays: formatted.PausedDays,
	}
}

func serviceCharterChannelRows(pack *countrypack.Pack, quarter string,
	entries []electronicSharePayment, reversed map[string]bool, limit int,
) ([]serviceCharterRow, error) {
	totals, err := electronicShareTotalsByKind(pack, entries, reversed)
	if err != nil {
		return nil, err
	}
	wholeCount, wholeValue, err := serviceCharterChannelWhole(totals)
	if err != nil {
		return nil, err
	}
	rows := make([]serviceCharterRow, 0, len(totals))
	for _, kind := range electronicShareKindOrder {
		cell, ok := totals[kind]
		if !ok {
			continue
		}
		electronic := electronicShareKind(kind)
		if cell.count < limit {
			row := withheldServiceCharterRow(quarter, serviceCharterMeasureChannelMix)
			row.ChannelKind = kind
			row.Electronic = &electronic
			rows = append(rows, row)
			continue
		}
		value, moneyErr := domain.NewMoney(pack.Currency, pack.FractionalDigits, cell.value)
		if moneyErr != nil {
			return nil, moneyErr
		}
		rows = append(rows, serviceCharterRow{
			Quarter: quarter, Measure: serviceCharterMeasureChannelMix,
			ChannelKind: kind, Electronic: &electronic,
			Count: cell.count, Value: value.String(),
			ShareCount: reportShare(int64(cell.count), int64(wholeCount)),
			ShareValue: reportShare(cell.value, wholeValue),
		})
	}
	return rows, nil
}

func serviceCharterChannelWhole(totals map[string]electronicShareTotals) (int, int64, error) {
	var count int
	var value int64
	for _, cell := range totals {
		if count > math.MaxInt-cell.count || value > math.MaxInt64-cell.value {
			return 0, 0, domain.ErrUnavailable
		}
		count += cell.count
		value += cell.value
	}
	return count, value, nil
}

func serviceCharterInterestRows(pack *countrypack.Pack, quarter string,
	entries []serviceCharterInterest, limit int,
) ([]serviceCharterRow, error) {
	totals := make(map[string]serviceCharterInterestTotals)
	for _, entry := range entries {
		if entry.TaxType == "" || entry.InterestMinor <= 0 {
			return nil, domain.ErrUnavailable
		}
		cell := totals[entry.TaxType]
		if cell.value > math.MaxInt64-entry.InterestMinor {
			return nil, domain.ErrUnavailable
		}
		cell.count++
		cell.value += entry.InterestMinor
		totals[entry.TaxType] = cell
	}
	rows := make([]serviceCharterRow, 0, len(totals))
	for _, taxType := range sortedServiceCharterKeys(totals) {
		cell := totals[taxType]
		if cell.count < limit {
			row := withheldServiceCharterRow(quarter, serviceCharterMeasureDelayInterest)
			row.TaxType = taxType
			rows = append(rows, row)
			continue
		}
		value, err := domain.NewMoney(pack.Currency, pack.FractionalDigits, cell.value)
		if err != nil {
			return nil, err
		}
		rows = append(rows, serviceCharterRow{
			Quarter: quarter, Measure: serviceCharterMeasureDelayInterest,
			TaxType: taxType, Count: cell.count, Value: value.String(),
		})
	}
	return rows, nil
}

func withheldServiceCharterRow(quarter, measure string) serviceCharterRow {
	return serviceCharterRow{
		Quarter: quarter, Measure: measure,
		Withheld: true, WithheldReason: serviceCharterWithheldSmallCell,
	}
}

func sortedServiceCharterKeys[V any](values map[string]V) []string {
	keys := make([]string, 0, len(values))
	for key := range values {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	return keys
}

func (r ReportBuild) serviceCharterRows(ctx context.Context, tx pgx.Tx,
	day string,
) (json.RawMessage, error) {
	if r.Pack == nil {
		return nil, domain.ErrUnavailable
	}
	quarter, err := serviceCharterQuarterBounds(r.Pack, day)
	if err != nil {
		return nil, err
	}
	claims, err := loadRefundTurnaroundClaims(ctx, tx, r.Pack, quarter.End)
	if err != nil {
		return nil, err
	}
	payments, err := loadServiceCharterPayments(ctx, tx, r.Pack,
		quarter.StartDay, quarter.EndDay)
	if err != nil {
		return nil, err
	}
	reversed, err := serviceCharterReversals(ctx, r.Ledger, payments)
	if err != nil {
		return nil, err
	}
	interest, err := loadServiceCharterInterest(ctx, tx, quarter.Start, quarter.End)
	if err != nil {
		return nil, err
	}
	rows, err := buildServiceCharterRows(r.Pack, day, serviceCharterData{
		Claims: claims, Payments: payments, Interest: interest, Reversed: reversed,
	})
	if err != nil {
		return nil, err
	}
	return json.Marshal(rows)
}

const serviceCharterPaymentsSQL = `SELECT p.reference, p.channel, p.bank_account, p.amount_minor,
	p.currency, p.fractional_digits, p.value_on::text,
	coalesce(array_agg(o.reference ORDER BY o.part_number)
		FILTER (WHERE o.reference IS NOT NULL), '{}')
	FROM payments.payment p
	LEFT JOIN payments.payment_part_outcome o ON o.payment_reference = p.reference
	WHERE p.state = $3 AND p.value_on >= $1::date AND p.value_on <= $2::date
	GROUP BY p.reference
	ORDER BY p.reference`

func loadServiceCharterPayments(ctx context.Context, tx pgx.Tx, pack *countrypack.Pack,
	startDay, endDay string,
) ([]electronicSharePayment, error) {
	rows, err := tx.Query(ctx, serviceCharterPaymentsSQL,
		startDay, endDay, PaymentStateCleared)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var entries []electronicSharePayment
	for rows.Next() {
		var entry electronicSharePayment
		var currency string
		var fractionalDigits int
		if err := rows.Scan(&entry.Reference, &entry.Channel, &entry.BankAccount,
			&entry.AmountMinor, &currency, &fractionalDigits, &entry.Day,
			&entry.PartReferences); err != nil {
			return nil, err
		}
		if currency != pack.Currency || fractionalDigits != pack.FractionalDigits {
			return nil, domain.ErrUnavailable
		}
		entries = append(entries, entry)
	}
	return entries, rows.Err()
}

func serviceCharterReversals(ctx context.Context, ledger LedgerFacts,
	entries []electronicSharePayment,
) (map[string]bool, error) {
	reversed := make(map[string]bool)
	if ledger == nil || len(entries) == 0 {
		return reversed, nil
	}
	accountsByDay := serviceCharterAccountsByDay(entries)
	for _, day := range sortedServiceCharterKeys(accountsByDay) {
		if err := serviceCharterDayReversals(ctx, ledger, day,
			accountsByDay[day], reversed); err != nil {
			return nil, err
		}
	}
	return reversed, nil
}

func serviceCharterAccountsByDay(entries []electronicSharePayment) map[string]map[string]bool {
	accountsByDay := make(map[string]map[string]bool)
	for _, entry := range entries {
		if entry.Day == "" || entry.BankAccount == "" {
			continue
		}
		if accountsByDay[entry.Day] == nil {
			accountsByDay[entry.Day] = make(map[string]bool)
		}
		accountsByDay[entry.Day][entry.BankAccount] = true
	}
	return accountsByDay
}

func serviceCharterDayReversals(ctx context.Context, ledger LedgerFacts, day string,
	accounts map[string]bool, reversed map[string]bool,
) error {
	for _, account := range sortedServiceCharterKeys(accounts) {
		err := collectReversedReceipts(ctx, ledger, day, account, reversed)
		if errors.Is(err, domain.ErrNotFound) {
			continue
		}
		if err != nil {
			return err
		}
	}
	return nil
}

const serviceCharterInterestSQL = `WITH scoped AS (
	SELECT h.target AS claim_reference, c.tax_type,
		COALESCE(max((h.metadata->>'interest_minor')::bigint) FILTER (
			WHERE h.recorded_at < $1), 0) AS before_minor,
		COALESCE(max((h.metadata->>'interest_minor')::bigint) FILTER (
			WHERE h.recorded_at <= $2), 0) AS end_minor,
		max(h.recorded_at) FILTER (
			WHERE h.recorded_at >= $1 AND h.recorded_at <= $2) AS credited_at
	FROM core.history_record h
	JOIN payments.refund_claim c ON c.reference = h.target
	WHERE h.target_kind = 'refund_claim' AND h.action = 'refund_interest_credited'
	  AND h.metadata ? 'interest_minor' AND h.recorded_at <= $2
	GROUP BY h.target, c.tax_type
)
SELECT tax_type, end_minor - before_minor
FROM scoped
WHERE end_minor > before_minor AND credited_at IS NOT NULL
ORDER BY tax_type, claim_reference`

func loadServiceCharterInterest(ctx context.Context, tx pgx.Tx,
	start, end time.Time,
) ([]serviceCharterInterest, error) {
	rows, err := tx.Query(ctx, serviceCharterInterestSQL, start, end)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var entries []serviceCharterInterest
	for rows.Next() {
		var entry serviceCharterInterest
		if err := rows.Scan(&entry.TaxType, &entry.InterestMinor); err != nil {
			return nil, err
		}
		entries = append(entries, entry)
	}
	return entries, rows.Err()
}
