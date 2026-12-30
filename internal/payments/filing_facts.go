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
	// ReturnFacts returns the declared turnover and input and output VAT of
	// the return versions behind a claim's credit. Found is false when the
	// query names no return version.
	ReturnFacts(ctx context.Context, query FilingReturnQuery) (FilingReturnFacts, error)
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

// FilingReturnQuery names the taxpayer, tax type and return versions whose
// declared period figures a claim's credit came from.
type FilingReturnQuery struct {
	Taxpayer string
	TaxType  string
	Returns  []ReturnVersionRef
}

// ReturnVersionRef identifies one immutable submitted return version.
type ReturnVersionRef struct {
	ReturnReference string
	Version         int
}

// FilingReturnFacts is the declared turnover and VAT of the return versions
// behind one claim, in the pack currency's minor units. Presence flags keep a
// missing field distinct from zero.
type FilingReturnFacts struct {
	Found                 bool
	DeclaredTurnoverMinor int64
	HasDeclaredTurnover   bool
	InputVATMinor         int64
	HasInputVAT           bool
	OutputVATMinor        int64
	HasOutputVAT          bool
}
