package wiring

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/mtjikuzu/civiclevy/internal/accounting"
)

func TestLedgerFactsBankStatementLines(t *testing.T) {
	t.Parallel()
	_, pack := wiringPack(t)
	cancelled, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := NewLedgerFacts(nil, pack).BankStatementLines(cancelled, "collections", 0); !errors.Is(err, context.Canceled) {
		t.Fatalf("cancelled ledger facts = %v", err)
	}
	_, _, _, ledger := openAccountingModuleStores(t)
	var statementID, firstID, secondID int64
	err := ledger.QueryRow(t.Context(), `INSERT INTO bank_statement
		(bank_account, kind, sequence_no, statement_on, file_sha256,
		 opening_balance_minor, closing_balance_minor)
		VALUES ('collections', 'statement', 1, '2026-02-28'::date, repeat('a', 64), 0, 300)
		RETURNING id`).Scan(&statementID)
	if err != nil {
		t.Fatal(err)
	}
	for i, ref := range []string{"E-1", "E-2"} {
		var id int64
		err := ledger.QueryRow(t.Context(), `INSERT INTO bank_statement_line
			(statement_id, bank_account, sequence_no, entry_reference, value_on, amount_minor, reference_text)
			VALUES ($1, 'collections', 1, $2, '2026-02-10'::date, 100, $3) RETURNING id`,
			statementID, ref, ref).Scan(&id)
		if err != nil {
			t.Fatal(err)
		}
		if i == 0 {
			firstID = id
		} else {
			secondID = id
		}
	}
	lines, err := NewLedgerFacts(ledger, pack).BankStatementLines(t.Context(), "collections", firstID)
	if err != nil || len(lines) != 1 || lines[0].LineReference != "2" || lines[0].EntryReference != "E-2" ||
		lines[0].Amount != "1.00" {
		t.Fatalf("lines after %d = %+v (second id %d), %v", firstID, lines, secondID, err)
	}
}

func TestLedgerFactsRefundQueriesRejectUnavailableInput(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	facts := NewLedgerFacts(nil, nil)
	if _, err := facts.BookedLines(ctx, "collections", 0); !errors.Is(err, accounting.ErrBalanceUnavailable) {
		t.Fatalf("booked lines without store = %v", err)
	}
	if _, err := facts.ReservableCredit(ctx, "ACC-1"); !errors.Is(err, accounting.ErrBalanceUnavailable) {
		t.Fatalf("reservable credit without store = %v", err)
	}
	if _, err := facts.JournalLock(ctx, "TP-1"); !errors.Is(err, accounting.ErrBalanceUnavailable) {
		t.Fatalf("journal lock without store = %v", err)
	}
	if _, err := facts.ReturnCredit(ctx, "RET-1", 1); !errors.Is(err, accounting.ErrBalanceUnavailable) {
		t.Fatalf("return credit without store = %v", err)
	}
	if _, err := facts.RefundLedger(ctx, "REF-1"); !errors.Is(err, accounting.ErrBalanceUnavailable) {
		t.Fatalf("refund ledger without store = %v", err)
	}
	if _, err := facts.WorkInFlight(ctx, "urn:civiclevy:payments"); !errors.Is(err, accounting.ErrBalanceUnavailable) {
		t.Fatalf("work in flight without store = %v", err)
	}
	if _, err := facts.ReservableAccounts(ctx, "", 50); !errors.Is(err, accounting.ErrBalanceUnavailable) {
		t.Fatalf("reservable accounts without store = %v", err)
	}
	cancelled, cancel := context.WithCancel(ctx)
	cancel()
	if _, err := facts.ReservableCredit(cancelled, "ACC-1"); !errors.Is(err, context.Canceled) {
		t.Fatalf("cancelled reservable credit = %v", err)
	}
	if _, err := facts.JournalLock(cancelled, "TP-1"); !errors.Is(err, context.Canceled) {
		t.Fatalf("cancelled journal lock = %v", err)
	}
	if _, err := facts.ReturnCredit(cancelled, "RET-1", 1); !errors.Is(err, context.Canceled) {
		t.Fatalf("cancelled return credit = %v", err)
	}
	if _, err := facts.RefundLedger(cancelled, "REF-1"); !errors.Is(err, context.Canceled) {
		t.Fatalf("cancelled refund ledger = %v", err)
	}
	if _, err := facts.WorkInFlight(cancelled, "urn:civiclevy:payments"); !errors.Is(err, context.Canceled) {
		t.Fatalf("cancelled work in flight = %v", err)
	}
	if _, err := facts.ReservableAccounts(cancelled, "", 50); !errors.Is(err, context.Canceled) {
		t.Fatalf("cancelled reservable accounts = %v", err)
	}
}

