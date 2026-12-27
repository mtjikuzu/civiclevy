package accounting

import (
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/mtjikuzu/civiclevy/internal/accounting/acctest"
	"github.com/mtjikuzu/civiclevy/internal/audit"
	"github.com/mtjikuzu/civiclevy/internal/clock"
)

const (
	yearPath             = "/api/v1/fiscal-years/2026"
	yearCloses           = yearPath + "/closes"
	startYearClose       = `{"stage":"pre_close"}`
	acceptPreClose       = `{"stage":"adjusting","revision":1}`
	acceptAdjustments    = `{"stage":"adjusted","revision":2}`
	yearRevisionConflict = "revision_conflict"
	closeUnavailable     = "year_close_not_open"
)

func TestFiscalYearCloseGuards(t *testing.T) {
	t.Parallel()
	f, p, route := adjustmentSetup(t)
	maker := checker(closeMaker, supervisorRole)
	f.call(t, maker, yearCloses, startYearClose, 409, "year_not_ended")
	payload := acctest.New(t).OfficerRequest("LIAB-42", 200)
	payload["year_end_adjustment"] = "AR-1"
	f.call(t, f.maker, route, adjustmentJSON(t, payload), 409, closeUnavailable)
	f.service.clock = clock.NewFixedClock(time.Date(2026, 3, 31, 22, 0, 0, 0, time.UTC))
	f.call(t, maker, yearCloses, startYearClose, 409, "periods_not_closed")
	f.call(t, maker, yearCloses, `{"stage":"adjusting"}`, 422, "invalid")
	f.call(t, maker, yearCloses, `{"stage":"pre_close","revision":1}`, 409, yearRevisionConflict)
	f.call(t, maker, "/api/v1/fiscal-years/xyz/closes", startYearClose, 404, "")
	seedFiscalYear(t, p)
	f.call(t, f.maker, yearCloses, startYearClose, 403, "role_missing")
	f.call(t, maker, yearCloses, "bad", 400, "")
	f.call(t, maker, yearCloses, "{}", 422, "invalid")
	f.call(t, maker, yearCloses, acceptPreClose, 409, closeUnavailable)
	problem := f.call(t, maker, yearCloses, startYearClose, 409, "periods_not_closed")
	if !strings.Contains(problem, "2025-10") {
		t.Fatal(problem)
	}
}

func seedFiscalYear(t *testing.T, p postingFixture) {
	t.Helper()
	p.balanceFixtureSQL(t, `INSERT INTO accounting.accounting_period(period,fiscal_year,state)
		SELECT to_char(d,'YYYY-MM'),2026,CASE WHEN extract(month from d) IN (10,3) THEN 'open' ELSE 'closed' END
		FROM generate_series(date '2025-04-01',date '2026-03-01',interval '1 month') d`)
}

type yearRead struct {
	Reference string       `json:"request_reference"`
	Stage     string       `json:"stage"`
	Pre       TrialBalance `json:"pre_close_trial_balance"`
	Adjusted  TrialBalance `json:"adjusted_trial_balance"`
	Hash      string       `json:"pre_close_sha256"`
	FinalHash string       `json:"adjusted_sha256"`
}

func TestFiscalYearCloseFixesBothBalancesAndRoutesOnlyMarkedJournals(t *testing.T) {
	t.Parallel()
	f, p, route := adjustmentSetup(t)
	seedFiscalYear(t, p)
	p.balanceFixtureSQL(t, `UPDATE accounting.accounting_period SET state='closed' WHERE period='2025-10'`)
	p.clock = clock.NewFixedClock(time.Date(2026, 3, 30, 12, 0, 0, 0, time.UTC))
	if _, err := p.post(t.Context(), p.entry("original")); err != nil {
		t.Fatal(err)
	}
	p.clock = clock.NewFixedClock(time.Date(2026, 4, 20, 12, 0, 0, 0, time.UTC))
	f.service.clock = p.clock
	h := NewPeriodHandler(p.store, p.pack, audit.NewWriter(p.clock))
	getLedgerResource(t, h, f.maker, yearPath, 404, nil)
	maker := checker(closeMaker, supervisorRole)
	f.call(t, maker, yearCloses, startYearClose, 409, "totals_not_current")
	extendTrialTotals(t, p)
	p.balanceFixtureSQL(t, `UPDATE accounting.period_total SET debit_minor=1 WHERE ledger_account='1100'`)
	f.call(t, maker, yearCloses, startYearClose, 409, "trial_balance_unbalanced")
	p.balanceFixtureSQL(t, `UPDATE accounting.period_total SET debit_minor=1234 WHERE ledger_account='1100'`)
	f.key = "start-year"
	body := f.call(t, maker, yearCloses, startYearClose, 200, "")
	if replay := f.call(t, maker, yearCloses, startYearClose, 200, ""); replay != body {
		t.Fatal(replay)
	}
	f.key = ""
	var before yearRead
	getLedgerResource(t, h, f.maker, yearPath, 200, &before)
	if before.Reference == "" || before.Stage != "pre_close" || before.Pre.TotalDebit != "12.34" || before.Hash != trialDigest(t, before.Pre) {
		t.Fatal(before)
	}
	f.call(t, maker, yearCloses, startYearClose, 409, yearRevisionConflict)
	f.call(t, maker, yearCloses, acceptAdjustments, 409, yearRevisionConflict)
	f.call(t, checker("another", supervisorRole), yearCloses, acceptPreClose, 404, "")
	f.call(t, maker, yearCloses, `{"stage":"adjusted","revision":1}`, 409, "invalid_state")
	f.call(t, f.maker, yearCloses, acceptPreClose, 403, "role_missing")
	f.call(t, maker, yearCloses, acceptPreClose, 200, "")
	pending := postYearEndJournals(t, f, p, route, before.Reference)
	f.call(t, maker, yearCloses, acceptAdjustments, 409, "totals_not_current")
	extendTrialTotals(t, p)
	f.call(t, maker, yearCloses, acceptAdjustments, 200, "")
	f.call(t, maker, pending+decisionPath, approveTwo, 409, closeUnavailable)
	var after yearRead
	getLedgerResource(t, h, f.maker, yearPath, 200, &after)
	if after.Stage != "adjusted" || after.Pre.TotalDebit != "12.34" || after.Hash != before.Hash || after.FinalHash == after.Hash || after.FinalHash != trialDigest(t, after.Adjusted) {
		t.Fatal(after)
	}
	checkAdjustedLines(t, after.Adjusted)
	f.call(t, checker(lastSigner, chiefRole), RequestsPath+before.Reference+decisionPath, approveTwo, 409, "previous_period_open")
	f.maker = maker
	f.assertRequest(t, maker, RequestsPath+before.Reference, pendingState, 2, "0.00")
}

