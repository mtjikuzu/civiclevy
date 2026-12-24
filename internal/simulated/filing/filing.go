// Package filing holds the in-process Filing simulation wired by
// internal/wiring for local setup and tests.
package filing

import (
	"context"
	"fmt"
	"slices"
	"sync"

	"github.com/mtjikuzu/civiclevy/internal/registration"
)

// LocalFilingSimulation is the in-process Filing simulation. Fixture methods
// support synthetic tests and local setup; registry calls prepare missing
// returns as unfiled obligations and never file them.
type LocalFilingSimulation struct {
	mu       sync.RWMutex
	returns  map[string][]simulatedReturn
	missing  map[string][]registration.OutstandingReturn
	drafts   map[string][]string
	prepared []registration.OutstandingReturn
}

type simulatedReturn struct {
	registration.OutstandingReturn
	fulfilled bool
}

// NewLocalFilingSimulation returns an empty Filing simulation.
func NewLocalFilingSimulation() *LocalFilingSimulation {
	return &LocalFilingSimulation{
		returns: make(map[string][]simulatedReturn),
		missing: make(map[string][]registration.OutstandingReturn),
	}
}

func filingKey(taxpayer, taxType string) string {
	return taxpayer + "\x00" + taxType
}

// SeedReturn adds one synthetic outstanding return fixture.
func (f *LocalFilingSimulation) SeedReturn(taxpayer, taxType string, item registration.OutstandingReturn) {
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
func (f *LocalFilingSimulation) SeedMissingReturn(taxpayer, taxType string, item registration.OutstandingReturn) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.missing == nil {
		f.missing = make(map[string][]registration.OutstandingReturn)
	}
	key := filingKey(taxpayer, taxType)
	f.missing[key] = append(f.missing[key], item)
}

// SeedDraftReturn adds a synthetic draft reference for one taxpayer and type.
func (f *LocalFilingSimulation) SeedDraftReturn(taxpayer, taxType, reference string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.drafts == nil {
		f.drafts = make(map[string][]string)
	}
	key := filingKey(taxpayer, taxType)
	f.drafts[key] = append(f.drafts[key], reference)
}

// DraftReturns lists draft references regardless of the obligation due date.
func (f *LocalFilingSimulation) DraftReturns(_ context.Context, q registration.FilingQuery) ([]string, error) {
	f.mu.RLock()
	defer f.mu.RUnlock()
	return slices.Clone(f.drafts[filingKey(q.Taxpayer, q.TaxType)]), nil
}

func validatePrepareFilingQuery(query registration.FilingQuery) error {
	if !registration.ValidDay(query.Through) {
		return fmt.Errorf("filing query through date %q is invalid", query.Through)
	}
	if query.DueDate != "" && !registration.ValidDay(query.DueDate) {
		return fmt.Errorf("filing query due date %q is invalid", query.DueDate)
	}
	if query.PeriodThrough != "" && !registration.ValidDay(query.PeriodThrough) {
		return fmt.Errorf("filing query period through date %q is invalid", query.PeriodThrough)
	}
	return nil
}

// PrepareReturns creates one pre-populated unfiled return for each missing
// obligation due on or before the query's inclusive through date. Existing or
// already-prepared returns are never prepared again, and prepared returns stay
// unfiled.
func (f *LocalFilingSimulation) PrepareReturns(_ context.Context, query registration.FilingQuery) ([]registration.OutstandingReturn, error) {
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
		item := registration.TrimOutstandingReturn(raw)
		if !registration.ValidDay(item.DueDate) {
			return nil, fmt.Errorf("missing return %q has invalid due date %q", item.Obligation, item.DueDate)
		}
	}
	prepared, remaining := f.preparePendingReturns(key, pending, query)
	f.missing[key] = remaining
	return prepared, nil
}

func (f *LocalFilingSimulation) preparePendingReturns(key string, pending []registration.OutstandingReturn,
	query registration.FilingQuery,
) (prepared, remaining []registration.OutstandingReturn) {
	prepared = make([]registration.OutstandingReturn, 0)
	remaining = make([]registration.OutstandingReturn, 0, len(pending))
	for _, raw := range pending {
		item := registration.TrimOutstandingReturn(raw)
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

func dueInPrepareQuery(item registration.OutstandingReturn, query registration.FilingQuery) bool {
	if item.DueDate > query.Through {
		return false
	}
	if query.PeriodThrough != "" && (item.PeriodEnd == "" || item.PeriodEnd > query.PeriodThrough) {
		return false
	}
	return true
}

func simulatedReturnExists(entries []simulatedReturn, item registration.OutstandingReturn) bool {
	for _, entry := range entries {
		if registration.MatchingOutstandingReturn(entry.OutstandingReturn, item) {
			return true
		}
	}
	return false
}

// PreparedReturns returns every return created by PrepareReturns in preparation
// order so tests can assert idempotent preparation.
func (f *LocalFilingSimulation) PreparedReturns() []registration.OutstandingReturn {
	f.mu.RLock()
	defer f.mu.RUnlock()
	return append([]registration.OutstandingReturn(nil), f.prepared...)
}

// FiledReturns returns the satisfied returns for one taxpayer and tax type.
func (f *LocalFilingSimulation) FiledReturns(taxpayer, taxType string) []registration.OutstandingReturn {
	f.mu.RLock()
	defer f.mu.RUnlock()
	entries := f.returns[filingKey(taxpayer, taxType)]
	filed := make([]registration.OutstandingReturn, 0)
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
func (f *LocalFilingSimulation) OutstandingReturns(_ context.Context, query registration.FilingQuery) ([]registration.OutstandingReturn, error) {
	f.mu.RLock()
	defer f.mu.RUnlock()
	if !registration.ValidDay(query.Through) {
		return nil, fmt.Errorf("filing query through date %q is invalid", query.Through)
	}
	entries := f.returns[filingKey(query.Taxpayer, query.TaxType)]
	items := make([]registration.OutstandingReturn, 0, len(entries))
	for _, entry := range entries {
		if !entry.fulfilled {
			items = append(items, entry.OutstandingReturn)
		}
	}
	if query.IncludeMissing {
		for _, item := range f.missing[filingKey(query.Taxpayer, query.TaxType)] {
			if !simulatedReturnExists(entries, item) {
				items = append(items, registration.TrimOutstandingReturn(item))
			}
		}
	}
	return registration.OutstandingThrough(items, query.Through)
}
