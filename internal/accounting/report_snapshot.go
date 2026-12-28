package accounting

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/domain"
)

const (
	reportKindArrears   = "arrears"
	reportStateBuilding = "building"
	reportStateComplete = "complete"
	reportSnapshotsKind = "report_snapshots"
	reportStockSection  = "stock"
	reportFlowSection   = "flow"
)

// Report categories partition the arrears stock.
const (
	categoryCollectable = "collectable"
	categoryDisputed    = "disputed"
	categoryHeld        = "held"
	categoryWrittenOff  = "written_off"
)

// ReportView is a published age report at its cutoff.
type ReportView struct {
	Kind         string           `json:"kind"`
	Currency     string           `json:"currency"`
	Cutoff       time.Time        `json:"cutoff"`
	FlowMonth    string           `json:"flow_month"`
	AgeLimitDays int              `json:"age_limit_days,omitempty"`
	AgeBands     []ReportAgeBand  `json:"age_bands"`
	Stock        []ReportStockRow `json:"stock"`
	Flow         []ReportFlowRow  `json:"flow"`
	Total        string           `json:"total"`
}

// ReportAgeBand is one inclusive age band measured in days.
type ReportAgeBand struct {
	Code     string `json:"code"`
	FromDays int    `json:"from_days"`
	ToDays   *int   `json:"to_days,omitempty"`
}

// ReportStockRow is one category's stock for a tax type and age band.
type ReportStockRow struct {
	TaxType  string        `json:"tax_type"`
	AgeBand  string        `json:"age_band"`
	Category string        `json:"category"`
	Amount   string        `json:"amount"`
	Refund   *ReportRefund `json:"refund,omitempty"`
}

// ReportFlowRow is one category's movement in the flow month.
type ReportFlowRow struct {
	TaxType  string        `json:"tax_type"`
	AgeBand  string        `json:"age_band"`
	Category string        `json:"category"`
	Raised   string        `json:"raised"`
	Cleared  string        `json:"cleared"`
	Refund   *ReportRefund `json:"refund,omitempty"`
}

// reportRow is the stored row shape in report_snapshot.rows.
type reportRow struct {
	Section      string              `json:"section"`
	TaxType      string              `json:"tax_type"`
	AgeBand      string              `json:"age_band"`
	Category     string              `json:"category"`
	AmountMinor  int64               `json:"amount_minor,omitempty"`
	RaisedMinor  int64               `json:"raised_minor,omitempty"`
	ClearedMinor int64               `json:"cleared_minor,omitempty"`
	Refund       *ReportRefund       `json:"refund,omitempty"`
	Policy       *refundReportPolicy `json:"policy,omitempty"`
}

// ReportSnapshot is one stored report build for a report kind and cutoff.
type ReportSnapshot struct {
	Kind        string
	Cutoff      time.Time
	State       string
	PackVersion string
	Rows        []reportRow
	BuiltAt     *time.Time
}

const reportSnapshotColumns = `kind, cutoff, state, pack_version, rows, built_at`

// LoadLatestCompleteReport reads the latest complete snapshot of one report kind.
func LoadLatestCompleteReport(ctx context.Context, tx pgx.Tx, kind string) (ReportSnapshot, error) {
	row := tx.QueryRow(ctx, `SELECT `+reportSnapshotColumns+`
		FROM report_snapshot WHERE kind=$1 AND state='complete'
		ORDER BY cutoff DESC LIMIT 1`, kind)
	snap, err := scanReportSnapshot(row)
	if errors.Is(err, pgx.ErrNoRows) {
		return ReportSnapshot{}, domain.ErrNotFound
	}
	return snap, err
}

func scanReportSnapshot(row pgx.Row) (ReportSnapshot, error) {
	var snap ReportSnapshot
	var raw []byte
	err := row.Scan(&snap.Kind, &snap.Cutoff, &snap.State, &snap.PackVersion, &raw, &snap.BuiltAt)
	if err != nil {
		return ReportSnapshot{}, err
	}
	snap.Cutoff = snap.Cutoff.UTC()
	if err := json.Unmarshal(raw, &snap.Rows); err != nil {
		return ReportSnapshot{}, err
	}
	return snap, nil
}

func latestReportView(ctx context.Context, tx pgx.Tx, pack *countrypack.Pack, kind string) (ReportView, error) {
	snap, err := LoadLatestCompleteReport(ctx, tx, kind)
	if err != nil {
		return ReportView{}, err
	}
	return formatReportView(pack, snap)
}

func reportHeader(pack *countrypack.Pack, snap ReportSnapshot) (ReportView, error) {
	report := ReportView{
		Kind: snap.Kind, Currency: pack.Currency, Cutoff: snap.Cutoff,
		Stock: []ReportStockRow{}, Flow: []ReportFlowRow{},
	}
	if snap.Kind == refundKind {
		if len(snap.Rows) == 0 || snap.Rows[0].Section != refundPolicySection || snap.Rows[0].Policy == nil {
			return ReportView{}, errors.New("missing refund report policy")
		}
		policy := snap.Rows[0].Policy
		report.AgeBands, report.AgeLimitDays, report.FlowMonth = policy.Bands, policy.Limit, policy.Month
		return report, nil
	}
	day, err := pack.LocalDay(snap.Cutoff)
	if err != nil {
		return ReportView{}, err
	}
	report.FlowMonth = day[:7]
	report.AgeBands = reportAgeBands(pack.Accounting.Reports.ArrearsAgeBands)
	return report, nil
}

