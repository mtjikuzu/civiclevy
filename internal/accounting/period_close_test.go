package accounting

import (
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"os"
	"testing"
	"time"

	"github.com/mtjikuzu/civiclevy/internal/accounting/acctest"
	"github.com/mtjikuzu/civiclevy/internal/clock"
)

const (
	febClose           = "/api/v1/accounting-periods/2026-02/closes"
	janClose           = "/api/v1/accounting-periods/2026-01/closes"
	closeMaker         = "closing-supervisor"
	closeRevisionThree = `{"revision":3}`
)

func closeFixture(t *testing.T) (requestFixture, postingFixture) {
	t.Helper()
	f, p := officerPostingSetup(t)
	f.maker = checker(closeMaker, supervisorRole)
	f.other = checker(lastSigner, chiefRole)
	f.service.clock = clock.NewFixedClock(time.Date(2026, 2, 28, 22, 0, 0, 0, time.UTC))
	p.balanceFixtureSQL(t, `INSERT INTO accounting.accounting_period(period,fiscal_year) VALUES ('2026-01',2026),('2026-02',2026)`)
	return f, p
}

func submitClose(t *testing.T, f requestFixture, path, revision string) string {
	t.Helper()
	var r Request
	body := f.call(t, f.maker, path, revision, 200, "")
	if err := json.Unmarshal([]byte(body), &r); err != nil || r.State != pendingState || r.VoucherNumber == "" {
		t.Fatalf("submitted close = %s, %v", body, err)
	}
	return RequestsPath + r.Reference
}

func TestCloseRechecksGuardsBeforeSealing(t *testing.T) {
	t.Parallel()
	f, p := closeFixture(t)
	ctx := t.Context()
	if _, err := p.post(ctx, p.entry("first"), p.payment()); err != nil {
		t.Fatal(err)
	}
	nilEntry := p.entry("nil")
	zero, err := p.pack.Money("0.00")
	if err != nil {
		t.Fatal(err)
	}
	nilEntry.Parts[0].Amount = zero
	if _, err := p.post(ctx, p.entry("second"), nilEntry); err != nil {
		t.Fatal(err)
	}
	vote := submitClose(t, f, febClose, revOne) + decisionPath
	refuse := func(reason string) {
		t.Helper()
		f.call(t, f.other, vote, approveTwo, 409, reason)
	}
	refuse("previous_period_open")
	jan := submitClose(t, f, janClose, revOne)
	for _, bank := range p.pack.Accounting.BankAccounts {
		addBankReconciliationRequest(t, f, bank.Code, "2026-01-01", "2026-02-27", completedState)
	}
	f.call(t, f.other, jan+decisionPath, approveTwo, 200, "")
	checkEmptySeal(t, p)
	refuse("totals_not_current")
	extendTrialTotals(t, p)
	p.balanceFixtureSQL(t, `UPDATE accounting.period_total SET debit_minor=debit_minor+1 WHERE ledger_account='1100'`)
	refuse("trial_balance_unbalanced")
	p.balanceFixtureSQL(t, `UPDATE accounting.period_total SET credit_minor=credit_minor+1 WHERE ledger_account='4100'`)
	refuse("trial_balance_unbalanced")
	p.balanceFixtureSQL(t, `UPDATE accounting.period_total SET debit_minor=debit_minor-1 WHERE ledger_account='1100';
	UPDATE accounting.period_total SET credit_minor=credit_minor-1 WHERE ledger_account='4100'`)
	for _, bank := range p.pack.Accounting.BankAccounts {
		refuse("bank_reconciliation_missing")
		addBankReconciliationRequest(t, f, bank.Code, "2026-02-28", "2026-03-03", completedState)
	}
	seedCloseAlert(t, p)
	refuse("suspense_unreviewed")
	p.balanceFixtureSQL(t, `UPDATE accounting.suspense_item SET state='cleared'`)
	f.call(t, f.other, vote, approveTwo, 200, "")
	checkFebruarySeal(t, p)
	f.call(t, f.maker, febClose, closeRevisionThree, 409, "invalid_state")
	_, err = p.post(ctx, p.entry("late"))
	requirePeriodLocked(t, err)
	_, err = p.store.Exec(ctx, `INSERT INTO ledger_line (entry_id,line_no,ledger_account,side,amount_minor)
		SELECT min(id),3,'1010','debit',1 FROM ledger_entry`)
	requirePeriodLocked(t, err)
}

