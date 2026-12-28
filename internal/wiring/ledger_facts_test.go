package wiring

import (
	"context"
	"errors"
	"testing"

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
	if _, err := facts.ReservableCredit(ctx, "ACC-1"); !errors.Is(err, accounting.ErrBalanceUnavailable) {
		t.Fatalf("reservable credit without store = %v", err)
	}
	if _, err := facts.JournalLock(ctx, "TP-1"); !errors.Is(err, accounting.ErrBalanceUnavailable) {
		t.Fatalf("journal lock without store = %v", err)
	}
	if _, err := facts.ReturnCredit(ctx, "RET-1", 1); !errors.Is(err, accounting.ErrBalanceUnavailable) {
		t.Fatalf("return credit without store = %v", err)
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
}
