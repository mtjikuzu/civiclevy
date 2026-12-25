package registration

import (
	"cmp"
	"context"
	"fmt"
	"slices"
	"strings"
)

// OutstandingReturn is one prerequisite filing period that is still due and
// blocks a suspension request. Dates are calendar days in the pack zone.
type OutstandingReturn struct {
	Obligation  string `json:"obligation"`
	PeriodStart string `json:"period_start"`
	PeriodEnd   string `json:"period_end"`
	DueDate     string `json:"due_date"`
}

// FilingQuery asks the Filing simulation for returns due on or before Through
// for one taxpayer and tax type. DueDate optionally rebases newly prepared
// returns onto a case deadline and PeriodThrough excludes later periods from
// preparation.
type FilingQuery struct {
	Taxpayer       string
	TIN            string
	TaxType        string
	Through        string
	DueDate        string
	PeriodThrough  string
	IncludeMissing bool // Include obligations without a prepared return in read-only checks.
}

// FilingSimulation is the Filing port used by suspension requests. Preparing
// creates pre-populated returns for missing obligation periods; it never files
// a return or moves money.
type FilingSimulation interface {
	PrepareReturns(ctx context.Context, query FilingQuery) ([]OutstandingReturn, error)
	OutstandingReturns(ctx context.Context, query FilingQuery) ([]OutstandingReturn, error)
}

// WithFilingSimulation replaces the Filing simulation port.
func WithFilingSimulation(simulation FilingSimulation) Option {
	return func(s *Service) {
		if simulation != nil {
			s.filing = simulation
		}
	}
}

// FilingReadsPort answers the registry's read-only Filing questions about
// outstanding periods and open drafts.
type FilingReadsPort interface {
	OutstandingReturns(ctx context.Context, query FilingQuery) ([]OutstandingReturn, error)
	DraftReturnsPort
}

// WithFilingReadsPort replaces the read-only Filing returns port for
// outstanding returns and draft returns.
func WithFilingReadsPort(port FilingReadsPort) Option {
	return func(s *Service) {
		if port != nil {
			s.filingReads = port
		}
	}
}

// PrepareReturnsPort asks Filing to make sure the taxpayer's obligations exist
// through the query's day before a registry readiness check reads them.
type PrepareReturnsPort interface {
	PrepareReturns(ctx context.Context, query FilingQuery) ([]OutstandingReturn, error)
}

// WithPrepareReturnsPort replaces the Filing returns preparation port.
func WithPrepareReturnsPort(port PrepareReturnsPort) Option {
	return func(s *Service) {
		if port != nil {
			s.prepareReturns = port
		}
	}
}

type outstandingReturnsSource interface {
	OutstandingReturns(ctx context.Context, query FilingQuery) ([]OutstandingReturn, error)
}

func (s *Service) outstandingReturnsPort() outstandingReturnsSource {
	if s.filingReads != nil {
		return s.filingReads
	}
	if s.filing == nil {
		return nil
	}
	return s.filing
}

func (s *Service) draftReturnsPort() DraftReturnsPort {
	if s.filingReads != nil {
		return s.filingReads
	}
	port, _ := s.filing.(DraftReturnsPort)
	return port
}

func (s *Service) prepareReturnsPort() PrepareReturnsPort {
	if s.prepareReturns != nil {
		return s.prepareReturns
	}
	if s.filing == nil {
		return nil
	}
	return s.filing
}

// ValidDay reports whether day is a real calendar day in YYYY-MM-DD form.
func ValidDay(day string) bool {
	return validDay(day)
}

func sortOutstandingReturns(items []OutstandingReturn) {
	slices.SortFunc(items, func(a, b OutstandingReturn) int {
		return cmp.Or(
			strings.Compare(a.DueDate, b.DueDate),
			strings.Compare(a.PeriodStart, b.PeriodStart),
			strings.Compare(a.PeriodEnd, b.PeriodEnd),
			strings.Compare(a.Obligation, b.Obligation),
		)
	})
}

