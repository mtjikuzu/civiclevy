package accounting

import (
	"context"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/paymentcontract"
)

// ReportRefund identifies one payable. Its age stops at disbursement and
// its interest is the amount actually credited, including prior months.
type ReportRefund struct {
	Reference     string `json:"refund_reference"`
	AgeDays       int    `json:"age_days"`
	BeyondLimit   bool   `json:"beyond_limit"`
	DelayInterest string `json:"delay_interest"`
}

const refundPolicySection = "refund_policy"

// Pin the band definitions and limit alongside the classified rows, even
// when a later edition is active by the time the report is read.
type refundReportPolicy struct {
	Bands []ReportAgeBand `json:"bands"`
	Limit int             `json:"limit"`
	Month string          `json:"month"`
}

// Count one side of each refund entry. Approval spends reserved credits,
// interest transfers the new grant, and disbursement debits the payable.
// The voucher, grant and payment instruction identify the same refund
// without parsing business references or relying on today's payable state.
const refundReportQuery = `WITH movements AS (
	SELECT coalesce(r.payload->>'refund_reference', c.origin_reference, i.reference, o.refund_reference) AS reference,
		(j.recorded_at AT TIME ZONE $2)::date AS day, l.amount_minor,
		r.id IS NOT NULL AS approval, c.id IS NOT NULL AS interest,
		i.reference IS NOT NULL AS paid, o.refund_reference IS NOT NULL AS agency_offset
	FROM ledger_entry e
	JOIN ledger_journal j ON j.id=e.journal_id
	JOIN ledger_line l ON l.entry_id=e.id AND l.side='debit'
	LEFT JOIN request r ON r.voucher_number=j.voucher_number AND r.kind='refund'
	LEFT JOIN credit c ON c.id=l.credit_id AND c.origin='refund_interest'
	LEFT JOIN instruction i ON i.journal_id=j.id AND i.source=e.source AND i.message='refund_disbursed'
	LEFT JOIN refund_agency_offset o ON o.journal_id=j.id
	WHERE e.source=$3 AND e.kind IN ('refund','refund_agency_offset') AND j.recorded_at <= $1
), totals AS (
	SELECT reference, min(day) FILTER (WHERE approval) AS raised_on,
		max(day) FILTER (WHERE paid) AS settled_on,
		sum(CASE WHEN paid OR agency_offset THEN -amount_minor ELSE amount_minor END) AS outstanding,
		coalesce(sum(amount_minor) FILTER (WHERE interest),0) AS credited,
		coalesce(sum(amount_minor) FILTER (WHERE NOT paid AND NOT agency_offset AND to_char(day,'YYYY-MM')=$4),0) AS raised,
		coalesce(sum(amount_minor) FILTER (WHERE paid AND to_char(day,'YYYY-MM')=$4),0) AS settled
	FROM movements GROUP BY reference
)
SELECT t.reference, a.tax_type, coalesce(t.settled_on, ($1 AT TIME ZONE $2)::date) - t.raised_on,
	t.outstanding, t.credited, t.raised, t.settled
FROM totals t JOIN refund_payable f ON f.refund_reference=t.reference
JOIN taxpayer_account a ON a.id=f.account_id
WHERE t.outstanding <> 0 OR t.raised <> 0 OR t.settled <> 0
ORDER BY a.tax_type, t.raised_on, t.reference`

// Flow belongs to the month of the last ended day, so the first run of a
// new month still reports settlements recorded on the previous day.
func (r ReportSnapshots) publishRefundReport(ctx context.Context, tx pgx.Tx, cutoff time.Time, month string) error {
	rows, err := tx.Query(ctx, refundReportQuery, cutoff, r.Pack.Timezone, paymentcontract.Source, month)
	if err != nil {
		return err
	}
	defer rows.Close()
	policy := refundReportPolicy{
		Bands: reportAgeBands(r.Pack.Accounting.Reports.RefundAgeBands),
		Limit: r.Pack.Accounting.Refunds.AgeLimitDays, Month: month,
	}
	out := []reportRow{{Section: refundPolicySection, Policy: &policy}}
	for rows.Next() {
		var refund ReportRefund
		var taxType string
		var open, credited, raised, settled int64
		if err := rows.Scan(&refund.Reference, &taxType, &refund.AgeDays, &open, &credited, &raised, &settled); err != nil {
			return err
		}
		refund.DelayInterest, err = reportAmount(r.Pack, credited)
		if err != nil {
			return err
		}
		refund.BeyondLimit = refund.AgeDays > policy.Limit
		band := reportBandCode(refund.AgeDays, r.Pack.Accounting.Reports.RefundAgeBands)
		row := reportRow{TaxType: taxType, AgeBand: band, Category: "open", Refund: &refund}
		if open != 0 {
			row.Section, row.AmountMinor = reportStockSection, open
			out = append(out, row)
		} else {
			row.Category = "settled"
		}
		if raised != 0 || settled != 0 {
			row.Section, row.AmountMinor = reportFlowSection, 0
			row.RaisedMinor, row.ClearedMinor = raised, settled
			out = append(out, row)
		}
	}
	if err := rows.Err(); err != nil {
		return err
	}
	_, err = tx.Exec(ctx, `INSERT INTO report_snapshot (kind,cutoff,state,pack_version,rows,built_at)
		VALUES ($1,$2,'complete',$3,$4,$5)`, refundKind, cutoff, r.Pack.Edition, out, r.Clock.Now())
	return err
}
