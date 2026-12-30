package payments_test

import (
	"context"
	"encoding/json"
	"errors"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/mtjikuzu/civiclevy/internal/domain"
	"github.com/mtjikuzu/civiclevy/internal/payments"
)

const (
	arrearsReportPeriod  = "2026-01"
	arrearsReportTotal   = "150000.00"
	arrearsReportRevenue = "1000000.00"
	arrearsReportOldBand = "over-365"
)

type reportArrearsRow struct {
	Period                string `json:"period"`
	PeriodState           string `json:"period_state"`
	Arrears               string `json:"arrears"`
	Revenue               string `json:"revenue"`
	ArrearsToRevenueRatio string `json:"arrears_to_revenue_ratio"`
	ArrearsOver12Months   string `json:"arrears_over_12_months"`
	PlansOpened           int    `json:"plans_opened"`
	PlansCompleted        int    `json:"plans_completed"`
	PlansDefaulted        int    `json:"plans_defaulted"`
	PlansTerminated       int    `json:"plans_terminated"`
	CompletionRate        string `json:"completion_rate"`
	DefaultRate           string `json:"default_rate"`
}

type reportLedgerStub struct {
	payments.LedgerFacts
	report payments.ArrearsReport
	err    error
}

func (s reportLedgerStub) ArrearsReport(context.Context) (payments.ArrearsReport, error) {
	return s.report, s.err
}

func reportArrearsLedger() reportLedgerStub {
	return reportLedgerStub{report: payments.ArrearsReport{
		Currency: "example", Period: arrearsReportPeriod, PeriodState: "closed",
		Total: arrearsReportTotal,
		AgeBands: []payments.ArrearsAgeBand{
			{Code: "0-365", FromDays: 0},
			{Code: arrearsReportOldBand, FromDays: 366},
		},
		Stock: []payments.ArrearsStockRow{
			{TaxType: "vat", AgeBand: "0-365", Category: "collectable", Amount: "100000.00"},
			{TaxType: "vat", AgeBand: arrearsReportOldBand, Category: "collectable", Amount: "40000.00"},
			{TaxType: "vat", AgeBand: arrearsReportOldBand, Category: "disputed", Amount: "10000.00"},
		},
		RevenueByTreasuryCode: map[string]string{"11": arrearsReportRevenue},
	}}
}

func insertReportPlan(t *testing.T, f reportFixture, reference, state string,
	created, updated time.Time, accelerated *int64,
) {
	t.Helper()
	references := []string{}
	if state == payments.PlanStateCompleted || state == payments.PlanStateTerminated {
		references = []string{"LIA-" + reference}
	}
	_, err := f.store.Exec(t.Context(), `INSERT INTO payments.plan (`+
		`reference, account_reference, registration_reference, taxpayer_reference, tax_type, `+
		`currency, fractional_digits, track, term_months, method, arrears_minor, down_payment_minor, `+
		`not_yet_due_minor, accepted_terms, terms_sha256, state, maker, approved_by_system, `+
		`decided_by, rejection_reason, refusal_reason, instalment_liability_references, approval_id, `+
		`pack_version, revision, created_at, updated_at, acceptance_evidence_sha256, `+
		`accelerated_amount_minor) VALUES (`+
		`$1,$2,$3,$4,'vat',$5,$6,'standard',1,'annuity',100000,0,0,true,$7,$8,'maker-1',false,`+
		`'','',NULL,$9,0,$10,1,$11,$12,'',$13)`,
		reference, "ACC-"+reference, "REG-"+reference, "TP-"+reference,
		f.pack.Currency, f.pack.FractionalDigits, strings.Repeat("a", 64), state,
		references, f.pack.Edition, created, updated, accelerated)
	if err != nil {
		t.Fatalf("insert plan %s: %v", reference, err)
	}
}

func seedReportPlans(t *testing.T, f reportFixture) {
	t.Helper()
	inPeriod := time.Date(2026, 1, 15, 12, 0, 0, 0, time.UTC)
	for i := 0; i < 15; i++ {
		ref := "plan-done-" + strconv.Itoa(i)
		insertReportPlan(t, f, ref, payments.PlanStateCompleted, inPeriod, inPeriod, nil)
	}
	accelerated := int64(5000)
	for i := 0; i < 5; i++ {
		ref := "plan-default-" + strconv.Itoa(i)
		insertReportPlan(t, f, ref, payments.PlanStateTerminated, inPeriod, inPeriod, &accelerated)
	}
	insertReportPlan(t, f, "plan-open", payments.PlanStateDraft, inPeriod, inPeriod, nil)
	insertReportPlan(t, f, "plan-late", payments.PlanStateCompleted, inPeriod,
		time.Date(2026, 2, 3, 12, 0, 0, 0, time.UTC), nil)
	prior := time.Date(2025, 12, 15, 12, 0, 0, 0, time.UTC)
	insertReportPlan(t, f, "plan-prior", payments.PlanStateCompleted, prior, prior, nil)
}

