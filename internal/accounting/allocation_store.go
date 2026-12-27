package accounting

import (
	"context"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/accounting/allocation"
	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/domain"
)

type advanceCredit struct {
	id          int64
	effectiveOn string
	available   domain.Money
}

// Advance credits are matched by the period they were earmarked for, not by
// the account's other debt.
func advanceCredits(ctx context.Context, tx pgx.Tx, pack *countrypack.Pack, a advanceApplication) ([]advanceCredit, error) {
	rows, err := tx.Query(ctx, `SELECT c.id,c.effective_on::text,b.available_minor
		FROM credit c JOIN credit_balance b ON b.credit_id=c.id
		WHERE c.account_id=$1 AND c.origin='advance' AND c.earmark IS NOT NULL
		  AND c.period_start=$2::text::date AND c.period_end=$3::text::date
		  AND b.available_minor>0 ORDER BY c.effective_on,c.id`,
		a.accountID, a.periodStart, a.periodEnd)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (advanceCredit, error) {
		var c advanceCredit
		var minor int64
		if err := row.Scan(&c.id, &c.effectiveOn, &minor); err != nil {
			return c, err
		}
		m, err := domain.NewMoney(pack.Currency, pack.FractionalDigits, minor)
		c.available = m
		return c, err
	})
}

// A4k owns hold storage. An account-wide hold blocks every liability.
// Once the table exists, any error reading it aborts the posting.
func (a *allocationPosting) collectionHolds(ctx context.Context) ([]int64, error) {
	var installed bool
	err := a.tx.QueryRow(ctx, "SELECT to_regclass('accounting.hold') IS NOT NULL").Scan(&installed)
	if err != nil || !installed {
		return nil, err
	}
	rows, err := a.tx.Query(ctx, `SELECT coalesce(liability_id,0) FROM accounting.hold
		WHERE account_id=$1 AND state='active' AND stops_collection
		AND effective_from <= $2 AND (effective_to IS NULL OR effective_to > $2)`, a.grant.Credit.AccountID, a.journal.RecordedAt)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowTo[int64])
}

func (a *allocationPosting) openComponents(ctx context.Context) ([]allocation.Component, map[string]int64, error) {
	var held []int64
	var err error
	if a.liabilityID == 0 {
		held, err = a.collectionHolds(ctx)
		if err != nil {
			return nil, nil, err
		}
	}
	rows, err := a.tx.Query(ctx, `SELECT l.id,l.liability_reference,l.origin,l.period_start::text,l.period_end::text,
		(SELECT due_on::text FROM liability_due_date WHERE liability_id=l.id ORDER BY recorded_at DESC,id DESC LIMIT 1),
		b.component,b.debit_minor-b.credit_minor
		FROM liability l JOIN liability_balance b ON b.liability_id=l.id
		WHERE l.account_id=$1 AND b.debit_minor>b.credit_minor
		AND ($3::bigint=0 OR l.id=$3)
		AND NOT EXISTS (SELECT FROM unnest($2::bigint[]) held(id) WHERE held.id IN (0,l.id))`,
		a.grant.Credit.AccountID, held, a.liabilityID)
	if err != nil {
		return nil, nil, err
	}
	ids := make(map[string]int64)
	open, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (allocation.Component, error) {
		c := allocation.Component{TaxType: a.grant.TaxType}
		var id, minor int64
		if err := row.Scan(&id, &c.LiabilityReference, &c.LiabilityType, &c.PeriodStart, &c.PeriodEnd, &c.DueDate, &c.Code, &minor); err != nil {
			return c, err
		}
		ids[c.LiabilityReference] = id
		pack := a.poster.pack
		var err error
		c.Open, err = domain.NewMoney(pack.Currency, pack.FractionalDigits, minor)
		return c, err
	})
	return open, ids, err
}

func (a *allocationPosting) record(ctx context.Context, entryID int64, parts []postingPart) error {
	var batch pgx.Batch
	for _, part := range parts {
		batch.Queue(`INSERT INTO allocation (entry_id,credit_id,liability_id,component,amount_minor,policy)
			VALUES ($1,$2,$3,$4,$5,$6)`, entryID, part.Debit.CreditID, part.Credit.LiabilityID, part.Component,
			part.Amount.MinorUnits(), a.poster.pack.Accounting.Allocation)
	}
	return a.tx.SendBatch(ctx, &batch).Close()
}

type settlementChange struct {
	reference, previous, next string
	revision                  int
}

// Recompute once per touched liability from all components, including any
// component left untouched by this credit. The line triggers have run.
func updateSettlements(ctx context.Context, tx pgx.Tx, entryID int64) ([]settlementChange, error) {
	rows, err := tx.Query(ctx, `WITH touched AS (
		SELECT DISTINCT l.id,l.revision FROM allocation a JOIN liability l ON l.id=a.liability_id
		WHERE a.entry_id=$1
	)
	UPDATE liability l SET revision=l.revision+1, settlement=CASE WHEN EXISTS (
		SELECT FROM liability_balance WHERE liability_id=l.id AND debit_minor>credit_minor
	) THEN 'part_settled' ELSE 'settled' END
	FROM touched t WHERE l.id=t.id AND l.revision=t.revision
	RETURNING l.liability_reference,old.settlement,l.settlement,l.revision`, entryID)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, scanSettlementChange)
}

func scanSettlementChange(row pgx.CollectableRow) (settlementChange, error) {
	var c settlementChange
	err := row.Scan(&c.reference, &c.previous, &c.next, &c.revision)
	return c, err
}
