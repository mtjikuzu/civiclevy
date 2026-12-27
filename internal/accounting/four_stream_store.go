package accounting

// Compare tax movements in the week they were posted, even if their due
// dates fall elsewhere. Cash and bank use the effective and value days.
// Union the two sides before grouping so missing evidence on either side
// still produces a total. PostgreSQL sums bigint values as exact numeric.
const weeklyDifferences = `WITH week AS (
	SELECT as_of-6 AS first_day, as_of AS last_day, cutoff, params
	FROM job_run WHERE id=$1
), banks AS (
	SELECT b.code, b."chartAccount" AS account, b.purpose
	FROM week, jsonb_to_recordset(params->'banks') AS b(code text, "chartAccount" text, purpose text)
), posted AS (
	SELECT e.id, e.kind, e.reverses_entry_id
	FROM week w JOIN ledger_journal j
	  ON j.recorded_at >= (w.first_day::timestamp AT TIME ZONE (w.params->>'zone'))
	 AND j.recorded_at < ((w.last_day+1)::timestamp AT TIME ZONE (w.params->>'zone'))
	 AND j.recorded_at <= w.cutoff
	JOIN ledger_entry e ON e.journal_id=j.id
	WHERE e.kind IN ('assessment','payment','payment_reversal','refund','refund_reversal')
), cash AS (
	SELECT b.code, l.bank_account, b.purpose,
		CASE l.side WHEN 'debit' THEN l.amount_minor ELSE -l.amount_minor END AS amount
	FROM banks b JOIN ledger_line l ON l.ledger_account=b.account
	JOIN ledger_entry e ON e.id=l.entry_id
	JOIN ledger_journal j ON j.id=e.journal_id
	CROSS JOIN week w
	WHERE e.effective_on BETWEEN w.first_day AND w.last_day AND j.recorded_at <= w.cutoff
), movements(stream,subject,expected,found) AS (
	-- Only positive assessments debit tax receivable. Nil and credit
	-- assessments, reversals and adjustments are not new debits.
	SELECT 'assessments', t.tax_type, a.amount_minor, 0
	FROM posted e JOIN assessment a ON a.entry_id=e.id
	JOIN liability d ON d.id=a.liability_id JOIN taxpayer_account t ON t.id=d.account_id
	WHERE e.kind='assessment' AND a.amount_minor>0
	UNION ALL
	SELECT 'assessments', t.tax_type, 0, l.amount_minor
	FROM posted e JOIN ledger_line l ON l.entry_id=e.id
	JOIN taxpayer_account t ON t.id=l.account_id CROSS JOIN week w
	WHERE e.kind='assessment' AND l.side='debit' AND (w.params->'receivable') ? l.ledger_account
	UNION ALL
	-- A reversed payment retains its original receipt. Suspense receipts
	-- have no credit grant and do not enter this comparison.
	SELECT 'receipts_refunds', t.tax_type,
		CASE e.kind WHEN 'payment' THEN r.amount_minor ELSE -r.amount_minor END, 0
	FROM posted e JOIN receipt r ON r.entry_id=coalesce(e.reverses_entry_id,e.id)
	JOIN credit c ON c.id=r.credit_id JOIN taxpayer_account t ON t.id=c.account_id
	WHERE e.kind IN ('payment','payment_reversal')
	UNION ALL
	-- Raising a payable consumes taxpayer credit. Paying it out affects
	-- cash only. A return to credit has the opposite sign.
	SELECT 'receipts_refunds', l.tax_type,
		CASE l.side WHEN 'credit' THEN -l.amount_minor ELSE l.amount_minor END, 0
	FROM posted e JOIN ledger_line l ON l.entry_id=e.id CROSS JOIN week w
	WHERE e.kind IN ('refund','refund_reversal') AND (w.params->'payable') ? l.ledger_account
	  AND NOT EXISTS (SELECT FROM ledger_line p JOIN banks b ON b.account=p.ledger_account WHERE p.entry_id=e.id)
	UNION ALL
	SELECT 'receipts_refunds', t.tax_type, 0,
		CASE l.side WHEN 'credit' THEN l.amount_minor ELSE -l.amount_minor END
	FROM posted e JOIN ledger_line l ON l.entry_id=e.id
	JOIN taxpayer_account t ON t.id=l.account_id CROSS JOIN week w
	WHERE e.kind IN ('payment','payment_reversal','refund','refund_reversal')
	  AND (w.params->'taxpayer_credit') ? l.ledger_account
	UNION ALL
	-- A payment can tag both legs with its bank. Only the cash leg
	-- belongs to the cash journal. Compare its tag to the chart mapping.
	SELECT 'cash', bank_account, amount, 0 FROM cash WHERE bank_account<>''
	UNION ALL
	SELECT 'cash', code, 0, amount FROM cash
	UNION ALL
	SELECT 'bank_statement', code, amount, 0 FROM cash WHERE purpose<>'cash_on_hand'
	UNION ALL
	-- A notification may own a line before its booked statement arrives.
	-- Join by sequence and count either the batch or its details once.
	SELECT 'bank_statement', b.code, 0, l.amount_minor
	FROM banks b JOIN bank_statement s ON s.bank_account=b.code AND s.kind='statement'
	JOIN bank_statement_line l ON l.bank_account=b.code AND l.sequence_no=s.sequence_no
	CROSS JOIN week w
	WHERE b.purpose<>'cash_on_hand' AND l.value_on BETWEEN w.first_day AND w.last_day
	  AND s.id <= (w.params->>'statement')::bigint AND l.statement_id <= (w.params->>'statement')::bigint
	  AND NOT EXISTS (SELECT FROM bank_statement_line child WHERE child.parent_line_id=l.id
	    AND child.statement_id <= (w.params->>'statement')::bigint)
)
INSERT INTO reconciliation_difference (run_id,stream,subject,expected_minor,found_minor)
SELECT $1,stream,subject,sum(expected),sum(found) FROM movements
GROUP BY stream,subject HAVING sum(expected)<>sum(found)
ORDER BY stream,subject`
