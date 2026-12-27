package accounting

import (
	"context"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/countrypack"
)

const cashJournalKind = "cash_journal"

var errUnknownBank = errors.New("bank_account_unknown")

type cashJournal struct {
	BankAccount   string     `json:"bank_account"`
	LedgerAccount string     `json:"ledger_account"`
	Currency      string     `json:"currency"`
	Lines         []cashLine `json:"lines"`
}

type cashLine struct {
	Reference     string        `json:"line_reference"`
	Journal       string        `json:"journal_reference"`
	RecordedAt    time.Time     `json:"recorded_at"`
	Side          string        `json:"side"`
	Amount        string        `json:"amount"`
	BankReference string        `json:"bank_reference,omitempty"`
	Opposite      []voucherLine `json:"opposite_accounts"`
}

func readCashJournal(ctx context.Context, tx pgx.Tx, pack *countrypack.Pack, code string) (cashJournal, error) {
	for _, bank := range pack.Accounting.BankAccounts {
		if bank.Code == code {
			j := cashJournal{BankAccount: code, LedgerAccount: bank.ChartAccount, Currency: pack.Currency, Lines: []cashLine{}}
			err := j.loadLines(ctx, tx, pack)
			return j, err
		}
	}
	return cashJournal{}, errUnknownBank
}

// Every posted entry balances. Join its opposite side in line order, keeping
// repeated accounts and separate cash lines even when the amounts coincide.
func (j *cashJournal) loadLines(ctx context.Context, tx pgx.Tx, pack *countrypack.Pack) error {
	rows, err := tx.Query(ctx, `SELECT c.id::text, j.journal_reference, j.recorded_at, c.side, c.amount_minor,
			o.ledger_account, o.side, o.amount_minor, coalesce(r.bank_reference, '')
		FROM ledger_line c
		JOIN ledger_entry e ON e.id=c.entry_id
		JOIN ledger_journal j ON j.id=e.journal_id
		JOIN ledger_line o ON o.entry_id=c.entry_id AND o.side<>c.side
		LEFT JOIN cash_reference r ON r.line_id=c.id
		WHERE c.ledger_account=$1
		ORDER BY j.recorded_at, j.id, e.id, c.line_no, o.line_no`, j.LedgerAccount)
	if err != nil {
		return err
	}
	var cash cashLine
	var opposite voucherLine
	var amount, other int64
	_, err = pgx.ForEachRow(rows, []any{&cash.Reference, &cash.Journal, &cash.RecordedAt, &cash.Side, &amount,
		&opposite.LedgerAccount, &opposite.Side, &other, &cash.BankReference}, func() error {
		if err := formatLedgerAmounts(pack, ledgerAmount{amount, &cash.Amount}, ledgerAmount{other, &opposite.Amount}); err != nil {
			return err
		}
		n := len(j.Lines)
		if n == 0 || j.Lines[n-1].Reference != cash.Reference {
			cash.RecordedAt = cash.RecordedAt.UTC()
			j.Lines = append(j.Lines, cash)
		}
		line := &j.Lines[len(j.Lines)-1]
		line.Opposite = append(line.Opposite, opposite)
		return nil
	})
	return err
}
