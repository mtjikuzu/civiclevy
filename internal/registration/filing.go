package registration

import (
	"cmp"
	"context"
	"fmt"
	"slices"
	"strings"
	"sync"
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

// WithFilingSimulation replaces the local Filing simulation.
func WithFilingSimulation(simulation FilingSimulation) Option {
	return func(s *Service) {
		if simulation != nil {
			s.filing = simulation
		}
	}
}

// LocalFilingSimulation is the in-process Filing simulation. Fixture methods
// support synthetic tests and local setup; registry calls prepare missing
// returns as unfiled obligations and never file them.
type LocalFilingSimulation struct {
	mu       sync.RWMutex
	returns  map[string][]simulatedReturn
	missing  map[string][]OutstandingReturn
	drafts   map[string][]string
	prepared []OutstandingReturn
}

type simulatedReturn struct {
	OutstandingReturn
	fulfilled bool
}

// NewLocalFilingSimulation returns an empty Filing simulation.
func NewLocalFilingSimulation() *LocalFilingSimulation {
	return &LocalFilingSimulation{
		returns: make(map[string][]simulatedReturn),
		missing: make(map[string][]OutstandingReturn),
	}
}

func filingKey(taxpayer, taxType string) string {
	return taxpayer + "\x00" + taxType
}

// SeedReturn adds one synthetic outstanding return fixture.
func (f *LocalFilingSimulation) SeedReturn(taxpayer, taxType string, item OutstandingReturn) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.returns == nil {
		f.returns = make(map[string][]simulatedReturn)
	}
	key := filingKey(taxpayer, taxType)
	f.returns[key] = append(f.returns[key], simulatedReturn{OutstandingReturn: item})
}

// SeedMissingReturn declares one obligation period that has no pre-populated
// return yet. PrepareReturns creates it when the requested halt date covers its
// due date.
func (f *LocalFilingSimulation) SeedMissingReturn(taxpayer, taxType string, item OutstandingReturn) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.missing == nil {
		f.missing = make(map[string][]OutstandingReturn)
	}
	key := filingKey(taxpayer, taxType)
	f.missing[key] = append(f.missing[key], item)
}

func validatePrepareFilingQuery(query FilingQuery) error {
	if !validDay(query.Through) {
		return fmt.Errorf("filing query through date %q is invalid", query.Through)
	}
	if query.DueDate != "" && !validDay(query.DueDate) {
		return fmt.Errorf("filing query due date %q is invalid", query.DueDate)
	}
	if query.PeriodThrough != "" && !validDay(query.PeriodThrough) {
		return fmt.Errorf("filing query period through date %q is invalid", query.PeriodThrough)
	}
	return nil
}