func postYearEndJournals(t *testing.T, f requestFixture, p postingFixture, route, ref string) string {
	t.Helper()
	payload := acctest.New(t).OfficerRequest("LIAB-42", 200)
	payload["year_end_adjustment"] = ref
	voucher := `{"year_end_adjustment":"` + ref + `",` + receiptDraft[1:]
	for _, draft := range []Request{adjustmentDraft(t, f, route, payload), voucherDraft(t, f, voucher)} {
		path := RequestsPath + draft.Reference
		f.call(t, f.maker, path+submitPath, revOne, 200, "")
		f.call(t, checker(firstSigner, supervisorRole), path+decisionPath, approveTwo, 200, "")
	}
	if _, err := p.post(t.Context(), p.payment()); err != nil {
		t.Fatal(err)
	}
	var ok bool
	err := p.store.QueryRow(t.Context(), `SELECT count(*)=3 AND bool_and(
		j.recorded_at=$1 AND j.posting_period=CASE WHEN e.kind='payment' THEN '2026-04' ELSE '2026-03' END
		AND p.state='open') FROM ledger_journal j JOIN ledger_entry e ON e.journal_id=j.id
		JOIN accounting_period p ON p.period=j.posting_period WHERE e.kind IN ('adjustment','ledger_voucher','payment')`, p.clock.Now()).Scan(&ok)
	if err != nil || !ok {
		t.Fatalf("recording instant and posting periods = %v, %v", ok, err)
	}
	pending := RequestsPath + voucherDraft(t, f, voucher).Reference
	f.call(t, f.maker, pending+submitPath, revOne, 200, "")
	return pending
}

func trialDigest(t *testing.T, report TrialBalance) string {
	t.Helper()
	raw, err := json.Marshal(report)
	if err != nil {
		t.Fatal(err)
	}
	return fmt.Sprintf("%x", sha256.Sum256(raw))
}

func checkAdjustedLines(t *testing.T, balance TrialBalance) {
	t.Helper()
	if balance.TotalDebit != "19.34" || balance.TotalCredit != "19.34" {
		t.Fatal(balance)
	}
	expected := map[string][2]string{
		"1100": {"14.34", "0.00"}, "4100": {"0.00", "17.34"},
		"1010": {"4.00", "0.00"}, "1030": {"1.00", "0.00"}, "5100": {"0.00", "2.00"},
	}
	for _, a := range balance.Accounts {
		if a.Debit == "0.00" && a.Credit == "0.00" {
			continue
		}
		if [2]string{a.Debit, a.Credit} != expected[a.Code] {
			t.Fatal(a)
		}
		delete(expected, a.Code)
	}
	if len(expected) != 0 {
		t.Fatal(expected)
	}
}

func TestFiscalYearRoutesWithoutStore(t *testing.T) {
	t.Parallel()
	fx := acctest.New(t)
	f := requestFixture{service: NewRequests(nil, fx.Pack, fx.Clock)}
	var err error
	f.handler, err = f.service.OfficerHandler()
	if err != nil {
		t.Fatal(err)
	}
	f.call(t, checker(closeMaker, supervisorRole), yearCloses, startYearClose, 503, "")
	delete(fx.Pack.Accounting.Approvals, yearCloseKind)
	if _, err := NewRequests(nil, fx.Pack, fx.Clock).OfficerHandler(); err == nil {
		t.Fatal("registered a year close without its approval policy")
	}
	getLedgerResource(t, NewPeriodHandler(nil, fx.Pack, nil), accountOfficer(), yearPath, 503, nil)
}

func TestCalendarYearEndsInDecember(t *testing.T) {
	t.Parallel()
	if got := fiscalLastMonth(2026, time.January); got != "2026-12" {
		t.Fatal(got)
	}
}