func seedCloseAlert(t *testing.T, p postingFixture) {
	t.Helper()
	p.balanceFixtureSQL(t, `WITH r AS (
	INSERT INTO accounting.receipt(source,payment_reference,entry_id,amount_minor,value_on,channel,bank_account,state)
	SELECT 'test','alert',id,1234,'2026-02-01','cash','cash','suspense' FROM accounting.ledger_entry WHERE kind='payment'
	RETURNING id)
	INSERT INTO accounting.suspense_item(receipt_id,amount_minor,value_on,opened_at,alerted_at,alert_run_id)
	SELECT r.id,1234,'2026-02-01','2026-02-01','2026-02-14',j.id FROM r CROSS JOIN accounting.job_run j LIMIT 1`)
}

func checkEmptySeal(t *testing.T, p postingFixture) {
	t.Helper()
	want, err := os.ReadFile("../../api/testdata/periods/period_closed.json")
	if err != nil {
		t.Fatal(err)
	}
	var ok bool
	err = p.store.QueryRow(t.Context(), `SELECT entry_count=0 AND first_journal_id IS NULL AND last_journal_id IS NULL
	AND previous_sha256=decode(repeat('00',32),'hex') AND data=$1::jsonb
	AND encode(content_sha256,'hex')=data->>'seal_sha256' FROM period_seal s JOIN accounting.outbox o ON o.subject=s.period
	WHERE period='2026-01' AND event_type='io.civiclevy.accounting.period_closed'`, want).Scan(&ok)
	if err != nil || !ok {
		t.Fatalf("empty month seal and event = %v, %v", ok, err)
	}
}

func TestCloseAccessRetryAndRelease(t *testing.T) {
	t.Parallel()
	f, p := closeFixture(t)
	f.call(t, f.other, janClose, revOne, 403, "role_missing")
	f.call(t, f.maker, janClose, "bad", 400, "")
	f.call(t, f.maker, janClose, "{}", 422, "invalid")
	f.call(t, f.maker, janClose, `{"revision":2}`, 409, "revision_conflict")
	f.call(t, f.maker, "/api/v1/accounting-periods/2025-12/closes", revOne, 404, "")
	f.key = "submit-close"
	path := submitClose(t, f, janClose, revOne)
	if submitClose(t, f, janClose, revOne) != path {
		t.Fatal("duplicate close")
	}
	f.call(t, checker(closeMaker, officer), janClose, revOne, 403, "")
	f.key = ""
	f.call(t, f.maker, path+decisionPath, approveTwo, 403, "maker_is_approver")
	f.call(t, f.other, path+decisionPath, `{"revision":2,"decision":"reject","reason":"Check books"}`, 200, "")
	path = submitClose(t, f, janClose, closeRevisionThree)
	f.call(t, f.other, path+decisionPath, `{"revision":2,"decision":"send_back","reason":"Missing review"}`, 200, "")
	f.call(t, f.maker, path+submitPath, closeRevisionThree, 200, "")
	f.call(t, checker("second-chief", chiefRole), path+decisionPath, `{"revision":4,"decision":"send_back","reason":"Missing statement"}`, 200, "")
	f.call(t, f.maker, path+cancelPath, `{"revision":5}`, 200, "")
	var ok bool
	err := p.store.QueryRow(t.Context(), `SELECT state='open' AND revision=5 AND NOT EXISTS (SELECT FROM period_seal) FROM accounting_period WHERE period='2026-01'`).Scan(&ok)
	if err != nil || !ok {
		t.Fatalf("released month = %v, %v", ok, err)
	}
}

func checkFebruarySeal(t *testing.T, p postingFixture) {
	t.Helper()
	var previous, content, prior []byte
	var ok bool
	err := p.store.QueryRow(t.Context(), `SELECT s.previous_sha256,s.content_sha256,prior.content_sha256,
	s.entry_count=4 AND s.first_journal_id=(SELECT min(id) FROM ledger_journal)
	AND s.last_journal_id=(SELECT max(id) FROM ledger_journal)
	AND o.data->>'seal_sha256'=encode(s.content_sha256,'hex')
	AND o.data->'totals_by_treasury_code'->'11'->>'credit'='24.68'
	AND o.data->'totals_by_treasury_code'->'6202'->>'debit'='12.34'
	AND p.state='closed' AND p.revision=o.revision
	FROM period_seal s JOIN period_seal prior ON prior.period='2026-01'
	JOIN accounting_period p ON p.period=s.period JOIN accounting.outbox o ON o.subject=s.period
	WHERE s.period='2026-02'`).Scan(&previous, &content, &prior, &ok)
	if err != nil || !ok || !bytes.Equal(previous, prior) {
		t.Fatalf("seal, chain and event = %v, %v", ok, err)
	}
	recomputed := recomputeSeal(t, p, prior)
	if !bytes.Equal(content, recomputed[:]) {
		t.Fatalf("seal = %x, recomputed %x", content, recomputed)
	}
	for _, q := range []string{`DELETE FROM period_seal`, `UPDATE period_seal SET entry_count=1`, `UPDATE accounting_period SET state='open'`} {
		if _, err := p.store.Exec(t.Context(), q); err == nil {
			t.Fatalf("permitted %s", q)
		}
	}
}

