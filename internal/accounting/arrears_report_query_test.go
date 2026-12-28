package accounting

import (
	"context"
	"encoding/json"
	"errors"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/clock"
	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/domain"
	"github.com/mtjikuzu/civiclevy/internal/testpack"
)

func queryMoney(t *testing.T, pack *countrypack.Pack, raw string) domain.Money {
	t.Helper()
	amount, err := pack.Money(raw)
	if err != nil {
		t.Fatal(err)
	}
	return amount
}

func TestArrearsReportQueryReturnsLatestReportAndPeriodRevenue(t *testing.T) {
	t.Parallel()
	f := newPostingFixture(t)
	f.amount = queryMoney(t, f.pack, "150000.00")
	ctx := t.Context()
	if _, err := f.post(ctx, f.entry("first")); err != nil {
		t.Fatal(err)
	}
	_, httpReport := buildReportAtMonthEnd(t, f, "")
	q := ArrearsReportQuery{Store: f.store, Pack: f.pack}
	assertOpenArrearsReport(t, q, httpReport)
	markPeriodClosed(t, f, httpReport.FlowMonth)
	assertClosedArrearsReport(t, q, httpReport, nil)
	insertPeriodClosedEvent(t, f, httpReport.FlowMonth, map[string]TreasuryTotal{
		"11":   {Debit: "0.00", Credit: "1000000.00"},
		"6202": {Debit: "850000.00", Credit: "0.00"},
	})
	assertClosedArrearsReport(t, q, httpReport, map[string]string{"11": "1000000.00"})
}

func assertOpenArrearsReport(t *testing.T, q ArrearsReportQuery, httpReport ReportView) {
	t.Helper()
	got, err := q.ArrearsReport(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	body, err := json.Marshal(got)
	if err != nil {
		t.Fatal(err)
	}
	if got.Total != "150000.00" || !reflect.DeepEqual(got.ReportView, httpReport) ||
		got.Period != httpReport.FlowMonth || got.PeriodState != periodOpenState ||
		got.RevenueByTreasuryCode != nil || strings.Contains(string(body), "revenue_by_treasury_code") ||
		!strings.Contains(string(body), `"period_state":"period_open"`) {
		t.Fatalf("open answer = %s, HTTP report = %+v", body, httpReport)
	}
}

func assertClosedArrearsReport(t *testing.T, q ArrearsReportQuery, httpReport ReportView,
	wantRevenue map[string]string,
) {
	t.Helper()
	got, err := q.ArrearsReport(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if got.Total != "150000.00" || !reflect.DeepEqual(got.ReportView, httpReport) ||
		got.PeriodState != closedPeriodState || !reflect.DeepEqual(got.RevenueByTreasuryCode, wantRevenue) {
		t.Fatalf("closed answer = %+v, want revenue %v", got, wantRevenue)
	}
}

func markPeriodClosed(t *testing.T, f postingFixture, period string) {
	t.Helper()
	err := f.store.WithTx(t.Context(), func(ctx context.Context, tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `UPDATE accounting_period SET state='closed', revision=revision+1 WHERE period=$1`, period)
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
}

func insertPeriodClosedEvent(t *testing.T, f postingFixture, period string, totals map[string]TreasuryTotal) {
	t.Helper()
	data, err := json.Marshal(map[string]any{
		"schema_id": "PeriodClosed", "schema_version": 1, "period": period,
		"seal_sha256": strings.Repeat("0", 64), "currency": f.pack.Currency,
		"totals_by_treasury_code": totals,
	})
	if err != nil {
		t.Fatal(err)
	}
	err = f.store.WithTx(t.Context(), func(ctx context.Context, tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `INSERT INTO accounting.outbox
			(event_id,specversion,event_type,source,subject,revision,sequence,event_time,data,envelope)
			VALUES ($1,'1.0',$2,$3,$4,1,nextval('outbox_sequence_seq'),$5,$6::jsonb,$6::jsonb)`,
			"period-closed:"+period, periodClosedEventType, accountingSource, period, f.clock.Now(), data)
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
}

func TestArrearsReportQueryHandlesMissingSnapshotAndHelpers(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	if _, err := (ArrearsReportQuery{}).ArrearsReport(ctx); !errors.Is(err, ErrBalanceUnavailable) {
		t.Fatalf("empty query error = %v", err)
	}
	if _, err := (ArrearsReportQuery{Store: &Store{}}).ArrearsReport(ctx); !errors.Is(err, ErrBalanceUnavailable) {
		t.Fatalf("missing pack error = %v", err)
	}
	f := newPostingFixture(t)
	q := ArrearsReportQuery{Store: f.store, Pack: f.pack}
	if _, err := q.ArrearsReport(ctx); !errors.Is(err, domain.ErrNotFound) {
		t.Fatalf("missing snapshot error = %v", err)
	}
	pack, err := testpack.Default(clock.NewFixedClock(time.Date(2026, 12, 15, 12, 0, 0, 0, time.UTC)))
	if err != nil {
		t.Fatal(err)
	}
	got, err := revenueByTreasuryCode(pack, map[string]TreasuryTotal{
		"11":   {Debit: "0.00", Credit: "1000000.00"},
		"1411": {Debit: "50.00", Credit: "100.00"},
		"6202": {Debit: "850000.00", Credit: "0.00"},
	})
	want := map[string]string{"11": "1000000.00", "1411": "50.00"}
	if err != nil || !reflect.DeepEqual(got, want) {
		t.Fatalf("revenue by treasury code = %v, %v, want %v", got, err, want)
	}
	for _, bad := range []TreasuryTotal{{Debit: "0.00", Credit: "bad"}, {Debit: "bad", Credit: "0.00"}} {
		if _, err := revenueByTreasuryCode(pack, map[string]TreasuryTotal{"11": bad}); err == nil {
			t.Fatalf("malformed close totals %+v accepted", bad)
		}
	}
	if _, err := parseClosedPeriodTotals([]byte("[]")); err == nil {
		t.Fatal("malformed close payload accepted")
	}
	parsed, err := parseClosedPeriodTotals([]byte(`{"totals_by_treasury_code":{"11":{"debit":"0.00","credit":"1.00"}}}`))
	if err != nil || parsed["11"].Credit != "1.00" {
		t.Fatalf("parsed close payload = %+v, %v", parsed, err)
	}
}
