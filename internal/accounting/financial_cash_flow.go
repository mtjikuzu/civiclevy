package accounting

import (
	"context"

	"github.com/jackc/pgx/v5"
)

type cashFlowStatement struct {
	closedStatement
	OpeningCash       financialFigure `json:"opening_cash"`
	Receipts          []cashReceipt   `json:"receipts"`
	RefundsPaid       financialFigure `json:"refunds_paid"`
	TouristRefunds    financialFigure `json:"tourist_refunds"`
	OtherCashVouchers financialFigure `json:"other_cash_vouchers"`
	NetFlows          financialFigure `json:"net_flows"`
	ClosingCash       financialFigure `json:"closing_cash"`
}

type cashReceipt struct {
	TaxType string `json:"tax_type"`
	financialFigure
}

// Use the same approved cash leaves and balances as position. Only the
// selected month's or year's lines need entry detail. Keep reversals with
// their original category and count each cash line once, even on transfers.
const cashFlowQuery = closedStatementBalances + `, flows AS (
	SELECT l.ledger_account AS code,
		CASE WHEN e.kind IN ('payment','payment_reversal') THEN 'payment'
			WHEN e.kind IN ('refund','refund_reversal') THEN 'refund'
			WHEN e.kind IN ('tourist_refund','tourist_refund_reversal') THEN 'tourist_refund'
			ELSE 'other' END AS name,
		CASE WHEN e.kind IN ('payment','payment_reversal') THEN l.tax_type ELSE '' END AS tax_type,
		sum(CASE l.side WHEN 'debit' THEN l.amount_minor ELSE -l.amount_minor END) AS amount
	FROM scope s JOIN ledger_journal j ON s.closed AND j.posting_period BETWEEN s.first_month AND s.last_month
	JOIN ledger_entry e ON e.journal_id=j.id JOIN ledger_line l ON l.entry_id=e.id
	JOIN leaves a ON a.cash AND a.code=l.ledger_account
	GROUP BY 1,2,3
), contributions AS (
	SELECT * FROM flows
	UNION ALL
	SELECT code,'net','',sum(amount) FROM flows GROUP BY code
	UNION ALL
	SELECT code,'opening','',opening FROM leaves WHERE cash
	UNION ALL
	SELECT code,'closing','',balance FROM leaves WHERE cash
), categories AS (
	VALUES ('opening'),('refund'),('tourist_refund'),('other'),('net'),('closing'),('payment')
), figures AS (
	SELECT c.name,coalesce(f.tax_type,'') AS tax_type,coalesce(sum(f.amount),0) AS amount,
		coalesce(array_agg(f.code ORDER BY f.code COLLATE "C") FILTER (WHERE f.amount<>0),'{}') AS accounts
	FROM categories c(name) LEFT JOIN contributions f ON f.name=c.name
	WHERE c.name<>'payment' OR f.code IS NOT NULL
	GROUP BY c.name,f.tax_type
)` + closedStatementFigures + ` ORDER BY f.tax_type COLLATE "C"`

func (s ledgerReader) cashFlow(ctx context.Context, tx pgx.Tx, r ledgerRequest) (cashFlowStatement, error) {
	report := cashFlowStatement{Receipts: []cashReceipt{}}
	figures := map[string]*financialFigure{
		"opening": &report.OpeningCash, refundKind: &report.RefundsPaid,
		TouristRefundKind: &report.TouristRefunds, "other": &report.OtherCashVouchers,
		"net": &report.NetFlows, "closing": &report.ClosingCash,
	}
	err := s.readClosedStatement(ctx, tx, r, cashFlowQuery, &report.closedStatement, func(name, taxType string) *financialFigure {
		if name == paymentKind {
			report.Receipts = append(report.Receipts, cashReceipt{TaxType: taxType})
			return &report.Receipts[len(report.Receipts)-1].financialFigure
		}
		return figures[name]
	})
	return report, err
}
