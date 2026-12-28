package filing

import (
	"context"
	"fmt"
	"strings"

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
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if strings.TrimSpace(taxpayer) == "" || strings.TrimSpace(taxType) == "" {
		return nil, fmt.Errorf("filing outstanding returns query requires a taxpayer and tax type")
	}
	if !validDay(through) {
		return nil, fmt.Errorf("filing outstanding returns through date %q is invalid", through)
	}
	rows, err := q.Store.Query(ctx,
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
	defer rows.Close()
	items := make([]OutstandingReturn, 0)
	for rows.Next() {
		var item OutstandingReturn
		if err := rows.Scan(&item.Obligation, &item.PeriodStart, &item.PeriodEnd,
			&item.DueDate); err != nil {
			return nil, fmt.Errorf("scan filing outstanding return: %w", err)
		}
		items = append(items, item)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate filing outstanding returns: %w", err)
	}
	return items, nil
}
