package accounting

import (
	"context"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/domain"
)

type closedStatement struct {
	Kind                   string `json:"kind"`
	FiscalYear             int    `json:"fiscal_year"`
	Period                 string `json:"period"`
	Currency               string `json:"currency"`
	CompleteThroughJournal string `json:"complete_through_journal"`
}

type positionStatement struct {
	closedStatement
	Assets              financialFigure `json:"assets"`
	Cash                financialFigure `json:"cash"`
	GrossReceivables    financialFigure `json:"gross_receivables"`
	ImpairmentAllowance financialFigure `json:"impairment_allowance"`
	NetReceivables      financialFigure `json:"net_receivables"`
	Liabilities         financialFigure `json:"liabilities"`
	OpeningNetAssets    financialFigure `json:"opening_net_assets"`
	ChangeInNetAssets   financialFigure `json:"change_in_net_assets"`
	NetAssets           financialFigure `json:"net_assets"`
}

// Close requires current trial totals and approved reconciliation for every
// bank. The closing transfer itself can still be waiting for the totals job.
// Include it exactly once so even the contributing leaves are stable.
const closedStatementBalances = `WITH ` + trialProgress + `, scope AS (
	SELECT p.fiscal_year, min(p.period) AS first_month, max(p.period) AS last_month,
		CASE WHEN $3='' THEN y.closing_journal_id IS NOT NULL ELSE bool_and(p.state='closed') END AS closed
	FROM accounting_period p LEFT JOIN fiscal_year_close y USING (fiscal_year)
	WHERE p.fiscal_year::text=$1 AND ($3='' OR p.period=$3)
	GROUP BY p.fiscal_year,y.closing_journal_id
), movements AS (
	SELECT t.period,t.ledger_account,t.debit_minor-t.credit_minor AS amount
	FROM period_total t JOIN scope s ON s.closed AND t.period<=s.last_month
	UNION ALL
	SELECT y.last_period,l.ledger_account,CASE l.side WHEN 'debit' THEN l.amount_minor ELSE -l.amount_minor END
	FROM scope s JOIN fiscal_year_close y ON s.closed AND y.last_period=s.last_month
	JOIN ledger_entry e ON e.journal_id=y.closing_journal_id JOIN ledger_line l ON l.entry_id=e.id
	WHERE y.closing_journal_id > (SELECT counted FROM progress)
), balances AS (
	SELECT m.ledger_account AS code, sum(amount) AS balance,
		coalesce(sum(amount) FILTER (WHERE m.period<s.first_month),0) AS opening
	FROM movements m CROSS JOIN scope s GROUP BY m.ledger_account
), approved_cash AS (
	SELECT bank.code
	FROM unnest($5::text[], $6::text[]) AS bank(code,account)
	JOIN bank_reconciliation r ON r.bank_account=bank.account AND r.state='approved_locked'
	JOIN scope s ON (s.last_month || '-01')::date + interval '1 month - 1 day' BETWEEN r.from_on AND r.to_on
), leaves AS (
	SELECT b.*, a.class, a.class='asset' AND a.taxpayer_level AS receivable,
		a.code=ANY($4::text[]) AS allowance, a.code IN (SELECT code FROM approved_cash) AS cash,
		-- Interim periods still carry their surplus on nominal accounts.
		a.class IN ('net_assets','revenue','expense') AS equity
	FROM balances b JOIN ledger_account a USING (code) WHERE a.leaf
)`

const positionQuery = closedStatementBalances + `, figures AS (
	SELECT f.name, '' AS tax_type, coalesce(sum(f.amount),0) AS amount,
		coalesce(array_agg(l.code ORDER BY l.code COLLATE "C") FILTER (WHERE f.amount<>0),'{}') AS accounts
	FROM scope s LEFT JOIN leaves l ON true
	CROSS JOIN LATERAL (VALUES
		('assets', CASE WHEN l.class='asset' THEN l.balance END),
		('cash', CASE WHEN l.cash THEN l.balance END),
		('gross', CASE WHEN l.receivable THEN l.balance END),
		('allowance', CASE WHEN l.allowance THEN -l.balance END),
		('net', CASE WHEN l.receivable OR l.allowance THEN l.balance END),
		('liabilities', CASE WHEN l.class='liability' THEN -l.balance END),
		('opening', CASE WHEN l.equity THEN -l.opening END),
		('change', CASE WHEN l.equity THEN l.opening-l.balance END),
		('closing', CASE WHEN l.equity THEN -l.balance END)
	) AS f(name,amount)
	GROUP BY f.name
)` + closedStatementFigures

const closedStatementFigures = `
SELECT s.fiscal_year,s.last_month,s.closed,
	coalesce((SELECT journal_reference FROM period_seal p JOIN ledger_journal j ON j.id=p.last_journal_id
		WHERE p.period<=s.last_month ORDER BY p.period DESC LIMIT 1),''),
	f.name,f.tax_type,f.amount,f.accounts
FROM scope s CROSS JOIN figures f`

func (s ledgerReader) position(ctx context.Context, tx pgx.Tx, r ledgerRequest) (positionStatement, error) {
	report := positionStatement{}
	figures := map[string]*financialFigure{
		"assets": &report.Assets, "cash": &report.Cash,
		"gross": &report.GrossReceivables, "allowance": &report.ImpairmentAllowance, "net": &report.NetReceivables,
		"liabilities": &report.Liabilities, "opening": &report.OpeningNetAssets,
		"change": &report.ChangeInNetAssets, "closing": &report.NetAssets,
	}
	err := s.readClosedStatement(ctx, tx, r, positionQuery, &report.closedStatement, func(name, _ string) *financialFigure {
		return figures[name]
	})
	return report, err
}

func (s ledgerReader) readClosedStatement(ctx context.Context, tx pgx.Tx, r ledgerRequest, query string,
	report *closedStatement, figureFor func(name, taxType string) *financialFigure,
) error {
	report.Kind, report.Currency = r.statement, s.pack.Currency
	var allowances, cash, banks []string
	for _, rule := range s.pack.Accounting.PostingRules {
		if rule.Kind == impairmentKind {
			allowances = append(allowances, rule.Credit)
		}
	}
	for _, bank := range s.pack.Accounting.BankAccounts {
		cash = append(cash, bank.ChartAccount)
		banks = append(banks, bank.Code)
	}
	rows, err := tx.Query(ctx, query, r.key, periodTotals, r.period, allowances, cash, banks)
	if err != nil {
		return err
	}
	var name, taxType string
	var closed bool
	var minor int64
	var accounts []string
	_, err = pgx.ForEachRow(rows, []any{&report.FiscalYear, &report.Period, &closed, &report.CompleteThroughJournal,
		&name, &taxType, &minor, &accounts}, func() error {
		if !closed {
			return domain.NewConflict(domain.ReasonPeriodsNotClosed, periodPointer, "Close the selected fiscal year or month first.")
		}
		figure := figureFor(name, taxType)
		figure.Accounts = accounts
		return formatLedgerAmounts(s.pack, ledgerAmount{minor, &figure.Amount})
	})
	if err == nil && report.FiscalYear == 0 {
		return domain.ErrNotFound
	}
	return err
}