func TestLedgerFactsPlanQueriesRejectUnavailableInput(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	facts := NewLedgerFacts(nil, nil)
	cutoff := time.Date(2026, 4, 10, 0, 0, 0, 0, time.UTC)
	if _, err := facts.PlanFacts(ctx, "ACC-1", cutoff); !errors.Is(err, accounting.ErrBalanceUnavailable) {
		t.Fatalf("plan facts without store = %v", err)
	}
	if _, err := facts.PlanInstalments(ctx, "PLAN-1"); !errors.Is(err, accounting.ErrBalanceUnavailable) {
		t.Fatalf("plan instalments without store = %v", err)
	}
	if _, err := facts.PlanPosition(ctx, "PLAN-1"); !errors.Is(err, accounting.ErrBalanceUnavailable) {
		t.Fatalf("plan position without store = %v", err)
	}
	if _, err := facts.ActivePlanInstalments(ctx, "ACC-1"); !errors.Is(err, accounting.ErrBalanceUnavailable) {
		t.Fatalf("active plan instalments without store = %v", err)
	}
	cancelled, cancel := context.WithCancel(ctx)
	cancel()
	if _, err := facts.PlanFacts(cancelled, "ACC-1", cutoff); !errors.Is(err, context.Canceled) {
		t.Fatalf("cancelled plan facts = %v", err)
	}
	if _, err := facts.PlanInstalments(cancelled, "PLAN-1"); !errors.Is(err, context.Canceled) {
		t.Fatalf("cancelled plan instalments = %v", err)
	}
	if _, err := facts.PlanPosition(cancelled, "PLAN-1"); !errors.Is(err, context.Canceled) {
		t.Fatalf("cancelled plan position = %v", err)
	}
	if _, err := facts.ActivePlanInstalments(cancelled, "ACC-1"); !errors.Is(err, context.Canceled) {
		t.Fatalf("cancelled active plan instalments = %v", err)
	}
}

func TestLedgerFactsPlanInstalmentsReturnsMappedList(t *testing.T) {
	t.Parallel()
	_, pack := wiringPack(t)
	_, _, _, ledger := openAccountingModuleStores(t)
	items, err := NewLedgerFacts(ledger, pack).PlanInstalments(t.Context(), "PLAN-NONE")
	if err != nil || len(items) != 0 {
		t.Fatalf("plan instalments = %+v, %v", items, err)
	}
}

func TestLedgerFactsArrearsReport(t *testing.T) {
	t.Parallel()
	_, pack := wiringPack(t)
	cancelled, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := NewLedgerFacts(nil, pack).ArrearsReport(cancelled); !errors.Is(err, context.Canceled) {
		t.Fatalf("cancelled ledger facts = %v", err)
	}
	_, _, _, ledger := openAccountingModuleStores(t)
	cutoff := time.Date(2026, 3, 31, 12, 0, 0, 0, time.UTC)
	rows := `[{"section":"stock","tax_type":"vat","age_band":"0-30","category":"collectable","amount_minor":15000000}]`
	if _, err := ledger.Exec(t.Context(), `INSERT INTO report_snapshot
		(kind, cutoff, state, pack_version, rows, built_at)
		VALUES ('arrears', $1, 'complete', $2, $3::jsonb, $4)`,
		cutoff, pack.Edition, rows, cutoff.Add(time.Minute)); err != nil {
		t.Fatal(err)
	}
	if _, err := ledger.Exec(t.Context(), `INSERT INTO accounting_period(period, fiscal_year) VALUES ('2026-03', 2026)`); err != nil {
		t.Fatal(err)
	}
	if _, err := ledger.Exec(t.Context(), `UPDATE accounting_period SET state='closed', revision=revision+1 WHERE period='2026-03'`); err != nil {
		t.Fatal(err)
	}
	event := `{"schema_id":"PeriodClosed","schema_version":1,"period":"2026-03",
		"seal_sha256":"` + strings.Repeat("0", 64) + `","currency":"` + pack.Currency + `",
		"totals_by_treasury_code":{"11":{"debit":"0.00","credit":"1000000.00"}}}`
	if _, err := ledger.Exec(t.Context(), `INSERT INTO accounting.outbox
		(event_id, specversion, event_type, source, subject, revision, sequence, event_time, data, envelope)
		VALUES ('period-closed:2026-03', '1.0', 'io.civiclevy.accounting.period_closed',
			'urn:civiclevy:accounting', '2026-03', 1, nextval('outbox_sequence_seq'), $1, $2::jsonb, $2::jsonb)`,
		cutoff, event); err != nil {
		t.Fatal(err)
	}
	got, err := NewLedgerFacts(ledger, pack).ArrearsReport(t.Context())
	if err != nil || got.Total != "150000.00" || got.Period != "2026-03" ||
		got.PeriodState != "closed" || got.RevenueByTreasuryCode["11"] != "1000000.00" ||
		got.Currency != pack.Currency || len(got.AgeBands) != len(pack.Accounting.Reports.ArrearsAgeBands) ||
		len(got.AgeBands) == 0 || got.AgeBands[0].Code != pack.Accounting.Reports.ArrearsAgeBands[0].Code ||
		len(got.Stock) != 1 || got.Stock[0].Amount != "150000.00" ||
		got.Stock[0].AgeBand != "0-30" || got.Stock[0].Category != "collectable" {
		t.Fatalf("arrears report = %+v, %v", got, err)
	}
}
