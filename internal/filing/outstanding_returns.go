package filing

import (
	"context"
	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/store"
)

// OutstandingReturn is one filing obligation that is due and not filed.
type OutstandingReturn struct {
	Obligation  string
	PeriodStart string
	PeriodEnd   string
	DueDate     string
}

// OutstandingReturnsQuery reads outstanding obligations from Filing's runtime
// store.
type OutstandingReturnsQuery struct {
	Store *store.Store
}

// OutstandingReturns lists one taxpayer and tax type's obligations due on or
// before through that are not filed, cancelled or waived. The due date is the
// extended due date when one applies, otherwise the effective due date.
func (q *OutstandingReturnsQuery) OutstandingReturns(ctx context.Context,
	taxpayer, taxType, through string,
) ([]OutstandingReturn, error) {
	if q == nil || q.Store == nil {
		return nil, fmt.Errorf("filing outstanding returns: filing store unavailable")
	}
	if !validDay(through) {
		return nil, fmt.Errorf("filing outstanding returns through date %q is invalid", through)
	}
	return readSnapshot(ctx, q.Store, readScope{taxpayer: taxpayer, taxType: taxType}, func(tx pgx.Tx) ([]OutstandingReturn, error) {
		return outstandingThrough(ctx, tx, taxpayer, taxType, through)
	})
}

func outstandingThrough(ctx context.Context, tx pgx.Tx, taxpayer, taxType, through string) ([]OutstandingReturn, error) {
	rows, err := tx.Query(ctx,
		`SELECT o.reference, o.period_start, o.period_end,
		        CASE WHEN o.extended_due_date <> '' THEN o.extended_due_date
		             ELSE o.effective_due_date END AS due_date
		 FROM obligation o
		 JOIN registration_view rv
		   ON rv.registration_reference = o.registration_reference
		 WHERE rv.taxpayer_reference = $1
		   AND rv.tax_type = $2
		   AND o.state NOT IN ('filed', 'cancelled', 'waived')
		   AND o.filed_return = ''
		   AND (CASE WHEN o.extended_due_date <> '' THEN o.extended_due_date
		             ELSE o.effective_due_date END) <= $3
		 ORDER BY due_date, o.period_start, o.period_end, o.reference`,
		taxpayer, taxType, through)
	if err != nil {
		return nil, fmt.Errorf("read filing outstanding returns for %s/%s: %w",
			taxpayer, taxType, err)
	}
	return pgx.CollectRows(rows, pgx.RowToStructByPos[OutstandingReturn])
}