func decodeArrearsReportRows(t *testing.T, raw string) []reportArrearsRow {
	t.Helper()
	var rows []reportArrearsRow
	if err := json.Unmarshal([]byte(raw), &rows); err != nil {
		t.Fatalf("decode arrears report rows %s: %v", raw, err)
	}
	return rows
}

func TestReportBuildArrearsAndPlansFiguresAndRates(t *testing.T) {
	t.Parallel()
	at := time.Date(2026, 2, 1, 12, 0, 0, 0, time.UTC)
	f := newReportFixture(t, at)
	seedReportPlans(t, f)
	ledger := reportArrearsLedger()
	job := payments.ReportBuild{Store: f.store, Pack: f.pack, Clock: f.clock, Ledger: ledger}
	if err := job.Build(t.Context(), reportDayOne); err != nil {
		t.Fatal(err)
	}
	row := readReportRow(t, f, payments.ReportKindArrearsAndPlans, reportDayOne)
	rows := decodeArrearsReportRows(t, row.rows)
	if len(rows) != 1 {
		t.Fatalf("arrears report rows = %+v", rows)
	}
	got := rows[0]
	want := reportArrearsRow{
		Period: arrearsReportPeriod, PeriodState: "closed",
		Arrears: ledger.report.Total, Revenue: arrearsReportRevenue,
		ArrearsToRevenueRatio: "0.15", ArrearsOver12Months: "50000.00",
		PlansOpened: 22, PlansCompleted: 15, PlansDefaulted: 5, PlansTerminated: 5,
		CompletionRate: "0.75", DefaultRate: "0.25",
	}
	if got != want {
		t.Fatalf("arrears report row = %+v, want %+v", got, want)
	}
}

func TestReportBuildArrearsAndPlansWithoutReport(t *testing.T) {
	t.Parallel()
	at := time.Date(2026, 2, 1, 12, 0, 0, 0, time.UTC)
	f := newReportFixture(t, at)
	assertEmptyArrearsReport(t, f, reportDayOne, nil)
	assertEmptyArrearsReport(t, f, reportDayTwo, reportLedgerStub{err: domain.ErrNotFound})
}

func assertEmptyArrearsReport(t *testing.T, f reportFixture, day string, ledger payments.LedgerFacts) {
	t.Helper()
	job := payments.ReportBuild{Store: f.store, Pack: f.pack, Clock: f.clock, Ledger: ledger}
	if err := job.Build(t.Context(), day); err != nil {
		t.Fatal(err)
	}
	row := readReportRow(t, f, payments.ReportKindArrearsAndPlans, day)
	if row.rows != "[]" {
		t.Fatalf("empty arrears report rows = %s", row.rows)
	}
}

func TestReportBuildArrearsAndPlansRejectsLedgerFailure(t *testing.T) {
	t.Parallel()
	at := time.Date(2026, 2, 1, 12, 0, 0, 0, time.UTC)
	f := newReportFixture(t, at)
	ledgerErr := errors.New("ledger unavailable")
	job := payments.ReportBuild{Store: f.store, Pack: f.pack, Clock: f.clock,
		Ledger: reportLedgerStub{err: ledgerErr}}
	if err := job.Build(t.Context(), reportDayOne); !errors.Is(err, ledgerErr) {
		t.Fatalf("Build error = %v", err)
	}
}

func TestReportBuildArrearsAndPlansRejectsInvalidPeriod(t *testing.T) {
	t.Parallel()
	at := time.Date(2026, 2, 1, 12, 0, 0, 0, time.UTC)
	f := newReportFixture(t, at)
	badPeriod := reportArrearsLedger()
	badPeriod.report.Period = "bad"
	job := payments.ReportBuild{Store: f.store, Pack: f.pack, Clock: f.clock, Ledger: badPeriod}
	if err := job.Build(t.Context(), reportDayOne); err == nil {
		t.Fatal("Build accepted an invalid report period")
	}
}

func TestReportBuildArrearsAndPlansRejectsMalformedReport(t *testing.T) {
	t.Parallel()
	at := time.Date(2026, 2, 1, 12, 0, 0, 0, time.UTC)
	f := newReportFixture(t, at)
	badTotal := reportArrearsLedger()
	badTotal.report.Total = "bad"
	job := payments.ReportBuild{Store: f.store, Pack: f.pack, Clock: f.clock, Ledger: badTotal}
	if err := job.Build(t.Context(), reportDayOne); err == nil {
		t.Fatal("Build accepted a malformed arrears report")
	}
}
