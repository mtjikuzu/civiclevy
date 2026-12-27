package accounting

import (
	"context"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/domain"
)

const trialBalanceKind = "trial_balance"

// TrialBalance reports cumulative activity through a posting month.
type TrialBalance struct {
	Period                 string                `json:"period"`
	Currency               string                `json:"currency"`
	CompleteThroughJournal string                `json:"complete_through_journal"`
	TotalsCurrent          bool                  `json:"totals_current"`
	TotalDebit             string                `json:"total_debit"`
	TotalCredit            string                `json:"total_credit"`
	Accounts               []TrialBalanceAccount `json:"accounts"`
}

// TrialBalanceAccount shows both sides and the net on the leaf's normal side.
type TrialBalanceAccount struct {
	Code    string               `json:"code"`
	Debit   string               `json:"debit"`
	Credit  string               `json:"credit"`
	Balance string               `json:"balance"`
	Control *TrialBalanceControl `json:"control,omitempty"`
}

// TrialBalanceControl compares the projection with the taxpayer accounts
// folded independently from the journal at the same cutoff.
type TrialBalanceControl struct {
	TaxpayerBalance string `json:"taxpayer_balance"`
	Matches         bool   `json:"matches"`
}

// Read the entire report in one statement snapshot. The last committed page
// includes nil journals. The job's through_journal_id can still be ahead of
// that page, and a new run with no checkpoint has counted nothing yet.
const trialProgress = `progress AS (
	SELECT coalesce((SELECT checkpoint::bigint FROM job_run
		WHERE kind=$2 AND checkpoint <> '' ORDER BY id DESC LIMIT 1), 0) AS counted
)`

const trialBalanceQuery = `WITH ` + trialProgress + `, totals AS (
	SELECT ledger_account, sum(debit_minor) AS debit, sum(credit_minor) AS credit
	FROM period_total WHERE period <= $1 GROUP BY ledger_account
), taxpayer_balances AS (
	SELECT l.ledger_account, l.account_id,
		sum(CASE l.side WHEN 'debit' THEN l.amount_minor ELSE -l.amount_minor END) AS balance
	FROM ledger_journal j JOIN ledger_entry e ON e.journal_id=j.id
	JOIN ledger_line l ON l.entry_id=e.id
	WHERE l.account_id IS NOT NULL AND j.posting_period <= $1 AND j.id <= (SELECT counted FROM progress)
	GROUP BY l.ledger_account, l.account_id
), controls AS (
	SELECT ledger_account, sum(balance) AS balance FROM taxpayer_balances GROUP BY ledger_account
)
SELECT coalesce((SELECT journal_reference FROM ledger_journal
		WHERE posting_period <= $1 AND id <= (SELECT counted FROM progress) ORDER BY id DESC LIMIT 1), ''),
	NOT EXISTS (SELECT FROM ledger_journal WHERE posting_period <= $1 AND id > (SELECT counted FROM progress)),
	coalesce(sum(t.debit) OVER (), 0), coalesce(sum(t.credit) OVER (), 0),
	a.code, a.normal_side, a.taxpayer_level, coalesce(t.debit, 0), coalesce(t.credit, 0), coalesce(c.balance, 0)
FROM accounting_period p CROSS JOIN ledger_account a
LEFT JOIN totals t ON t.ledger_account=a.code
LEFT JOIN controls c ON c.ledger_account=a.code
WHERE p.period=$1 AND a.leaf ORDER BY a.code COLLATE "C"`

func readTrialBalance(ctx context.Context, tx pgx.Tx, pack *countrypack.Pack, period string, final bool) (TrialBalance, error) {
	rows, err := tx.Query(ctx, trialBalanceQuery, period, periodTotals)
	if err != nil {
		return TrialBalance{}, err
	}
	report := TrialBalance{Period: period, Currency: pack.Currency}
	var debit, credit int64
	report.Accounts, err = pgx.CollectRows(rows, func(row pgx.CollectableRow) (TrialBalanceAccount, error) {
		var leaf TrialBalanceAccount
		var side string
		var taxpayer bool
		var dr, cr, control int64
		if err := row.Scan(&report.CompleteThroughJournal, &report.TotalsCurrent, &debit, &credit,
			&leaf.Code, &side, &taxpayer, &dr, &cr, &control); err != nil {
			return leaf, err
		}
		balance := dr - cr
		if side == "credit" {
			balance, control = -balance, -control
		}
		amounts := []ledgerAmount{{dr, &leaf.Debit}, {cr, &leaf.Credit}, {balance, &leaf.Balance}}
		if taxpayer {
			leaf.Control = &TrialBalanceControl{Matches: control == balance}
			amounts = append(amounts, ledgerAmount{control, &leaf.Control.TaxpayerBalance})
		}
		err := formatLedgerAmounts(pack, amounts...)
		return leaf, err
	})
	if err != nil {
		return TrialBalance{}, err
	}
	if len(report.Accounts) == 0 {
		return TrialBalance{}, domain.ErrNotFound
	}
	if final && !report.TotalsCurrent {
		return TrialBalance{}, domain.NewConflict(domain.ReasonTotalsNotCurrent, "/period", "Period totals have not caught up with the journal.")
	}
	err = formatLedgerAmounts(pack, ledgerAmount{debit, &report.TotalDebit}, ledgerAmount{credit, &report.TotalCredit})
	return report, err
}

type ledgerAmount struct {
	minor int64
	field *string
}

func formatLedgerAmounts(pack *countrypack.Pack, amounts ...ledgerAmount) error {
	for _, amount := range amounts {
		money, err := domain.NewMoney(pack.Currency, pack.FractionalDigits, amount.minor)
		if err != nil {
			return err
		}
		*amount.field = money.String()
	}
	return nil
}
