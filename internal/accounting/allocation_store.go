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

// Reserve a stated dispute once per liability, against principal first.
// An earmark only releases the dispute on its own target. Other collection
// holds still apply. The account lock serializes this read with placement.
const allocatableComponents = `
		CROSS JOIN LATERAL (
			SELECT coalesce(sum(h.amount_minor),0) AS disputed,
				coalesce(bool_or(h.kind <> 'dispute' OR h.amount_minor IS NULL),false) AS blocked
			FROM accounting.hold h
			WHERE h.account_id=l.account_id AND (h.liability_id IS NULL OR h.liability_id=l.id)
				AND h.stops_collection AND h.effective_from <= $1
				AND (h.effective_to IS NULL OR h.effective_to > $1)
		) holds
		CROSS JOIN LATERAL (
			SELECT component, greatest(0,least(balance, running-holds.disputed))::bigint AS available, balance
			FROM (
				SELECT component, debit_minor-credit_minor AS balance,
					sum(debit_minor-credit_minor) OVER (ORDER BY (component='TAXLB') DESC,component) AS running
				FROM liability_balance WHERE liability_id=l.id AND debit_minor>credit_minor
			) amounts
		) b `

func (a *allocationPosting) openComponents(ctx context.Context) ([]allocation.Component, map[string]int64, error) {
	var target allocation.Earmark
	if a.grant.Earmark != nil {
		target = *a.grant.Earmark
	}
	rows, err := a.tx.Query(ctx, `SELECT l.id,l.liability_reference,l.origin,l.period_start::text,l.period_end::text,
		(SELECT due_on::text FROM liability_due_date WHERE liability_id=l.id ORDER BY recorded_at DESC,id DESC LIMIT 1),
		b.component, eligible.amount
		FROM liability l `+planAllocatableComponents+`
		CROSS JOIN LATERAL (SELECT CASE WHEN $3::bigint<>0 OR l.liability_reference=$4
			OR (l.period_start::text=$5 AND l.period_end::text=$6)
			THEN b.balance ELSE b.available END AS amount) eligible
		WHERE l.account_id=$2 AND eligible.amount>0 AND NOT holds.blocked
		AND ($3::bigint=0 OR l.id=$3)
		AND ($7='' OR (l.origin='plan' AND l.origin_reference=$7))`,
		a.journal.RecordedAt, a.grant.Credit.AccountID, a.liabilityID, target.LiabilityReference, target.PeriodStart, target.PeriodEnd,
		a.grant.Plan)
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
	return updateSettlementsOnSide(ctx, tx, entryID, "")
}

// An empty side recomputes every liability the entry touches.
func updateSettlementsOnSide(ctx context.Context, tx pgx.Tx, entryID int64, side string) ([]settlementChange, error) {
	rows, err := tx.Query(ctx, `WITH touched AS (
		SELECT DISTINCT l.id,l.revision FROM ledger_line a JOIN liability l ON l.id=a.liability_id
		WHERE a.entry_id=$1 AND ($2='' OR a.side=$2)
	)
	UPDATE liability l SET revision=l.revision+1, settlement=CASE WHEN EXISTS (
		SELECT FROM liability_balance WHERE liability_id=l.id AND debit_minor>credit_minor
	) THEN 'part_settled' ELSE 'settled' END
	FROM touched t WHERE l.id=t.id AND l.revision=t.revision
	RETURNING l.liability_reference,old.settlement,l.settlement,l.revision`, entryID, side)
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
