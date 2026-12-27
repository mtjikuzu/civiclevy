package accounting

import (
	"context"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/domain"
)

// FinancialStatementsPath serves statements for a fiscal ending year.
const FinancialStatementsPath = FiscalYearPath + "/financial-statements"

const (
	financialStatementKind = "financial_statement"
	performanceKind        = "performance"
	positionKind           = "position"
	cashFlowKind           = "cash_flow"
)

var errStatementKind = errors.New("statement_kind_unknown")

type performanceStatement struct {
	Kind                   string            `json:"kind"`
	FiscalYear             int               `json:"fiscal_year"`
	Period                 string            `json:"period,omitempty"`
	Currency               string            `json:"currency"`
	Provisional            bool              `json:"provisional"`
	CompleteThroughJournal string            `json:"complete_through_journal"`
	Revenue                financialFigure   `json:"revenue"`
	Expenses               financialFigure   `json:"expenses"`
	Surplus                financialFigure   `json:"surplus"`
	Lines                  []performanceLine `json:"lines"`
}

type financialFigure struct {
	Amount   string   `json:"amount"`
	Accounts []string `json:"accounts"`
}

type performanceLine struct {
	Class string `json:"class"`
	Code  string `json:"code"`
	Name  string `json:"name"`
	Level int    `json:"level"`
	financialFigure
}

// Read the trial balance movements and their checkpoint together. The final
// vote locks the year before the totals worker counts its closing journal.
// Remove that journal only once it is in the projection.
const performanceQuery = `WITH RECURSIVE ` + trialProgress + `, months AS (
	SELECT period, fiscal_year, state FROM accounting_period
	WHERE fiscal_year::text=$1 AND ($3='' OR period=$3)
), scope AS (
	SELECT m.fiscal_year, y.closing_journal_id,
		CASE WHEN $3='' THEN y.closing_journal_id IS NULL ELSE bool_or(m.state<>'closed') END AS provisional,
		coalesce((SELECT j.journal_reference FROM ledger_journal j JOIN months p ON p.period=j.posting_period
			WHERE j.id <= (SELECT counted FROM progress) AND j.id IS DISTINCT FROM y.closing_journal_id
			ORDER BY j.id DESC LIMIT 1), '') AS through
	FROM months m LEFT JOIN fiscal_year_close y USING (fiscal_year)
	GROUP BY m.fiscal_year, y.closing_journal_id
), movements AS (
	SELECT t.ledger_account, t.credit_minor-t.debit_minor AS net
	FROM period_total t JOIN months USING (period)
	UNION ALL
	SELECT l.ledger_account, CASE l.side WHEN 'credit' THEN -l.amount_minor ELSE l.amount_minor END
	FROM scope s JOIN ledger_journal j ON j.id=s.closing_journal_id
	JOIN months m ON m.period=j.posting_period
	JOIN ledger_entry e ON e.journal_id=j.id JOIN ledger_line l ON l.entry_id=e.id
	WHERE j.id <= (SELECT counted FROM progress)
), leaves AS (
	SELECT a.code, a.parent, a.class, sum(m.net) AS net
	FROM movements m JOIN ledger_account a ON a.code=m.ledger_account
	WHERE a.leaf AND a.class IN ('revenue','expense')
	GROUP BY a.code, a.parent, a.class HAVING sum(m.net)<>0
), tree AS (
	SELECT code, parent, class, code AS leaf, net FROM leaves
	UNION ALL
	SELECT a.code, a.parent, a.class, t.leaf, t.net
	FROM tree t JOIN ledger_account a ON a.code=t.parent AND a.class=t.class
),
-- Chart rows roll up through same-class ancestors. The three level-zero
-- summaries use only leaves, so no subtotal enters the result twice.
figures AS (
	SELECT t.class, a.code, a.name, a.level, t.leaf, t.net
	FROM tree t JOIN ledger_account a USING (code)
	UNION ALL
	SELECT c.class, '', '', 0, l.code, l.net
	FROM (VALUES ('revenue'),('expense'),('surplus')) c(class)
	LEFT JOIN leaves l ON c.class=l.class OR c.class='surplus'
)
SELECT s.fiscal_year, s.provisional, s.through, f.class, f.code, f.name, f.level,
	coalesce(sum(CASE f.class WHEN 'expense' THEN -f.net ELSE f.net END),0),
	coalesce(array_agg(f.leaf ORDER BY f.leaf COLLATE "C") FILTER (WHERE f.leaf IS NOT NULL), '{}')
FROM scope s CROSS JOIN figures f
GROUP BY s.fiscal_year, s.provisional, s.through, f.class, f.code, f.name, f.level
ORDER BY f.level, f.code COLLATE "C"`

func (s ledgerReader) financialStatement(ctx context.Context, tx pgx.Tx, r ledgerRequest) (any, error) {
	if r.statement != performanceKind && r.statement != positionKind && r.statement != cashFlowKind {
		return nil, errStatementKind
	}
	if r.period != "" {
		if month, err := time.Parse(monthLayout, r.period); err != nil || month.Year() == 0 {
			return nil, errInvalidPeriod
		}
	}
	switch r.statement {
	case cashFlowKind:
		return s.cashFlow(ctx, tx, r)
	case positionKind:
		return s.position(ctx, tx, r)
	}
	return s.performance(ctx, tx, r)
}

func (s ledgerReader) performance(ctx context.Context, tx pgx.Tx, r ledgerRequest) (performanceStatement, error) {
	rows, err := tx.Query(ctx, performanceQuery, r.key, periodTotals, r.period)
	if err != nil {
		return performanceStatement{}, err
	}
	defer rows.Close()
	report := performanceStatement{Kind: r.statement, Period: r.period, Currency: s.pack.Currency, Lines: []performanceLine{}}
	for rows.Next() {
		var line performanceLine
		var minor int64
		if err := rows.Scan(&report.FiscalYear, &report.Provisional, &report.CompleteThroughJournal,
			&line.Class, &line.Code, &line.Name, &line.Level, &minor, &line.Accounts); err != nil {
			return performanceStatement{}, err
		}
		if err := formatLedgerAmounts(s.pack, ledgerAmount{minor, &line.Amount}); err != nil {
			return performanceStatement{}, err
		}
		report.add(line)
	}
	if err := rows.Err(); err != nil {
		return performanceStatement{}, err
	}
	if report.FiscalYear == 0 {
		return performanceStatement{}, domain.ErrNotFound
	}
	return report, nil
}

func (r *performanceStatement) add(line performanceLine) {
	if line.Level > 0 {
		r.Lines = append(r.Lines, line)
		return
	}
	switch line.Class {
	case "revenue":
		r.Revenue = line.financialFigure
	case "expense":
		r.Expenses = line.financialFigure
	case "surplus":
		r.Surplus = line.financialFigure
	}
}
