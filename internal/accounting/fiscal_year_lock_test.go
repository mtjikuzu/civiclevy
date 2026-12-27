package accounting

import (
	"encoding/json"
	"errors"
	"os"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgconn"

	"github.com/mtjikuzu/civiclevy/internal/audit"
	"github.com/mtjikuzu/civiclevy/internal/clock"
	"github.com/mtjikuzu/civiclevy/internal/domain"
)

const (
	lastMonth     = "2026-03"
	notReversible = "kind_not_reversible"
)

// JL49. Use two months so closing just the final month's activity cannot pass.
func TestFiscalYearClosingJournalAndLock(t *testing.T) {
	t.Parallel()
	f, p := officerPostingSetup(t)
	maker, chief := checker(closeMaker, supervisorRole), checker(lastSigner, chiefRole)
	prior, err := p.post(t.Context(), p.entry("prior"))
	if err != nil {
		t.Fatal(err)
	}
	extendTrialTotals(t, p)
	p.clock = clock.NewFixedClock(time.Date(2026, 3, 15, 12, 0, 0, 0, time.UTC))
	f.service.clock = p.clock
	for _, bank := range p.pack.Accounting.BankAccounts {
		addBankReconciliationRequest(t, f, bank.Code, "2026-02-01", "2026-03-31", completedState)
	}
	monthly := f
	monthly.maker = maker
	path := submitClose(t, monthly, febClose, revOne)
	f.call(t, chief, path+decisionPath, approveTwo, 200, "")
	voucher := voucherDraft(t, f, `{"type":"receipt","lines":[
	{"ledger_account":"1010","side":"debit","amount":"859987.66"},
	{"ledger_account":"5100","side":"debit","amount":"40000.00"},
	{"ledger_account":"4100","side":"credit","amount":"899987.66"}]}`)
	path = RequestsPath + voucher.Reference
	f.call(t, f.maker, path+submitPath, revOne, 200, "")
	f.call(t, maker, path+decisionPath, approveTwo, 200, "")
	extendTrialTotals(t, p)
	p.clock = clock.NewFixedClock(time.Date(2026, 4, 20, 12, 0, 0, 0, time.UTC))
	f.service.clock = p.clock
	var y yearRead
	if err := json.Unmarshal([]byte(f.call(t, maker, yearCloses, startYearClose, 200, "")), &y); err != nil {
		t.Fatal(err)
	}
	vote := RequestsPath + y.Reference + decisionPath
	f.call(t, chief, vote, approveTwo, 409, "invalid_state")
	f.call(t, maker, yearCloses, acceptPreClose, 200, "")
	f.call(t, maker, yearCloses, acceptAdjustments, 200, "")
	p.balanceFixtureSQL(t, `UPDATE accounting.period_total SET debit_minor=debit_minor+1 WHERE ledger_account='5100'`)
	f.call(t, chief, vote, approveTwo, 409, "trial_balance_unbalanced")
	// Even a balanced edit must not replace the figures accepted at adjustment.
	p.balanceFixtureSQL(t, `UPDATE accounting.period_total SET credit_minor=credit_minor+1 WHERE ledger_account='5100'`)
	f.call(t, chief, vote, approveTwo, 409, "trial_balance_unbalanced")
	p.balanceFixtureSQL(t, `UPDATE accounting.period_total SET debit_minor=debit_minor-1,credit_minor=credit_minor-1 WHERE ledger_account='5100'`)
	checkCloseRollback(t, f, p, vote)
	f.key = "final-vote"
	body := f.call(t, chief, vote, approveTwo, 200, "")
	if f.call(t, chief, vote, approveTwo, 200, "") != body {
		t.Fatal("final approval changed on replay")
	}
	f.key = ""
	monthly.assertRequest(t, maker, RequestsPath+y.Reference, completedState, 4, "0.00")
	getLedgerResource(t, NewPeriodHandler(p.store, p.pack, audit.NewWriter(p.clock)), f.maker, yearPath, 200, &y)
	if y.Stage != "closed_locked" || y.FinalHash != trialDigest(t, y.Adjusted) || y.Adjusted.TotalCredit != "900000.00" {
		t.Fatal(y)
	}
	checkLockedYear(t, f, p, y.Reference, prior.ID)
	checkClosedPerformance(t, p, y.Adjusted.CompleteThroughJournal)
	extendTrialTotals(t, p)
	checkClosedPerformance(t, p, y.Adjusted.CompleteThroughJournal)
	checkYearBalances(t, p, lastMonth, "0.00")
	next, err := p.post(t.Context(), p.entry("next"))
	if err != nil {
		t.Fatal(err)
	}
	extendTrialTotals(t, p)
	checkYearBalances(t, p, "2026-04", "12.34")
	_, err = p.store.Exec(t.Context(), `INSERT INTO ledger_entry
	(journal_id,source,kind,business_reference,content_sha256,effective_on,currency,nil,reverses_entry_id)
	SELECT $1,'accounting','adjustment_reversal','undo',repeat('a',64),'2026-04-20','example',true,id
	FROM ledger_entry WHERE kind='closing'`, next.ID)
	if dbErr, ok := errors.AsType[*pgconn.PgError](err); !ok || dbErr.Message != notReversible {
		t.Fatalf("direct reversal = %v", err)
	}
}