// PrepareReturns creates one pre-populated unfiled return for each missing
// obligation due on or before the query's inclusive through date. Existing or
// already-prepared returns are never prepared again, and prepared returns stay
// unfiled.
func (f *LocalFilingSimulation) PrepareReturns(_ context.Context, query FilingQuery) ([]OutstandingReturn, error) {
	if err := validatePrepareFilingQuery(query); err != nil {
		return nil, err
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.returns == nil {
		f.returns = make(map[string][]simulatedReturn)
	}
	key := filingKey(query.Taxpayer, query.TaxType)
	pending := f.missing[key]
	for _, raw := range pending {
		item := trimOutstandingReturn(raw)
		if !validDay(item.DueDate) {
			return nil, fmt.Errorf("missing return %q has invalid due date %q", item.Obligation, item.DueDate)
		}
	}
	prepared, remaining := f.preparePendingReturns(key, pending, query)
	f.missing[key] = remaining
	return prepared, nil
}

func (f *LocalFilingSimulation) preparePendingReturns(key string, pending []OutstandingReturn,
	query FilingQuery,
) (prepared, remaining []OutstandingReturn) {
	prepared = make([]OutstandingReturn, 0)
	remaining = make([]OutstandingReturn, 0, len(pending))
	for _, raw := range pending {
		item := trimOutstandingReturn(raw)
		if !dueInPrepareQuery(item, query) || simulatedReturnExists(f.returns[key], item) {
			remaining = append(remaining, item)
			continue
		}
		if query.DueDate != "" {
			item.DueDate = query.DueDate
		}
		f.returns[key] = append(f.returns[key], simulatedReturn{OutstandingReturn: item})
		f.prepared = append(f.prepared, item)
		prepared = append(prepared, item)
	}
	return prepared, remaining
}

func dueInPrepareQuery(item OutstandingReturn, query FilingQuery) bool {
	if item.DueDate > query.Through {
		return false
	}
	if query.PeriodThrough != "" && (item.PeriodEnd == "" || item.PeriodEnd > query.PeriodThrough) {
		return false
	}
	return true
}

func simulatedReturnExists(entries []simulatedReturn, item OutstandingReturn) bool {
	for _, entry := range entries {
		if matchingOutstandingReturn(entry.OutstandingReturn, item) {
			return true
		}
	}
	return false
}

// PreparedReturns returns every return created by PrepareReturns in preparation
// order so tests can assert idempotent preparation.
func (f *LocalFilingSimulation) PreparedReturns() []OutstandingReturn {
	f.mu.RLock()
	defer f.mu.RUnlock()
	return append([]OutstandingReturn(nil), f.prepared...)
}

// FiledReturns returns the satisfied returns for one taxpayer and tax type.
func (f *LocalFilingSimulation) FiledReturns(taxpayer, taxType string) []OutstandingReturn {
	f.mu.RLock()
	defer f.mu.RUnlock()
	entries := f.returns[filingKey(taxpayer, taxType)]
	filed := make([]OutstandingReturn, 0)
	for _, entry := range entries {
		if entry.fulfilled {
			filed = append(filed, entry.OutstandingReturn)
		}
	}
	return filed
}

// MarkFiled satisfies the named fixture obligation so later reads no longer
// report it. It is simulation setup, not a Filing write port.
func (f *LocalFilingSimulation) MarkFiled(taxpayer, taxType, obligation string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	entries := f.returns[filingKey(taxpayer, taxType)]
	for i := range entries {
		if entries[i].Obligation == obligation {
			entries[i].fulfilled = true
		}
	}
	f.returns[filingKey(taxpayer, taxType)] = entries
}

// OutstandingReturns returns every unfiled return due on or before the query's
// inclusive through date, ordered deterministically by due date and period.
func (f *LocalFilingSimulation) OutstandingReturns(_ context.Context, query FilingQuery) ([]OutstandingReturn, error) {
	f.mu.RLock()
	defer f.mu.RUnlock()
	if !validDay(query.Through) {
		return nil, fmt.Errorf("filing query through date %q is invalid", query.Through)
	}
	entries := f.returns[filingKey(query.Taxpayer, query.TaxType)]
	items := make([]OutstandingReturn, 0, len(entries))
	for _, entry := range entries {
		if !entry.fulfilled {
			items = append(items, entry.OutstandingReturn)
		}
	}
	if query.IncludeMissing {
		for _, item := range f.missing[filingKey(query.Taxpayer, query.TaxType)] {
			if !simulatedReturnExists(entries, item) {
				items = append(items, trimOutstandingReturn(item))
			}
		}
	}
	return outstandingThrough(items, query.Through)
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

func outstandingThrough(items []OutstandingReturn, through string) ([]OutstandingReturn, error) {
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
	return outstandingThrough(trimOutstandingReturns(items), through)
}

func matchingOutstandingReturn(a, b OutstandingReturn) bool {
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
			if matchingOutstandingReturn(prerequisite, item) {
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
	if s.filing == nil {
		return nil
	}
	_, err := s.filing.PrepareReturns(ctx, FilingQuery{
		Taxpayer: taxpayer, TIN: tin, TaxType: taxType, Through: through,
	})
	return err
}

func (s *Service) prepareDeregistrationReturns(ctx context.Context, taxpayer, tin, taxType,
	through, dueDate, periodThrough string) error {
	if s.filing == nil {
		return nil
	}
	_, err := s.filing.PrepareReturns(ctx, FilingQuery{
		Taxpayer: taxpayer, TIN: tin, TaxType: taxType, Through: through,
		DueDate: dueDate, PeriodThrough: periodThrough,
	})
	return err
}

func (s *Service) loadOutstandingReturns(ctx context.Context, taxpayer, tin, taxType, through string) ([]OutstandingReturn, error) {
	if s.filing == nil {
		return []OutstandingReturn{}, nil
	}
	items, err := s.filing.OutstandingReturns(ctx, FilingQuery{
		Taxpayer: taxpayer, TIN: tin, TaxType: taxType, Through: through,
	})
	if err != nil {
		return nil, err
	}
	return filterOutstandingThrough(items, through)
}

func trimOutstandingReturn(item OutstandingReturn) OutstandingReturn {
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
		items[i] = trimOutstandingReturn(items[i])
	}
	return items
}
