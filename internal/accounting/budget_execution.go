package accounting

import (
	"context"
	"errors"
	"strconv"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/domain"
)

const executionKind = "budget_execution"

// BudgetExecution compares approved monthly targets with activity through one
// committed page of the period totals job.
type BudgetExecution struct {
	FiscalYear             int                   `json:"fiscal_year"`
	ThroughMonth           string                `json:"through_month"`
	BudgetVersion          int                   `json:"budget_version"`
	Currency               string                `json:"currency"`
	CompleteThroughJournal string                `json:"complete_through_journal"`
	Lines                  []BudgetExecutionLine `json:"lines"`
	Reconciliation         BudgetReconciliation  `json:"reconciliation"`
}

// BudgetExecutionLine preserves the approved amount and dimensions.
type BudgetExecutionLine struct {
	budgetLine
	AccruedRevenue  string `json:"accrued_revenue"`
	CashCollected   string `json:"cash_collected"`
	AccrualVariance string `json:"accrual_variance"`
	CashVariance    string `json:"cash_variance"`
}

// BudgetReconciliation explains the gap between accrual and cash for the
// reported months, counting a leaf only once even if its parent is budgeted.
type BudgetReconciliation struct {
	RecognisedNotCollected string `json:"recognised_not_collected"`
	CashForEarlierPeriods  string `json:"cash_for_earlier_periods"`
}

func (s ledgerReader) budgetExecution(ctx context.Context, tx pgx.Tx, r ledgerRequest) (BudgetExecution, error) {
	year, err := strconv.Atoi(r.key)
	var issues requestIssues
	if err != nil || year < 1 || year > 9999 {
		issues.add("/fiscal_year", domain.CodeInvalid, "Supply the fiscal ending year.")
		return BudgetExecution{}, issues
	}
	end, err := time.Parse(monthLayout, r.period)
	if err != nil || end.Year() < 1 || fiscalYear(end, s.pack.Accounting.Vouchers.FiscalYearStartMonth) != year {
		issues.add("/through_month", "month_outside_year", "Choose a month in this fiscal year as YYYY-MM.")
		return BudgetExecution{}, issues
	}
	// Freeze the approved version and the counted journal prefix together.
	if _, err := tx.Exec(ctx, "SET TRANSACTION ISOLATION LEVEL REPEATABLE READ"); err != nil {
		return BudgetExecution{}, err
	}
	report := BudgetExecution{FiscalYear: year, ThroughMonth: r.period, Currency: s.pack.Currency}
	var id, through int64
	var inScope bool
	err = tx.QueryRow(ctx, `SELECT b.request_id,b.version,r.office=$2,coalesce(j.id,0),coalesce(j.journal_reference,'')
		FROM revenue_budget b JOIN request r ON r.id=b.request_id
		LEFT JOIN ledger_journal j ON j.id=(
			SELECT id FROM ledger_journal WHERE posting_period <= $3 AND id <= (
				SELECT checkpoint::bigint FROM job_run WHERE kind=$4 AND checkpoint<>'' ORDER BY id DESC LIMIT 1
			) ORDER BY id DESC LIMIT 1
		)
		WHERE b.fiscal_year=$1 AND b.state='current'`, year, r.actor.Office, r.period, periodTotals).
		Scan(&id, &report.BudgetVersion, &inScope, &through, &report.CompleteThroughJournal)
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		return BudgetExecution{}, domain.NewConflict(domain.ReasonBudgetNotApproved, "/fiscal_year", "The fiscal year has no approved budget.")
	case err != nil:
		return BudgetExecution{}, err
	case !inScope:
		return BudgetExecution{}, domain.ErrNotFound
	}
	return s.executionLines(ctx, tx, report, id, through)
}

func (s ledgerReader) executionLines(ctx context.Context, tx pgx.Tx, report BudgetExecution, id, through int64) (BudgetExecution, error) {
	rows, err := tx.Query(ctx, executionQuery, id, report.ThroughMonth, through)
	if err != nil {
		return BudgetExecution{}, err
	}
	var open, earlier int64
	report.Lines, err = pgx.CollectRows(rows, func(row pgx.CollectableRow) (BudgetExecutionLine, error) {
		var line BudgetExecutionLine
		var amount, accrued, cash, accrualVariance, cashVariance int64
		if err := row.Scan(&line.Month, &line.TaxType, &line.Account, &line.Office, &amount, &accrued, &cash, &accrualVariance, &cashVariance, &open, &earlier); err != nil {
			return line, err
		}
		err := formatReportAmounts(s.pack, reportAmount{amount, &line.Amount}, reportAmount{accrued, &line.AccruedRevenue},
			reportAmount{cash, &line.CashCollected}, reportAmount{accrualVariance, &line.AccrualVariance}, reportAmount{cashVariance, &line.CashVariance})
		return line, err
	})
	if err != nil {
		return BudgetExecution{}, err
	}
	err = formatReportAmounts(s.pack, reportAmount{open, &report.Reconciliation.RecognisedNotCollected},
		reportAmount{earlier, &report.Reconciliation.CashForEarlierPeriods})
	return report, err
}
