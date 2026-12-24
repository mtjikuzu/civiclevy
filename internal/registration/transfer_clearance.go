package registration

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/mtjikuzu/civiclevy/internal/store"
)

// DraftReturnsPort is the optional, read-only draft lookup on the Filing adapter.
type DraftReturnsPort interface {
	DraftReturns(context.Context, FilingQuery) ([]string, error)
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
func (f *LocalFilingSimulation) DraftReturns(_ context.Context, q FilingQuery) ([]string, error) {
	f.mu.RLock()
	defer f.mu.RUnlock()
	return slices.Clone(f.drafts[filingKey(q.Taxpayer, q.TaxType)]), nil
}

func (s *Service) evaluateTransferClearanceTx(ctx context.Context, db store.DBTX, taxpayer TaxpayerSummary, now time.Time) ([]TransferWarning, error) {
	if s.openCases == nil {
		return nil, fmt.Errorf("open cases adapter unavailable")
	}
	if s.unpostedReturns == nil {
		return nil, fmt.Errorf("unposted returns adapter unavailable")
	}
	if s.filing == nil {
		return nil, fmt.Errorf("filing adapter unavailable")
	}
	regs, err := loadTypeRegistrationsByTaxpayer(ctx, db, taxpayer.Reference)
	if err != nil {
		return nil, err
	}
	types := s.dossierTaxTypes(regs)
	cases, returns := map[string]struct{}{}, map[string]struct{}{}
	periods := map[string]struct{}{}
	// Filing's through date is inclusive. A return due today is still on time.
	day, err := parseDay(localDay(s.pack, now))
	if err != nil {
		return nil, err
	}
	through := day.AddDate(0, 0, -1).Format(isoDateLayout)
	for _, taxType := range types {
		if err := s.collectTaxTypeBlockers(ctx, taxpayer, taxType, cases, returns); err != nil {
			return nil, err
		}
		query := FilingQuery{Taxpayer: taxpayer.Reference, TIN: taxpayer.TIN, TaxType: taxType, Through: through, IncludeMissing: true}
		if err := s.collectOverduePeriods(ctx, query, periods); err != nil {
			return nil, err
		}
	}
	if len(cases)+len(returns)+len(periods) > 0 {
		return nil, &TransferBlockedError{OpenCases: sortedKeys(cases), UnpostedReturns: sortedKeys(returns), OverduePeriods: sortedKeys(periods)}
	}
	return s.transferWarnings(ctx, db, taxpayer, types, regs, now), nil
}

func (s *Service) transferWarnings(ctx context.Context, db store.DBTX, taxpayer TaxpayerSummary, types []string, regs []TypeRegistration, now time.Time) []TransferWarning {
	registrations := map[string]string{}
	for _, reg := range regs {
		if reg.State == TypeRegistrationStateActive || reg.State == TypeRegistrationStateSuspended {
			registrations[reg.Type] = reg.Reference
		}
	}
	warnings := make([]TransferWarning, 0)
	for _, taxType := range types {
		q := FilingQuery{Taxpayer: taxpayer.Reference, TIN: taxpayer.TIN, TaxType: taxType}
		warnings = append(warnings, s.draftWarnings(ctx, q)...)
		if registrations[taxType] == "" {
			continue
		}
		if warning, ok := s.balanceWarning(ctx, db, s.balanceQuery(registrations[taxType], taxType, now)); ok {
			warnings = append(warnings, warning)
		}
	}
	return warnings
}

func (s *Service) collectOverduePeriods(ctx context.Context, q FilingQuery, periods map[string]struct{}) error {
	items, err := s.filing.OutstandingReturns(ctx, q)
	if err != nil {
		return err
	}
	overdue, err := filterOutstandingThrough(items, q.Through)
	if err != nil {
		return err
	}
	for _, item := range overdue {
		label := item.Obligation
		if item.PeriodStart != "" && item.PeriodEnd != "" {
			label = strings.TrimSpace(label + " " + item.PeriodStart + "/" + item.PeriodEnd)
		}
		if label == "" {
			return fmt.Errorf("missing overdue period for %s", q.TaxType)
		}
		periods[q.TaxType+" "+label] = struct{}{}
	}
	return nil
}

func (s *Service) draftWarnings(ctx context.Context, q FilingQuery) []TransferWarning {
	w := TransferWarning{Source: "draft_returns", TaxType: q.TaxType, Unavailable: true}
	port, ok := s.filing.(DraftReturnsPort)
	if !ok {
		return []TransferWarning{w}
	}
	refs, err := port.DraftReturns(ctx, q)
	if err != nil {
		return []TransferWarning{w}
	}
	slices.Sort(refs)
	warnings := make([]TransferWarning, 0, len(refs))
	for _, ref := range slices.Compact(refs) {
		w.Reference = ref
		w.Unavailable = strings.TrimSpace(ref) == ""
		warnings = append(warnings, w)
	}
	return warnings
}

func (s *Service) balanceWarning(ctx context.Context, db store.DBTX, q BalanceQuery) (TransferWarning, bool) {
	w := TransferWarning{Source: "balance", TaxType: q.TaxType, Unavailable: true}
	balance, err := s.readBalance(ctx, db, q)
	if err != nil {
		return w, true
	}
	if balance.Kind == BalanceKindNone {
		return TransferWarning{}, false
	}
	w.Unavailable = false
	w.Amount = balance.Amount
	w.BalanceKind = balance.Kind
	return w, true
}
