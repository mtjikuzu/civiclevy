package accounting

import "context"

func (p *refundInterestPosting) lockPayable(ctx context.Context) error {
	return p.tx.QueryRow(ctx, `SELECT f.account_id,a.tax_type,a.taxpayer_reference,
		f.amount_minor-f.interest_minor,f.interest_minor,f.delay_days,f.interest_from,f.revision
		FROM refund_payable f JOIN taxpayer_account a ON a.id=f.account_id
		WHERE f.refund_reference=$1 AND f.state='raised' FOR UPDATE OF f`, p.reference).
		Scan(&p.accountID, &p.taxType, &p.taxpayer, &p.principal, &p.posted, &p.previousDays, &p.from, &p.revision)
}

// creditedThisYear totals interest already granted to the taxpayer across
// its accounts in the calendar year selected by effective_on.
func (p refundInterestPosting) creditedThisYear(ctx context.Context, year int) (int64, error) {
	var total int64
	err := p.tx.QueryRow(ctx, `SELECT coalesce(sum(b.granted_minor),0)::bigint
		FROM credit c JOIN credit_balance b ON b.credit_id=c.id
		JOIN taxpayer_account a ON a.id=c.account_id
		WHERE a.taxpayer_reference=$1 AND c.origin='refund_interest'
		  AND date_part('year', c.effective_on)::int=$2`, p.taxpayer, year).Scan(&total)
	return total, err
}

func (p refundInterestPosting) grant(ctx context.Context, day string) (postingTarget, error) {
	target := postingTarget{AccountID: p.accountID}
	err := p.tx.QueryRow(ctx, `INSERT INTO credit(account_id,origin,origin_reference,effective_on)
		VALUES ($1,'refund_interest',$2,$3::text::date) RETURNING id`, p.accountID, p.reference, day).Scan(&target.CreditID)
	return target, err
}

func (p refundInterestPosting) update(ctx context.Context, due int64) error {
	tag, err := p.tx.Exec(ctx, `UPDATE refund_payable SET amount_minor=amount_minor-interest_minor+$1,
		interest_minor=$1,delay_days=$2,interest_from=$3,revision=revision+1
		WHERE refund_reference=$4 AND revision=$5 AND state='raised'`, due, p.days, p.from, p.reference, p.revision)
	if err == nil && tag.RowsAffected() != 1 {
		return revisionConflict()
	}
	return err
}

func (p refundInterestPosting) recordIntervals(ctx context.Context, revision int) error {
	for i, row := range p.intervals {
		if _, err := p.tx.Exec(ctx, `INSERT INTO refund_interest_interval
			(refund_reference,revision,position,from_day,to_day)
			VALUES ($1,$2,$3,$4::date,$5::date)`,
			p.reference, revision, i+1, row.From, row.To); err != nil {
			return err
		}
	}
	return nil
}
