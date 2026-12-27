package accounting

import (
	"context"
	"encoding/json"
	"math"
	"net/http"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/accounting/acctest"
	"github.com/mtjikuzu/civiclevy/internal/clock"
	"github.com/mtjikuzu/civiclevy/internal/paymentcontract"
)

// JL18 and JL29. Freeze the cutoff before settlement, then build after the
// disbursement has already changed the live payable.
func TestRefundReportAgesOpenPayablesAndMovesSettlementToFlow(t *testing.T) {
	t.Parallel()
	f, p := creditReallocationSetup(t)
	p.post(t, p.Handoff(refundGrant, -20000_00))
	var replies refundReplies
	s := replies.receiver(f.service)
	ctx := t.Context()
	in := reserveForSetOff(t, p, s)
	raised := time.Date(2026, 2, 24, 12, 0, 0, 0, time.UTC)
	s.Clock = clock.NewFixedClock(raised)
	if _, err := s.Approve(ctx, p.service, approvalEvent, in); err != nil {
		t.Fatal(err)
	}
	cutoff := raised.AddDate(0, 0, 35)
	fixture := postingFixture{store: p.store, pack: p.Pack, clock: clock.NewFixedClock(cutoff)}
	credit := func(event string, days int) {
		t.Helper()
		s.Clock = clock.NewFixedClock(raised.AddDate(0, 0, 30+days))
		err := s.CreditInterest(ctx, p.service, event, s.Clock.Now(),
			&paymentcontract.RefundInterestDue{Refund: in.Refund, DaysOfDelay: days})
		if err != nil {
			t.Fatal(err)
		}
	}
	credit("first", 2)
	credit("remainder", 5)
	// These later credits must not leak back into the day-30 report.
	boundary := buildRefundReport(t, fixture, raised.AddDate(0, 0, 30))
	assertRefundAtLimit(t, boundary)
	extendTrialTotals(t, fixture)
	trial := trialRead(t, fixture, "2026-03")
	requireSnapshotRun(t, jobWorker(t, p.store, cutoff), fixture, "2026-03-30")
	s.Clock = clock.NewFixedClock(cutoff.Add(time.Hour))
	s.PublishSettled = func(context.Context, pgx.Tx, string, time.Time, RefundJournal) error { return nil }
	paid := &paymentcontract.RefundDisbursed{RefundAmount: *in, BankAccount: "refunds"}
	paid.Amount = "20027.40"
	if err := s.Disburse(ctx, p.service, "paid", paid); err != nil {
		t.Fatal(err)
	}

	open := buildRefundReport(t, fixture, s.Clock.Now())
	assertRefundStock(t, open, trial, cutoff)
	settled := buildRefundReport(t, fixture, cutoff.AddDate(0, 0, 1))
	if settled.Total != "0.00" || len(settled.Stock) != 0 || settled.FlowMonth != "2026-03" || len(settled.Flow) != 1 {
		t.Fatalf("settlement at month end = %+v", settled)
	}
	flow := settled.Flow[0]
	if flow.Category != "settled" || flow.Cleared != paid.Amount || flow.Raised != "27.40" ||
		flow.Refund == nil || *flow.Refund != *open.Stock[0].Refund {
		t.Fatalf("settled flow = %+v, refund %+v", flow, flow.Refund)
	}
}

func buildRefundReport(t *testing.T, f postingFixture, at time.Time) ReportView {
	t.Helper()
	c := clock.NewFixedClock(at)
	job := ReportSnapshots{Store: f.store, Pack: f.pack, Clock: c}
	if err := job.RunDaily(t.Context(), ""); err != nil {
		t.Fatal(err)
	}
	h := NewReportHandler(f.store, f.pack, c)
	body := reportRequest(t, h, http.MethodGet, "refund", officer, http.StatusOK)
	var report ReportView
	if err := json.Unmarshal([]byte(body), &report); err != nil {
		t.Fatal(err)
	}
	return report
}

func assertRefundAtLimit(t *testing.T, report ReportView) {
	t.Helper()
	if report.Total != refundTotal || len(report.Stock) != 1 || len(report.Flow) != 0 {
		t.Fatalf("refund at the limit = %+v", report)
	}
	row := report.Stock[0]
	want := ReportRefund{Reference: refundReference, AgeDays: 30, DelayInterest: "0.00"}
	if row.AgeBand != "0-30" || row.Refund == nil || *row.Refund != want {
		t.Fatalf("day 30 stock = %+v, refund %+v", row, row.Refund)
	}
}

func assertRefundStock(t *testing.T, report ReportView, trial TrialBalance, cutoff time.Time) {
	t.Helper()
	if report.Kind != "refund" || !report.Cutoff.Equal(cutoff) || report.AgeLimitDays != 30 ||
		len(report.Stock) != 1 || len(report.AgeBands) != 2 {
		t.Fatalf("refund report = %+v", report)
	}
	row := report.Stock[0]
	want := ReportRefund{Reference: refundReference, AgeDays: 35, BeyondLimit: true, DelayInterest: "27.40"}
	if row.AgeBand != "over-30" || row.Category != "open" || row.TaxType != "vat" ||
		row.Amount != "20027.40" || row.Refund == nil || *row.Refund != want {
		t.Fatalf("open payable = %+v, refund %+v", row, row.Refund)
	}
	for _, leaf := range trial.Accounts {
		if leaf.Code == "2300" && trial.TotalsCurrent && leaf.Balance == report.Total && report.Total == row.Amount {
			return
		}
	}
	t.Fatalf("open total %s differs from the trial balance at %v", report.Total, cutoff)
}

func TestRefundReportRejectsMissingPolicyAndOverflow(t *testing.T) {
	t.Parallel()
	pack := acctest.New(t).Pack
	snap := reportSnapshotRecord{Kind: refundKind}
	if _, err := formatReportView(pack, snap); err == nil {
		t.Fatal("refund report without its age policy was accepted")
	}
	snap.Rows = []reportRow{
		{Section: refundPolicySection, Policy: &refundReportPolicy{Limit: 30, Month: "2026-02"}},
		{Section: reportStockSection, AmountMinor: math.MaxInt64},
		{Section: reportStockSection, AmountMinor: 1},
	}
	if _, err := formatReportView(pack, snap); err == nil {
		t.Fatal("refund report total wrapped around")
	}
}