// OutstandingThrough returns the items due on or before through, ordered
// deterministically by due date, period and obligation.
func OutstandingThrough(items []OutstandingReturn, through string) ([]OutstandingReturn, error) {
	out := make([]OutstandingReturn, 0, len(items))
	for _, item := range items {
		if !validDay(item.DueDate) {
			return nil, fmt.Errorf("outstanding return %q has invalid due date %q", item.Obligation, item.DueDate)
		}
		if item.DueDate <= through {
			out = append(out, item)
		}
	}
	sortOutstandingReturns(out)
	return out, nil
}

func filterOutstandingThrough(items []OutstandingReturn, through string) ([]OutstandingReturn, error) {
	return OutstandingThrough(trimOutstandingReturns(items), through)
}

// MatchingOutstandingReturn reports whether two return references identify
// the same obligation or period.
func MatchingOutstandingReturn(a, b OutstandingReturn) bool {
	if a.Obligation != "" && b.Obligation != "" {
		return a.Obligation == b.Obligation
	}
	return a.PeriodStart == b.PeriodStart && a.PeriodEnd == b.PeriodEnd && a.DueDate == b.DueDate
}

// unfiledPrerequisites intersects the request's captured prerequisite set with
// the returns still outstanding in Filing. Later periods outside the captured
// set are ignored.
func unfiledPrerequisites(prerequisites, current []OutstandingReturn) []OutstandingReturn {
	remaining := make([]OutstandingReturn, 0, len(prerequisites))
	for _, prerequisite := range prerequisites {
		for _, item := range current {
			if MatchingOutstandingReturn(prerequisite, item) {
				remaining = append(remaining, prerequisite)
				break
			}
		}
	}
	return remaining
}

func outstandingPeriodLabels(items []OutstandingReturn) []string {
	labels := make([]string, 0, len(items))
	for _, item := range items {
		period := item.PeriodStart + "/" + item.PeriodEnd
		if item.Obligation != "" {
			period = item.Obligation + ":" + period
		}
		labels = append(labels, period)
	}
	return labels
}

func (s *Service) prepareMissingReturns(ctx context.Context, taxpayer, tin, taxType, through string) error {
	port := s.prepareReturnsPort()
	if port == nil {
		return nil
	}
	_, err := port.PrepareReturns(ctx, FilingQuery{
		Taxpayer: taxpayer, TIN: tin, TaxType: taxType, Through: through,
	})
	return err
}

func (s *Service) prepareDeregistrationReturns(ctx context.Context, taxpayer, tin, taxType,
	through, dueDate, periodThrough string) error {
	port := s.prepareReturnsPort()
	if port == nil {
		return nil
	}
	_, err := port.PrepareReturns(ctx, FilingQuery{
		Taxpayer: taxpayer, TIN: tin, TaxType: taxType, Through: through,
		DueDate: dueDate, PeriodThrough: periodThrough,
	})
	return err
}

func (s *Service) loadOutstandingReturns(ctx context.Context, taxpayer, tin, taxType, through string) ([]OutstandingReturn, error) {
	port := s.outstandingReturnsPort()
	if port == nil {
		return []OutstandingReturn{}, nil
	}
	items, err := port.OutstandingReturns(ctx, FilingQuery{
		Taxpayer: taxpayer, TIN: tin, TaxType: taxType, Through: through,
	})
	if err != nil {
		return nil, err
	}
	return filterOutstandingThrough(items, through)
}

// TrimOutstandingReturn trims whitespace around one outstanding return's
// fields.
func TrimOutstandingReturn(item OutstandingReturn) OutstandingReturn {
	item.Obligation = strings.TrimSpace(item.Obligation)
	item.PeriodStart = strings.TrimSpace(item.PeriodStart)
	item.PeriodEnd = strings.TrimSpace(item.PeriodEnd)
	item.DueDate = strings.TrimSpace(item.DueDate)
	return item
}

func trimOutstandingReturns(items []OutstandingReturn) []OutstandingReturn {
	if items == nil {
		return []OutstandingReturn{}
	}
	for i := range items {
		items[i] = TrimOutstandingReturn(items[i])
	}
	return items
}