func checkYearBalances(t *testing.T, p postingFixture, month, revenue string) {
	t.Helper()
	report := trialRead(t, p, month)
	if !report.TotalsCurrent || !report.balanced() {
		t.Fatal(report)
	}
	expected := map[string]string{"3100": "860000.00", "4100": revenue}
	for _, a := range p.pack.Accounting.Chart {
		if a.Leaf && (a.Class == "expense" || a.Class == "revenue") && a.Code != "4100" {
			expected[a.Code] = "0.00"
		}
	}
	for _, a := range report.Accounts {
		if want, ok := expected[a.Code]; ok && a.Balance != want {
			t.Errorf("%s balance %s, want %s", a.Code, a.Balance, want)
		}
		delete(expected, a.Code)
	}
	if len(expected) != 0 {
		t.Fatal(expected)
	}
}

func checkLockedYear(t *testing.T, f requestFixture, p postingFixture, ref string, prior int64) {
	t.Helper()
	var ok bool
	var closing int64
	fixture, err := os.ReadFile("../../api/testdata/periods/fiscal_year_closed.json")
	if err != nil {
		t.Fatal(err)
	}
	err = p.store.QueryRow(t.Context(), `SELECT j.id, y.revision=4 AND p.state='closed' AND j.recorded_at=$1
	AND s.last_journal_id=j.id AND s.previous_sha256=prior.content_sha256 AND s.entry_count=2
	AND e.kind='closing' AND e.business_reference=r.request_reference AND j.voucher_number=r.voucher_number
	AND e.effective_on='2026-03-31' AND e.reverses_entry_id IS NULL
	AND o.revision=y.revision AND o.data->>'seal_sha256'=encode(s.content_sha256,'hex')
	AND o.data-'seal_sha256'=$2::jsonb-'seal_sha256' AND e.content_sha256=encode(y.adjusted_sha256,'hex')
	FROM fiscal_year_close y JOIN request r ON r.id=y.request_id
	JOIN ledger_journal j ON j.id=y.closing_journal_id AND j.posting_period=y.last_period
	JOIN ledger_entry e ON e.journal_id=j.id JOIN accounting_period p ON p.period=y.last_period
	JOIN period_seal s ON s.period=p.period JOIN period_seal prior ON prior.period='2026-02'
	JOIN accounting.outbox o ON o.subject=y.fiscal_year::text AND o.event_type='io.civiclevy.accounting.fiscal_year_closed'
	WHERE y.fiscal_year=2026`, p.clock.Now(), fixture).Scan(&closing, &ok)
	if err != nil || !ok {
		t.Fatalf("closing, seal and annual event = %v, %v", ok, err)
	}
	for _, id := range []int64{prior, closing} {
		_, err := p.store.Exec(t.Context(), `INSERT INTO ledger_entry
	(journal_id,source,kind,business_reference,content_sha256,effective_on,currency,nil)
	VALUES ($1,'accounting','adjustment','late',repeat('a',64),'2026-03-01','example',true)`, id)
		requirePeriodLocked(t, err)
	}
	_, err = p.store.Exec(t.Context(), `INSERT INTO accounting_period(period,fiscal_year) VALUES ('2025-12',2026)`)
	requirePeriodLocked(t, err)
	journal, _ := entryJournal(t, p.store, "closing", ref)
	draft := saveReversalDraft(t, f, journal, ref)
	f.call(t, f.maker, RequestsPath+draft.Reference+submitPath, revOne, 422, notReversible)
}

