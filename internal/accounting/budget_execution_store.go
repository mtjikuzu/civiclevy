package accounting

// resolveEntries writes all debits, then their credits in the same order.
// Pair by position so equal amounts on different liabilities never cross.
// Only allocations of cash-backed credit count, net of their reversals.
const executionQuery = `WITH RECURSIVE lines AS (
	SELECT * FROM revenue_budget_line WHERE budget_id=$1 AND month <= $2
), tree(root,code) AS (
	SELECT DISTINCT ledger_account,ledger_account FROM lines
	UNION
	SELECT t.root,a.code FROM tree t JOIN ledger_account a ON a.parent=t.code
), targets AS (
	SELECT DISTINCT l.month,l.tax_type,l.office,t.code
	FROM lines l JOIN tree t ON t.root=l.ledger_account
	JOIN ledger_account a ON a.code=t.code AND a.leaf
), parts AS NOT MATERIALIZED (
	SELECT j.posting_period AS month,e.kind,l.ledger_account AS code,l.tax_type,l.component,
		l.liability_id,other.liability_id AS recognised_liability,other.account_id,other.credit_id,
		CASE l.side WHEN 'credit' THEN l.amount_minor ELSE -l.amount_minor END AS amount
	FROM ledger_journal j JOIN ledger_entry e ON e.journal_id=j.id
	JOIN ledger_line l ON l.entry_id=e.id
	JOIN ledger_line other ON other.entry_id=e.id AND other.line_no=l.line_no +
		CASE l.side WHEN 'debit' THEN 1 ELSE -1 END *
		(SELECT max(line_no)/2 FROM ledger_line WHERE entry_id=e.id)
	WHERE j.id <= $3 AND j.posting_period <= $2 AND l.tax_type IN (SELECT tax_type FROM targets)
), allocations AS (
	SELECT p.month,p.liability_id,p.component,p.amount
	FROM parts p JOIN credit c ON c.id=p.credit_id
	WHERE p.kind IN ('allocation','allocation_reversal') AND p.liability_id IS NOT NULL
		AND p.month IN (SELECT month FROM targets)
		AND c.origin IN ('payment','advance','suspense_clearance')
), revenue AS (
	-- Also retain earlier recognition for components collected in these months.
	SELECT p.month,p.tax_type,p.code,v.office,p.recognised_liability AS liability_id,p.component,p.amount
	FROM parts p LEFT JOIN taxpayer_account a ON a.id=p.account_id
	LEFT JOIN registration_view v ON v.registration_reference=a.registration_reference
		AND v.taxpayer_reference=a.taxpayer_reference AND v.tax_type=a.tax_type
	WHERE p.code IN (SELECT code FROM targets)
		AND (p.month IN (SELECT month FROM targets)
			OR p.recognised_liability IN (SELECT liability_id FROM allocations))
), origins AS (
	-- Multiple postings for one liability component must not multiply cash.
	SELECT DISTINCT ON (r.liability_id,r.component) r.* FROM revenue r
	WHERE liability_id IN (SELECT liability_id FROM allocations) AND amount>0
	ORDER BY liability_id,component,month,code
), collected AS (
	SELECT a.month,o.tax_type,o.code,o.office,sum(a.amount) AS cash,
		sum(a.amount) FILTER (WHERE o.month<a.month AND t.month IS NULL) AS earlier
	FROM allocations a JOIN origins o USING (liability_id,component)
	LEFT JOIN targets t ON t.month=o.month AND t.tax_type=o.tax_type AND t.code=o.code AND t.office=o.office
	GROUP BY a.month,o.tax_type,o.code,o.office
), office_totals AS (
	SELECT month,tax_type,code,office,sum(amount) AS amount FROM revenue
	WHERE month IN (SELECT month FROM targets)
	GROUP BY month,tax_type,code,office
), accrued AS (
	-- Period totals span offices. Remove the movements outside this office,
	-- including those without a registration, at the same checkpoint.
	SELECT t.month,t.tax_type,t.code,t.office,coalesce(p.credit_minor-p.debit_minor,0) -
		coalesce(sum(r.amount) FILTER (WHERE r.office IS DISTINCT FROM t.office),0) AS accrual
	FROM targets t LEFT JOIN period_total p
		ON p.period=t.month AND p.ledger_account=t.code AND p.tax_type=t.tax_type
	LEFT JOIN office_totals r ON r.month=t.month AND r.tax_type=t.tax_type AND r.code=t.code
	GROUP BY t.month,t.tax_type,t.code,t.office,p.credit_minor,p.debit_minor
), actual AS (
	SELECT a.*,coalesce(c.cash,0) AS cash,coalesce(c.earlier,0) AS earlier
	FROM accrued a LEFT JOIN collected c USING (month,tax_type,code,office)
), amounts AS (
	SELECT l.line_no,sum(a.accrual) AS accrued,sum(a.cash) AS cash
	FROM lines l JOIN tree t ON t.root=l.ledger_account
	JOIN actual a ON a.code=t.code AND a.month=l.month AND a.tax_type=l.tax_type AND a.office=l.office
	GROUP BY l.line_no
)
SELECT l.month,l.tax_type,l.ledger_account,l.office,l.amount_minor,a.accrued,a.cash,
	l.amount_minor-a.accrued,l.amount_minor-a.cash,
	(SELECT sum(accrual-cash+earlier) FROM actual),(SELECT sum(earlier) FROM actual)
FROM lines l JOIN amounts a USING (line_no) ORDER BY l.month,l.line_no`