func formatReportView(pack *countrypack.Pack, snap ReportSnapshot) (ReportView, error) {
	report, err := reportHeader(pack, snap)
	if err != nil {
		return ReportView{}, err
	}
	total, err := packMoney(pack, 0)
	if err != nil {
		return ReportView{}, err
	}
	for _, row := range snap.Rows {
		switch row.Section {
		case reportStockSection:
			amount, err := packMoney(pack, row.AmountMinor)
			if err != nil {
				return ReportView{}, err
			}
			total, err = total.Add(amount)
			if err != nil {
				return ReportView{}, err
			}
			report.Stock = append(report.Stock, ReportStockRow{
				TaxType: row.TaxType, AgeBand: row.AgeBand, Category: row.Category, Amount: amount.String(), Refund: row.Refund,
			})
		case reportFlowSection:
			flow, err := formatFlowRow(pack, row)
			if err != nil {
				return ReportView{}, err
			}
			report.Flow = append(report.Flow, flow)
		}
	}
	report.Total = total.String()
	return report, nil
}

func formatFlowRow(pack *countrypack.Pack, row reportRow) (ReportFlowRow, error) {
	var raised, cleared string
	if err := formatLedgerAmounts(pack,
		ledgerAmount{row.RaisedMinor, &raised}, ledgerAmount{row.ClearedMinor, &cleared}); err != nil {
		return ReportFlowRow{}, err
	}
	return ReportFlowRow{
		TaxType: row.TaxType, AgeBand: row.AgeBand, Category: row.Category,
		Raised: raised, Cleared: cleared, Refund: row.Refund,
	}, nil
}

func reportAmount(pack *countrypack.Pack, minor int64) (string, error) {
	var amount string
	err := formatLedgerAmounts(pack, ledgerAmount{minor, &amount})
	return amount, err
}

func reportAgeBands(bands []countrypack.AgeBand) []ReportAgeBand {
	out := make([]ReportAgeBand, 0, len(bands))
	for _, band := range bands {
		item := ReportAgeBand{Code: band.Code, FromDays: band.FromDays}
		if band.ToDays != nil {
			to := *band.ToDays
			item.ToDays = &to
		}
		out = append(out, item)
	}
	return out
}

// mergeReportRows adds new rows to a snapshot and returns them in a stable
// order: stock then flow, tax type, band order, category order.
func mergeReportRows(existing, added []reportRow, bands []countrypack.AgeBand) []reportRow {
	merged := make(map[reportRowKey]reportRow, len(existing)+len(added))
	for _, row := range slices.Concat(existing, added) {
		key := reportRowKey{row.Section, row.TaxType, row.AgeBand, row.Category}
		base := merged[key]
		base.Section, base.TaxType, base.AgeBand, base.Category = row.Section, row.TaxType, row.AgeBand, row.Category
		base.AmountMinor += row.AmountMinor
		base.RaisedMinor += row.RaisedMinor
		base.ClearedMinor += row.ClearedMinor
		if base.AmountMinor == 0 && base.RaisedMinor == 0 && base.ClearedMinor == 0 {
			delete(merged, key)
		} else {
			merged[key] = base
		}
	}
	rows := make([]reportRow, 0, len(merged))
	for _, row := range merged {
		rows = append(rows, row)
	}
	slices.SortFunc(rows, func(a, b reportRow) int { return compareReportRows(a, b, bands) })
	return rows
}

type reportRowKey struct {
	section, taxType, ageBand, category string
}

func compareReportRows(a, b reportRow, bands []countrypack.AgeBand) int {
	if c := compareRank(reportSectionRank(a.Section), reportSectionRank(b.Section)); c != 0 {
		return c
	}
	if c := strings.Compare(a.TaxType, b.TaxType); c != 0 {
		return c
	}
	if c := compareRank(ageBandIndex(a.AgeBand, bands), ageBandIndex(b.AgeBand, bands)); c != 0 {
		return c
	}
	return compareRank(categoryRank(a.Category), categoryRank(b.Category))
}

func compareRank(a, b int) int {
	switch {
	case a < b:
		return -1
	case a > b:
		return 1
	default:
		return 0
	}
}

func reportSectionRank(section string) int {
	if section == reportStockSection {
		return 0
	}
	return 1
}

func ageBandIndex(code string, bands []countrypack.AgeBand) int {
	for i, band := range bands {
		if band.Code == code {
			return i
		}
	}
	return len(bands)
}

func categoryRank(category string) int {
	switch category {
	case categoryCollectable:
		return 0
	case categoryDisputed:
		return 1
	case categoryHeld:
		return 2
	case categoryWrittenOff:
		return 3
	default:
		return 4
	}
}