func TestCloseRequiresCheckerPolicy(t *testing.T) {
	t.Parallel()
	fx := acctest.New(t)
	delete(fx.Pack.Accounting.Approvals, periodCloseKind)
	if _, err := NewRequests(nil, fx.Pack, fx.Clock).OfficerHandler(); err == nil {
		t.Fatal("registered a close without an independent approval policy")
	}
}

func TestCloseRefusesStaleMonthAndRollsBackFailedSeal(t *testing.T) {
	t.Parallel()
	f, p := closeFixture(t)
	f.service.clock = clock.NewFixedClock(time.Date(2026, 2, 28, 21, 59, 59, 0, time.UTC))
	f.call(t, f.maker, febClose, revOne, 409, "period_not_ended")
	p.pack.Accounting.Vouchers.FiscalYearStartMonth = time.February
	f.call(t, f.maker, janClose, revOne, 409, "invalid_state")
	p.pack.Accounting.Vouchers.FiscalYearStartMonth = time.April
	path := submitClose(t, f, janClose, revOne)
	vote := path + decisionPath
	for _, bank := range p.pack.Accounting.BankAccounts {
		addBankReconciliationRequest(t, f, bank.Code, "2026-01-01", "2026-01-31", completedState)
	}
	p.balanceFixtureSQL(t, `UPDATE accounting.accounting_period SET revision=3 WHERE period='2026-01'`)
	f.call(t, f.other, vote, approveTwo, 409, "revision_conflict")
	p.balanceFixtureSQL(t, `UPDATE accounting.accounting_period SET revision=2 WHERE period='2026-01';
	REVOKE INSERT ON accounting.period_seal FROM civiclevy_accounting_runtime`)
	f.call(t, f.other, vote, approveTwo, 500, "")
	f.assertRequest(t, f.maker, path, pendingState, 2, "0.00")
	p.balanceFixtureSQL(t, `GRANT INSERT ON accounting.period_seal TO civiclevy_accounting_runtime;
	REVOKE USAGE ON SEQUENCE accounting.outbox_sequence_seq FROM civiclevy_accounting_runtime`)
	f.call(t, f.other, vote, approveTwo, 500, "")
	p.balanceFixtureSQL(t, `GRANT USAGE ON SEQUENCE accounting.outbox_sequence_seq TO civiclevy_accounting_runtime`)
	f.call(t, f.other, vote, approveTwo, 200, "")
	checkEmptySeal(t, p)
}

// Independently serialize this fixture's journals in PostgreSQL, including
// the nil entry and both lines of every nonzero entry.
func recomputeSeal(t *testing.T, p postingFixture, prior []byte) [sha256.Size]byte {
	t.Helper()
	rows, err := p.store.Query(t.Context(), `SELECT json_build_array(j.id,j.journal_reference,
	(extract(epoch FROM j.recorded_at)*1000000)::bigint,j.posting_period,j.actor,j.voucher_number,j.pack_version,j.reason_code,j.evidence_sha256,
	e.id,e.source,e.kind,e.business_reference,e.content_sha256,e.effective_on,e.currency,e.nil,e.reverses_entry_id,e.reason,
	l.id,l.line_no,l.ledger_account,l.side,l.amount_minor,l.account_id,l.liability_id,l.credit_id,l.component,l.bank_account,l.tax_type)
	FROM ledger_entry e JOIN ledger_journal j ON j.id=e.journal_id LEFT JOIN ledger_line l ON l.entry_id=e.id
	ORDER BY j.id,e.id,l.line_no`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var data bytes.Buffer
	data.Write(prior)
	data.WriteString("2026-02\n")
	for rows.Next() {
		var raw []byte
		if err := rows.Scan(&raw); err != nil {
			t.Fatal(err)
		}
		if err := json.Compact(&data, raw); err != nil {
			t.Fatal(err)
		}
		data.WriteByte('\n')
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return sha256.Sum256(data.Bytes())
}
