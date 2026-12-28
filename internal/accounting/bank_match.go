package accounting

import (
	"context"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/countrypack"
)

const bankMatchAutomatic = "automatic"

type unmatchedStatementLine struct {
	id             int64
	entryReference string
	valueOn        string
	amountMinor    int64
	referenceText  string
}

// matchBankAccount runs automatic matching for every unmatched statement line
// of one bank account. A statement line first considers all unmatched cash
// lines on the same bank account carrying its entry reference, matching them
// together when their signed amounts sum to the line. Otherwise it matches one
// unmatched cash line with the same signed amount and either the same reference
// or a value date within the pack tolerance. A line that does not satisfy a
// rule is left for an officer.
func matchBankAccount(ctx context.Context, tx pgx.Tx, pack *countrypack.Pack, bankAccount, actor string) error {
	ledgerAccount, ok := bankLedgerAccount(pack, bankAccount)
	if !ok {
		return errUnknownBank
	}
	lines, err := unmatchedStatementLines(ctx, tx, bankAccount)
	if err != nil {
		return err
	}
	matcher := bankMatcher{tx: tx, ledgerAccount: ledgerAccount, bankAccount: bankAccount,
		tolerance: pack.Accounting.BankReconciliation.DateToleranceDays, actor: actor}
	for _, line := range lines {
		if err := matcher.matchLine(ctx, line); err != nil {
			return err
		}
	}
	return nil
}

func bankLedgerAccount(pack *countrypack.Pack, code string) (string, bool) {
	for _, bank := range pack.Accounting.BankAccounts {
		if bank.Code == code {
			return bank.ChartAccount, true
		}
	}
	return "", false
}

func unmatchedStatementLines(ctx context.Context, tx pgx.Tx, bankAccount string) ([]unmatchedStatementLine, error) {
	rows, err := tx.Query(ctx, `SELECT l.id, l.entry_reference, to_char(l.value_on, 'YYYY-MM-DD'),
			l.amount_minor, l.reference_text
		FROM bank_statement_line l
		WHERE l.bank_account = $1
		  AND l.state <> 'explained'
		  AND NOT EXISTS (SELECT FROM locked_bank_line WHERE id=l.id)
		  AND NOT EXISTS (
			SELECT 1 FROM bank_match m
			WHERE m.statement_line_id = l.id
			  AND NOT EXISTS (SELECT 1 FROM bank_match_removal r WHERE r.match_id = m.id))
		ORDER BY l.id`, bankAccount)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (unmatchedStatementLine, error) {
		var line unmatchedStatementLine
		err := row.Scan(&line.id, &line.entryReference, &line.valueOn, &line.amountMinor, &line.referenceText)
		return line, err
	})
}

type bankMatcher struct {
	tx            pgx.Tx
	ledgerAccount string
	bankAccount   string
	tolerance     int
	actor         string
}

func (m bankMatcher) matchLine(ctx context.Context, line unmatchedStatementLine) error {
	if line.entryReference != "" {
		handled, err := m.matchEntryReference(ctx, line)
		if err != nil || handled {
			return err
		}
	}
	candidates, err := m.singleCandidates(ctx, line)
	if err != nil || len(candidates) != 1 {
		return err
	}
	return m.recordMatches(ctx, line.id, candidates)
}

type signedCashLine struct {
	id          int64
	signedMinor int64
}

func (m bankMatcher) referenceCandidates(ctx context.Context, line unmatchedStatementLine) ([]signedCashLine, error) {
	rows, err := m.tx.Query(ctx, `SELECT l.id,
			CASE WHEN l.side = 'debit' THEN l.amount_minor ELSE -l.amount_minor END
		FROM ledger_line l
		JOIN ledger_entry e ON e.id = l.entry_id
		JOIN cash_reference r ON r.line_id = l.id
		WHERE l.ledger_account = $1
		  AND l.bank_account = $2
		  AND r.bank_reference = $3
		  AND NOT EXISTS (SELECT FROM bank_reconciliation b WHERE b.bank_account=$2 AND b.state='approved_locked'
			AND e.effective_on BETWEEN b.from_on AND b.to_on)
		  AND NOT EXISTS (
			SELECT 1 FROM bank_match bm
			WHERE bm.ledger_line_id = l.id
			  AND NOT EXISTS (SELECT 1 FROM bank_match_removal br WHERE br.match_id = bm.id))
		ORDER BY l.id`, m.ledgerAccount, m.bankAccount, line.entryReference)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (signedCashLine, error) {
		var cash signedCashLine
		err := row.Scan(&cash.id, &cash.signedMinor)
		return cash, err
	})
}

// matchEntryReference handles every cash line carrying the statement line's
// entry reference. When the reference group exists but does not sum to the
// line, the line stays unmatched rather than falling back to another rule.
func (m bankMatcher) matchEntryReference(ctx context.Context, line unmatchedStatementLine) (bool, error) {
	candidates, err := m.referenceCandidates(ctx, line)
	if err != nil || len(candidates) == 0 {
		return false, err
	}
	ids := make([]int64, 0, len(candidates))
	var total int64
	for _, cash := range candidates {
		ids = append(ids, cash.id)
		total += cash.signedMinor
	}
	if total != line.amountMinor {
		return true, nil
	}
	return true, m.recordMatches(ctx, line.id, ids)
}

func (m bankMatcher) singleCandidates(ctx context.Context, line unmatchedStatementLine) ([]int64, error) {
	rows, err := m.tx.Query(ctx, `SELECT l.id
		FROM ledger_line l
		JOIN ledger_entry e ON e.id = l.entry_id
		LEFT JOIN cash_reference r ON r.line_id = l.id
		WHERE l.ledger_account = $1
		  AND NOT EXISTS (SELECT FROM bank_reconciliation b WHERE b.bank_account=$6 AND b.state='approved_locked'
			AND e.effective_on BETWEEN b.from_on AND b.to_on)
		  AND NOT EXISTS (
			SELECT 1 FROM bank_match bm
			WHERE bm.ledger_line_id = l.id
			  AND NOT EXISTS (SELECT 1 FROM bank_match_removal br WHERE br.match_id = bm.id))
		  AND ((l.side = 'debit' AND l.amount_minor = $2) OR (l.side = 'credit' AND l.amount_minor = -$2))
		  AND (r.bank_reference = $3 OR abs(e.effective_on - $4::text::date) <= $5::int)
		ORDER BY l.id`, m.ledgerAccount, line.amountMinor, line.referenceText, line.valueOn, m.tolerance, m.bankAccount)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowTo[int64])
}

func (m bankMatcher) recordMatches(ctx context.Context, statementLineID int64, ids []int64) error {
	for _, id := range ids {
		if _, err := m.tx.Exec(ctx, `INSERT INTO bank_match (statement_line_id, ledger_line_id, method, actor)
			VALUES ($1, $2, $3, $4)`, statementLineID, id, bankMatchAutomatic, m.actor); err != nil {
			return bankMatchConflict(err)
		}
	}
	return setStatementLineState(ctx, m.tx, statementLineID, bankStatementLineMatched)
}
