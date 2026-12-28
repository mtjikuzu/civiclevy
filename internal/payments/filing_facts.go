package payments

import "context"

// FilingFacts is Payments' read-only port over Filing's published obligations.
// A query error is returned to the caller and is never replaced with an empty
// answer.
type FilingFacts interface {
	// OutstandingReturns lists obligations due on or before query.Through that
	// are not filed, cancelled or waived, ordered by due date, period and
	// obligation.
	OutstandingReturns(ctx context.Context, query FilingQuery) ([]OutstandingReturn, error)
}

// FilingQuery asks Filing for the outstanding returns of one taxpayer and tax
// type due on or before Through.
type FilingQuery struct {
	Taxpayer string
	TaxType  string
	Through  string
}

// OutstandingReturn is one filing obligation that is due and not filed.
type OutstandingReturn struct {
	Obligation  string `json:"obligation"`
	PeriodStart string `json:"period_start"`
	PeriodEnd   string `json:"period_end"`
	DueDate     string `json:"due_date"`
}
