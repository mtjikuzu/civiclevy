package registration

import (
	"context"
	"fmt"
	"sort"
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

// FilingQuery asks the read-only Filing simulation for returns due on or before
// Through for one taxpayer and tax type.
type FilingQuery struct {
	Taxpayer string
	TIN      string
	TaxType  string
	Through  string
}

// FilingSimulation is the read-only Filing port used by suspension requests.
// It exposes no write calls: the registry only reads outstanding periods.
type FilingSimulation interface {
	OutstandingReturns(ctx context.Context, query FilingQuery) ([]OutstandingReturn, error)
}

// WithFilingSimulation replaces the local read-only Filing simulation.
func WithFilingSimulation(simulation FilingSimulation) Option {
	return func(s *Service) {
		if simulation != nil {
			s.filing = simulation
		}
	}
}

// LocalFilingSimulation is the in-process read-only Filing simulation. Fixture
// methods support synthetic tests and local setup; no registry call writes to
// it.
type LocalFilingSimulation struct {
	mu      sync.RWMutex
	returns map[string][]simulatedReturn
}

type simulatedReturn struct {
	OutstandingReturn
	fulfilled bool
}

// NewLocalFilingSimulation returns an empty read-only Filing simulation.
func NewLocalFilingSimulation() *LocalFilingSimulation {
	return &LocalFilingSimulation{returns: make(map[string][]simulatedReturn)}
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
	out := make([]OutstandingReturn, 0, len(entries))
	for _, entry := range entries {
		if entry.fulfilled {
			continue
		}
		if !validDay(entry.DueDate) {
			return nil, fmt.Errorf("filing return %q has invalid due date %q", entry.Obligation, entry.DueDate)
		}
		if entry.DueDate > query.Through {
			continue
		}
		out = append(out, entry.OutstandingReturn)
	}
	sortOutstandingReturns(out)
	return out, nil
}

func sortOutstandingReturns(items []OutstandingReturn) {
	sort.Slice(items, func(i, j int) bool {
		if items[i].DueDate != items[j].DueDate {
			return items[i].DueDate < items[j].DueDate
		}
		if items[i].PeriodStart != items[j].PeriodStart {
			return items[i].PeriodStart < items[j].PeriodStart
		}
		if items[i].PeriodEnd != items[j].PeriodEnd {
			return items[i].PeriodEnd < items[j].PeriodEnd
		}
		return items[i].Obligation < items[j].Obligation
	})
}

func filterOutstandingThrough(items []OutstandingReturn, through string) ([]OutstandingReturn, error) {
	items = trimOutstandingReturns(items)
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

func trimOutstandingReturns(items []OutstandingReturn) []OutstandingReturn {
	if items == nil {
		return []OutstandingReturn{}
	}
	for i := range items {
		items[i].Obligation = strings.TrimSpace(items[i].Obligation)
		items[i].PeriodStart = strings.TrimSpace(items[i].PeriodStart)
		items[i].PeriodEnd = strings.TrimSpace(items[i].PeriodEnd)
		items[i].DueDate = strings.TrimSpace(items[i].DueDate)
	}
	return items
}
