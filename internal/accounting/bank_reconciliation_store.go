package accounting

import (
	"context"
	"errors"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/domain"
)

// Use the same transaction lock for statement imports, manual and automatic
// matches, late references and approval. Check coverage after taking the lock.
func lockBankAccount(ctx context.Context, tx pgx.Tx, bank string) error {
	_, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtextextended($1,0))`, "accounting.bank:"+bank)
	return err
}

func (b *BankReconciliation) insert(ctx context.Context, tx pgx.Tx, id int64, e bankEvidence) error {
	err := tx.QueryRow(ctx, `INSERT INTO bank_reconciliation(request_id,bank_account,from_on,to_on,
    book_balance_minor,bank_balance_minor,unexplained_minor,items)
    VALUES ($1,$2,$3::text::date,$4::text::date,$5,$6,$7,$8)
    RETURNING reconciliation_reference,state`, id, b.BankAccount, b.From, b.To, e.book, e.bank, e.unexplained, e.items).Scan(&b.Reference, &b.State)
	if err != nil || len(e.items.Matched)+len(e.items.Explained) == 0 {
		return err
	}
	b.State = "reconciling"
	return beginReconciling(ctx, tx, id)
}

func beginReconciling(ctx context.Context, tx pgx.Tx, id int64) error {
	_, err := tx.Exec(ctx, `UPDATE bank_reconciliation SET state='reconciling',revision=revision+1
   WHERE request_id=$1 AND state='open'`, id)
	return err
}

const bookedStatements = `SELECT sequence_no,statement_on,closing_balance_minor FROM bank_statement
 WHERE kind='statement' AND bank_account=$1 AND statement_on BETWEEN $2::text::date AND $3::text::date`

// Balances are as of the final booked statement. Explanations are signed
// bank-side movements. Aggregate in PostgreSQL numeric before converting to
// minor units, so an overflowing difference cannot pass the tolerance test.
const bankBalances = `WITH booked AS (` + bookedStatements + `),
 coverage AS (
  SELECT max(sequence_no) AS last_no FROM booked
  HAVING count(*)=max(sequence_no)-min(sequence_no)+1
     AND count(DISTINCT statement_on)=$3::text::date-$2::text::date+1
 ), book AS (
  SELECT coalesce(sum(CASE WHEN l.side='debit' THEN l.amount_minor ELSE -l.amount_minor END),0) AS balance
  FROM ledger_line l JOIN ledger_entry e ON e.id=l.entry_id
  WHERE l.ledger_account=$4 AND e.effective_on <= $3::text::date
 ), explained AS (
  SELECT coalesce(sum(l.amount_minor),0) AS amount
  FROM bank_statement_line l JOIN booked USING(sequence_no)
  WHERE l.bank_account=$1 AND l.state='explained'
   AND NOT EXISTS (SELECT FROM bank_statement_line child WHERE child.parent_line_id=l.id)
 )
 SELECT book.balance::bigint, b.closing_balance_minor,
    (b.closing_balance_minor-book.balance-explained.amount)::bigint
 FROM booked b JOIN coverage c ON b.sequence_no=c.last_no CROSS JOIN book CROSS JOIN explained
 WHERE b.statement_on=$3::text::date`

func (d BankReconciliationRequest) evidence(ctx context.Context, tx pgx.Tx, pack *countrypack.Pack) (bankEvidence, error) {
	var e bankEvidence
	account, ok := bankLedgerAccount(pack, d.BankAccount)
	if !ok {
		return e, errUnknownBank
	}
	if err := lockBankAccount(ctx, tx, d.BankAccount); err != nil {
		return e, err
	}
	err := tx.QueryRow(ctx, bankBalances, d.BankAccount, d.From, d.To, account).Scan(&e.book, &e.bank, &e.unexplained)
	if errors.Is(err, pgx.ErrNoRows) {
		return e, domain.NewConflict(domain.ReasonStatementSequenceIncomplete, "/from_on", "Booked statements must cover the full range without a sequence gap.")
	}
	if err != nil {
		return e, err
	}
	e.items, err = d.items(ctx, tx, pack)
	return e, err
}

func (d BankReconciliationRequest) items(ctx context.Context, tx pgx.Tx, pack *countrypack.Pack) (reconciliationItems, error) {
	result := reconciliationItems{Matched: []BankStatementLine{}, Explained: []BankStatementLine{}}
	rows, err := tx.Query(ctx, `WITH booked AS (`+bookedStatements+`)
  SELECT l.id::text,l.entry_reference,to_char(l.value_on,'YYYY-MM-DD'),l.amount_minor,
    l.reference_text,l.creditor_reference,l.return_reason_code,
    l.original_entry_reference,l.original_end_to_end_reference,
    l.state,l.revision,coalesce(parent.entry_reference,''),coalesce(l.explained_reason,''),
    ARRAY(SELECT m.ledger_line_id::text FROM bank_match m
     WHERE m.statement_line_id=l.id AND NOT EXISTS(SELECT FROM bank_match_removal r WHERE r.match_id=m.id)
     ORDER BY m.id)
  FROM bank_statement_line l JOIN booked USING(sequence_no)
  LEFT JOIN bank_statement_line parent ON parent.id=l.parent_line_id
  WHERE l.bank_account=$1 AND l.state IN ('matched','explained')
   AND NOT EXISTS (SELECT FROM bank_statement_line child WHERE child.parent_line_id=l.id)
  ORDER BY l.sequence_no,l.id`, d.BankAccount, d.From, d.To)
	if err != nil {
		return result, err
	}
	var l BankStatementLine
	var amount int64
	_, err = pgx.ForEachRow(rows, []any{&l.LineReference, &l.EntryReference, &l.ValueOn, &amount, &l.ReferenceText,
		&l.CreditorReference, &l.ReturnReasonCode, &l.OriginalEntryReference, &l.OriginalEndToEndReference,
		&l.State, &l.Revision, &l.BatchEntryReference, &l.ExplainedReason, &l.LedgerLines}, func() error {
		if err := formatLedgerAmounts(pack, ledgerAmount{amount, &l.Amount}); err != nil {
			return err
		}
		if l.State == bankStatementLineMatched {
			result.Matched = append(result.Matched, l)
		} else {
			result.Explained = append(result.Explained, l)
		}
		return nil
	})
	return result, err
}