func checkCloseRollback(t *testing.T, f requestFixture, p postingFixture, vote string) {
	t.Helper()
	chief := checker(lastSigner, chiefRole)
	for i, rule := range p.pack.Accounting.PostingRules {
		if rule.Kind == closingKind {
			p.pack.Accounting.PostingRules[i].Until = "2026-04-01"
			f.call(t, chief, vote, approveTwo, 500, "")
			p.pack.Accounting.PostingRules[i] = rule
			p.pack.Accounting.PostingRules[i].Credit = "4100"
			f.call(t, chief, vote, approveTwo, 500, "")
			p.pack.Accounting.PostingRules[i] = rule
		}
	}
	// Failure after posting, including a failed outbox append, rolls back the
	// journal, period and year together. The same officer can retry the vote.
	for _, privilege := range []string{
		"INSERT ON accounting.period_seal",
		"UPDATE (closing_journal_id) ON accounting.fiscal_year_close",
		"INSERT ON accounting.outbox",
	} {
		p.balanceFixtureSQL(t, "REVOKE "+privilege+" FROM civiclevy_accounting_runtime")
		f.call(t, chief, vote, approveTwo, 500, "")
		p.balanceFixtureSQL(t, "GRANT "+privilege+" TO civiclevy_accounting_runtime")
		var intact bool
		err := p.store.QueryRow(t.Context(), `SELECT y.stage='adjusted' AND p.state='open'
	AND y.closing_journal_id IS NULL AND NOT EXISTS (SELECT FROM ledger_entry WHERE kind='closing')
	FROM fiscal_year_close y JOIN accounting_period p ON p.period=y.last_period`).Scan(&intact)
		if err != nil || !intact {
			t.Fatalf("after %s failure = %v, %v", privilege, intact, err)
		}
	}
}

func TestClosingRequiresYearInstruction(t *testing.T) {
	t.Parallel()
	if err := (&Requests{}).applyClosing(t.Context(), MovementInstruction{}); !errors.Is(err, domain.ErrMalformedPayload) {
		t.Fatal(err)
	}
}

func TestEmptyYearCloseRechecksNewPeriodsAndSealsNilJournal(t *testing.T) {
	t.Parallel()
	f, p := officerPostingSetup(t)
	f.maker = checker(closeMaker, supervisorRole)
	chief := checker(lastSigner, chiefRole)
	f.service.clock = clock.NewFixedClock(time.Date(2026, 4, 1, 12, 0, 0, 0, time.UTC))
	p.balanceFixtureSQL(t, `INSERT INTO accounting.accounting_period(period,fiscal_year) VALUES ('2026-03',2026)`)
	var y yearRead
	if err := json.Unmarshal([]byte(f.call(t, f.maker, yearCloses, startYearClose, 200, "")), &y); err != nil {
		t.Fatal(err)
	}
	f.call(t, f.maker, yearCloses, acceptPreClose, 200, "")
	f.call(t, f.maker, yearCloses, acceptAdjustments, 200, "")
	vote := RequestsPath + y.Reference + decisionPath
	p.balanceFixtureSQL(t, `INSERT INTO accounting.accounting_period(period,fiscal_year) VALUES ('2026-02',2026)`)
	f.call(t, chief, vote, approveTwo, 409, "periods_not_closed")
	for _, bank := range p.pack.Accounting.BankAccounts {
		addBankReconciliationRequest(t, f, bank.Code, "2026-02-01", "2026-03-31", completedState)
	}
	feb := submitClose(t, f, febClose, revOne)
	f.call(t, chief, feb+decisionPath, approveTwo, 200, "")
	f.call(t, chief, vote, approveTwo, 200, "")
	var nilEntry bool
	var event FiscalYearClosed
	err := p.store.QueryRow(t.Context(), `SELECT e.nil AND s.entry_count=1, o.data
 FROM fiscal_year_close y JOIN ledger_entry e ON e.journal_id=y.closing_journal_id
 JOIN period_seal s ON s.period=y.last_period JOIN accounting.outbox o ON o.subject=y.fiscal_year::text
 WHERE e.kind='closing'`).Scan(&nilEntry, &event)
	if err != nil || !nilEntry || event.Schema() != domain.VersionOne("FiscalYearClosed") || event.Totals == nil || len(event.Totals) != 0 {
		t.Fatalf("nil entry %v, annual event %+v, error %v", nilEntry, event, err)
	}
}
