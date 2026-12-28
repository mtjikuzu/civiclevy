package accounting

import (
	"context"
	"errors"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/accounting/allocation"
)

// setOffPlanComponents is the ordinary collectable reading with the plan hold
// lifted for the instalment liabilities of active plans. Other collection
// holds still stop them, and ordinary debts keep the plan hold.
var setOffPlanComponents = strings.Replace(allocatableComponents,
	"AND h.stops_collection",
	`AND h.stops_collection AND NOT (h.kind='plan' AND l.origin='plan'
		AND h.hold_reference=l.origin_reference AND EXISTS (SELECT FROM plan_marker m
			WHERE m.account_id=l.account_id AND m.plan_reference=l.origin_reference AND m.state='active'))`, 1)

func previousSetOff(ctx context.Context, tx pgx.Tx, refund int64) (string, bool, error) {
	var child string
	err := tx.QueryRow(ctx, `SELECT coalesce(r.request_reference,'') FROM refund_set_off s
		LEFT JOIN request r ON r.id=s.child_id WHERE s.refund_id=$1`, refund).Scan(&child)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", false, nil
	}
	return child, err == nil, err
}

func (p *refundApproval) insertPayable(ctx context.Context) error {
	_, err := p.tx.Exec(ctx, `INSERT INTO refund_payable (refund_reference,account_id,amount_minor)
		VALUES ($1,$2,$3)`, p.reference, p.credits[0].accountID, p.plan.Residual.MinorUnits())
	return err
}

func (p *refundApproval) recordResult(ctx context.Context, next string) error {
	tag, err := p.tx.Exec(ctx, `UPDATE request SET voucher_number=$1,state=$2,revision=revision+1
		WHERE id=$3 AND state=$4 AND revision=$5`, p.ready.VoucherNumber, next, p.root.id, p.root.state, p.root.revision)
	if err != nil {
		return err
	}
	if tag.RowsAffected() != 1 {
		return revisionConflict()
	}
	_, err = p.tx.Exec(ctx, `INSERT INTO refund_set_off (refund_id,child_id,checked_at)
		VALUES ($1,NULLIF($2::bigint,0),$3)`, p.root.id, p.child.id, p.poster.clock.Now())
	return err
}

// Take the same locks in the same order as journal posting. A separate
// statement reads balances after any posting we waited for has committed.
func (p *refundApproval) lockAccounts(ctx context.Context) ([]int64, error) {
	rows, err := p.tx.Query(ctx, `SELECT id FROM taxpayer_account WHERE taxpayer_reference=$1 AND currency=$2
		ORDER BY account_reference COLLATE "C" FOR NO KEY UPDATE`, p.root.taxpayer, p.poster.pack.Currency)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowTo[int64])
}

type setOffTarget struct {
	taxType string
	credit  postingTarget
}

func (p *refundApproval) debts(ctx context.Context, ids []int64, tailFirst bool) ([]allocation.Component, map[string]setOffTarget, error) {
	components, planFilter := allocatableComponents, ""
	if tailFirst {
		components = setOffPlanComponents
		planFilter = ` AND (l.origin<>'plan' OR EXISTS (SELECT FROM plan_marker m
			WHERE m.account_id=l.account_id AND m.plan_reference=l.origin_reference AND m.state='active'))`
	}
	rows, err := p.tx.Query(ctx, `SELECT a.id,a.account_reference,a.tax_type,l.id,l.liability_reference,l.origin,
		l.period_start::text,l.period_end::text,
		(SELECT due_on::text FROM liability_due_date WHERE liability_id=l.id ORDER BY recorded_at DESC,id DESC LIMIT 1),
		b.component,b.available
		FROM liability l `+components+`
		JOIN taxpayer_account a ON a.id=l.account_id
		WHERE l.account_id=ANY($2) AND b.available>0 AND NOT holds.blocked`+planFilter, p.poster.clock.Now(), ids)
	if err != nil {
		return nil, nil, err
	}
	targets := make(map[string]setOffTarget)
	open, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (allocation.Component, error) {
		var c allocation.Component
		var credit postingTarget
		var minor int64
		if err := row.Scan(&credit.AccountID, &c.AccountReference, &c.TaxType, &credit.LiabilityID,
			&c.LiabilityReference, &c.LiabilityType, &c.PeriodStart, &c.PeriodEnd, &c.DueDate, &c.Code, &minor); err != nil {
			return c, err
		}
		targets[c.LiabilityReference] = setOffTarget{c.TaxType, credit}
		var err error
		c.Open, err = packMoney(p.poster.pack, minor)
		return c, err
	})
	return open, targets, err
}

// The pack can exclude a hold even when it allows ordinary collection.
func (p *refundApproval) holds(ctx context.Context, ids []int64) ([]allocation.Hold, error) {
	rows, err := p.tx.Query(ctx, `SELECT l.liability_reference,h.kind,h.hold_reference
		FROM accounting.hold h JOIN liability l ON l.account_id=h.account_id
		AND (h.liability_id IS NULL OR h.liability_id=l.id)
		WHERE h.account_id=ANY($1) AND h.credit_id IS NULL AND h.effective_from<=$2
		AND (h.effective_to IS NULL OR h.effective_to>$2)`, ids, p.poster.clock.Now())
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowToStructByPos[allocation.Hold])
}

func (p *refundApproval) startChild(ctx context.Context, spend int64) error {
	requests := Requests{pack: p.poster.pack}
	voucher, err := requests.submissionVoucher(ctx, p.tx, Request{Kind: setOffKind}, p.poster.clock.Now())
	if err != nil {
		return err
	}
	p.childVoucher = voucher
	err = p.tx.QueryRow(ctx, `INSERT INTO request
		(kind, taxpayer_reference, office, parent_request_id, payload, amount_minor, maker, state, voucher_number)
		VALUES ('set_off',$1,$2,$3,$4,$5,$6,'approved',$7)
		RETURNING id,request_reference,state,revision`, p.root.taxpayer, p.root.office, p.root.id,
		map[string]string{"refund_reference": p.reference, "account_reference": p.root.account},
		spend, accountingSource, voucher).Scan(&p.child.id, &p.child.reference, &p.child.state, &p.child.revision)
	if err != nil {
		return err
	}
	return p.history(ctx, "", approvedState, 1)
}
