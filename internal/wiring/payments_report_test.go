package wiring

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/mtjikuzu/civiclevy/internal/payments"
	"github.com/mtjikuzu/civiclevy/internal/store"
)

const (
	wiringReportDay    = "2026-04-01"
	wiringReportPeriod = "2026-03"
)

type wiringReportArrearsRow struct {
	Arrears               string `json:"arrears"`
	Revenue               string `json:"revenue"`
	ArrearsToRevenueRatio string `json:"arrears_to_revenue_ratio"`
	ArrearsOver12Months   string `json:"arrears_over_12_months"`
}

func TestPaymentReportBuildMatchesLedgerArrearsSnapshot(t *testing.T) {
	t.Parallel()
	c, pack := wiringPack(t)
	ctx := t.Context()
	base, _, _, ledger := openAccountingModuleStores(t)
	paymentsStore, err := OpenPaymentsStore(ctx, base)
	if err != nil {
		t.Fatalf("open Payments store: %v", err)
	}
	t.Cleanup(paymentsStore.Close)
	if err := paymentsStore.ApplyRuntimeGrants(ctx); err != nil {
		t.Fatalf("apply Payments grants: %v", err)
	}
	seedLedgerArrearsSnapshot(t, ledger, pack.Edition, pack.Currency)
	build := payments.ReportBuild{
		Store: paymentsStore, Pack: pack, Clock: c,
		Ledger: NewLedgerFacts(ledger, pack),
	}
	if err := build.Build(ctx, wiringReportDay); err != nil {
		t.Fatalf("build report: %v", err)
	}
	row := readWiringReportRow(t, paymentsStore)
	want := wiringReportArrearsRow{
		Arrears: "140000.00", Revenue: "1000000.00",
		ArrearsToRevenueRatio: "0.14", ArrearsOver12Months: "40000.00",
	}
	if row != want {
		t.Fatalf("arrears report row = %+v, want %+v", row, want)
	}
}

func seedLedgerArrearsSnapshot(t *testing.T, ledger *store.Store, edition, currency string) {
	t.Helper()
	ctx := t.Context()
	cutoff := time.Date(2026, 3, 31, 12, 0, 0, 0, time.UTC)
	rows := `[{"section":"stock","tax_type":"vat","age_band":"0-30","category":"collectable","amount_minor":10000000},` +
		`{"section":"stock","tax_type":"vat","age_band":"over-365","category":"collectable","amount_minor":4000000}]`
	if _, err := ledger.Exec(ctx, `INSERT INTO report_snapshot
		(kind, cutoff, state, pack_version, rows, built_at)
		VALUES ('arrears', $1, 'complete', $2, $3::jsonb, $4)`,
		cutoff, edition, rows, cutoff.Add(time.Minute)); err != nil {
		t.Fatal(err)
	}
	if _, err := ledger.Exec(ctx, `INSERT INTO accounting_period(period, fiscal_year) VALUES ($1, 2026)`,
		wiringReportPeriod); err != nil {
		t.Fatal(err)
	}
	if _, err := ledger.Exec(ctx, `UPDATE accounting_period SET state='closed', revision=revision+1 WHERE period=$1`,
		wiringReportPeriod); err != nil {
		t.Fatal(err)
	}
	event := `{"schema_id":"PeriodClosed","schema_version":1,"period":"` + wiringReportPeriod + `",
		"seal_sha256":"` + strings.Repeat("0", 64) + `","currency":"` + currency + `",
		"totals_by_treasury_code":{"11":{"debit":"0.00","credit":"1000000.00"}}}`
	if _, err := ledger.Exec(ctx, `INSERT INTO accounting.outbox
		(event_id, specversion, event_type, source, subject, revision, sequence, event_time, data, envelope)
		VALUES ($1, '1.0', 'io.civiclevy.accounting.period_closed',
			'urn:civiclevy:accounting', $2, 1, nextval('outbox_sequence_seq'), $3, $4::jsonb, $4::jsonb)`,
		"period-closed:"+wiringReportPeriod, wiringReportPeriod, cutoff, event); err != nil {
		t.Fatal(err)
	}
}

func readWiringReportRow(t *testing.T, st *store.Store) wiringReportArrearsRow {
	t.Helper()
	var raw string
	err := st.QueryRow(t.Context(), `SELECT rows::text FROM payments.report_snapshot
		WHERE kind=$1 AND day=$2::date AND state='complete'`,
		payments.ReportKindArrearsAndPlans, wiringReportDay).Scan(&raw)
	if err != nil {
		t.Fatalf("read report snapshot: %v", err)
	}
	var rows []wiringReportArrearsRow
	if err := json.Unmarshal([]byte(raw), &rows); err != nil || len(rows) != 1 {
		t.Fatalf("decode report rows %s: %v", raw, err)
	}
	return rows[0]
}
