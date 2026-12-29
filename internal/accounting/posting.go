package accounting

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/accounting/allocation"
	"github.com/mtjikuzu/civiclevy/internal/audit"
	"github.com/mtjikuzu/civiclevy/internal/clock"
	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/domain"
)

const packVersionKey = "pack_version"

// Only Accounting handlers can submit entries. Neither chart codes nor a
// recording date are inputs to the journal.
type journalPoster struct {
	service *Service
	pack    *countrypack.Pack
	clock   clock.Clock
}

type journalRequest struct {
	Actor                         domain.PrincipalID
	Office                        string
	Correlation                   string
	Entries                       []postingEntry
	Voucher, ReasonCode, Evidence string
	NewLiabilities                []initialDueDate
	AssessmentLiability           *assessedLiability
	AdvanceApplication            *advanceApplication
	AllocateCredits               bool
	ReleaseAllocations            bool
	PaymentReleases               []int64
	RequireOpenLiability          int64
	WrittenOffLiability           int64
	JournalReference              string
	Silent                        bool
	RecalculationCause            string
	yearEndPeriod                 string
}

// advanceApplication spends advance credits earmarked for one liability's
// period, in credit order, when an assessment for that period posts.
type advanceApplication struct {
	accountID, liabilityID          int64
	taxType, periodStart, periodEnd string
}

type postingEntry struct {
	MovementInstruction
	BusinessReference string
	EffectiveOn       string
	ReversesEntryID   *int64
	Reason            string
	RevenueCode       string
	Parts             []postingPart
	Assessment        *assessmentFacts
}

// A part resolves to a debit and credit of the same size. The targets
// describe the optional subledger references on each side.
type postingPart struct {
	Amount           domain.Money
	FXLoss           bool
	CreditAssessment bool
	TaxType          string
	Component        string
	DebitComponent   string // Overrides Component on the debit line when set.
	BankAccount      string
	RevenueCode      string
	AgencyCode       string
	Debit, Credit    postingTarget
	Earmark          *allocation.Earmark
	TargetPeriod     *allocation.Earmark
	Plan             string // A payment for this plan spends its instalments first.
	original         *originalAccounts
}

type originalAccounts struct {
	debit, credit string
}

type postingTarget struct {
	AccountID, LiabilityID, CreditID int64
}

type postedJournal struct {
	ID         int64
	Reference  string
	RecordedAt time.Time
	EntryIDs   []int64
}

// postJournal runs inside the handler's transaction. The handler must return
// any error to WithTx and use the result only if the transaction commits.
func (p journalPoster) postJournal(ctx context.Context, tx pgx.Tx, req journalRequest) (postedJournal, error) {
	accounts, err := p.postingAccounts(req.Entries)
	if err != nil {
		return postedJournal{}, err
	}
	digests, err := p.postingDigests(req.Entries)
	if err != nil {
		return postedJournal{}, err
	}
	previous, err := replayJournal(ctx, tx, req.Entries, digests)
	if err != nil || previous.ID != 0 {
		return previous, err
	}
	if err := lockPostingAccounts(ctx, tx, accounts, p.pack.Currency); err != nil {
		return postedJournal{}, fmt.Errorf("lock posting accounts: %w", err)
	}
	if req.RequireOpenLiability != 0 {
		if err := requireOpenLiability(ctx, tx, req.RequireOpenLiability); err != nil {
			return postedJournal{}, err
		}
	}
	at := p.clock.Now().UTC().Truncate(time.Microsecond)
	if (req.AllocateCredits || req.AdvanceApplication != nil) && !req.onlyNewPrincipal() {
		if err := bringQueuedRecalculations(ctx, tx, p.pack, at, accounts, req.Silent); err != nil {
			return postedJournal{}, fmt.Errorf("bring queued recalculations up to date: %w", err)
		}
	}
	day, err := p.pack.LocalDay(at)
	if err != nil {
		return postedJournal{}, err
	}
	entries, rules, err := p.resolveEntries(req.Entries, day)
	if err != nil {
		return postedJournal{}, err
	}
	return p.recordJournal(ctx, tx, req, resolvedJournal{at, day, entries, digests, rules})
}

type resolvedJournal struct {
	at             time.Time
	day            string
	entries        []resolvedEntry
	digests, rules []string
}

// Both rule-based and maker-drafted journals use one append, chain, audit
// and publication path after resolving their respective lines.
func (p journalPoster) recordJournal(ctx context.Context, tx pgx.Tx, req journalRequest, resolved resolvedJournal) (postedJournal, error) {
	at := resolved.at
	j, err := startJournal(ctx, tx, p.pack, req, at, resolved.day)
	if err != nil {
		return postedJournal{}, fmt.Errorf("insert journal: %w", err)
	}
	for i, entry := range resolved.entries {
		id, err := insertPostingEntry(ctx, tx, j.ID, entry, p.pack.Currency, resolved.digests[i])
		if err != nil {
			return postedJournal{}, fmt.Errorf("insert %s entry: %w", entry.Kind, err)
		}
		j.EntryIDs = append(j.EntryIDs, id)
	}
	created, err := recordInitialDueDates(ctx, tx, j.RecordedAt, req.NewLiabilities)
	if err != nil {
		return postedJournal{}, fmt.Errorf("record liability due dates: %w", err)
	}
	if err := p.applyDerivedPostings(ctx, tx, j, req, &resolved); err != nil {
		return postedJournal{}, err
	}
	// Receipt reversals already queued every released liability from its due date.
	if len(req.PaymentReleases) == 0 && !req.onlyNewPrincipal() {
		if err := queueJournalRecalculation(ctx, tx, j, req.RecalculationCause); err != nil {
			return postedJournal{}, fmt.Errorf("queue recalculation: %w", err)
		}
	}
	if err := AppendAccountChains(ctx, tx, j.ID); err != nil {
		return postedJournal{}, err
	}
	// WriteHistory also appends the mutation audit. Freeze both at the journal instant.
	writer := audit.NewWriter(clock.NewFixedClock(at))
	err = writer.WriteHistory(ctx, tx, audit.HistoryRecord{
		Target: j.Reference, TargetKind: journalKind, Action: "journal_posted",
		Actor: req.Actor, Office: req.Office, CorrelationReference: req.Correlation,
		Outcome: audit.OutcomeSuccess, Channel: audit.ChannelService,
		Metadata: map[string]any{"posting_rules": resolved.rules, packVersionKey: p.pack.Edition},
	})
	if err != nil {
		return postedJournal{}, err
	}
	return p.publishJournal(ctx, tx, j, created, req.Silent)
}

// publishJournal completes what a posted journal sets in motion. A plan whose
// last instalment it settled is settled even for a silent journal, which only
// withholds the balance and settlement events.
func (p journalPoster) publishJournal(ctx context.Context, tx pgx.Tx, j postedJournal, created []int64, silent bool) (postedJournal, error) {
	if err := p.settleCompletedPlans(ctx, tx, j); err != nil {
		return postedJournal{}, err
	}
	if silent {
		return j, nil
	}
	if err := publishBalanceChanges(ctx, tx, j, p.pack.FractionalDigits); err != nil {
		return postedJournal{}, fmt.Errorf("publish account balances: %w", err)
	}
	// Publish the state derived from all entries of a replacement together.
	if err := publishSettlementChanges(ctx, tx, j, created, p.pack.FractionalDigits); err != nil {
		return postedJournal{}, fmt.Errorf("publish liability settlements: %w", err)
	}
	return j, nil
}

// Derived entries run before hashing the journal. Record the assessment's
// own state after any excess allocations are released but before allocations
// bump its revision.
func (p journalPoster) applyDerivedPostings(ctx context.Context, tx pgx.Tx, j postedJournal, req journalRequest, resolved *resolvedJournal) error {
	if req.Entries[0].Kind == setOffKind {
		return settleCredit(ctx, tx, j, j.EntryIDs[0], req.Entries[0].BusinessReference, setOffKind)
	}
	if kind := req.Entries[0].Kind; kind == planCapitalKind || kind == planCapitalReversalKind {
		// Activation settles only the covered receivables, and the instalment liabilities it opens stay open.
		// Termination settles only the instalments it reverses, and the accelerated liability stays open.
		return settleCreditSide(ctx, tx, j, j.EntryIDs[0], req.Entries[0].BusinessReference, kind, "credit")
	}
	if len(req.PaymentReleases) > 0 {
		return recordPaymentReleases(ctx, tx, j, req.PaymentReleases)
	}
	if req.AssessmentLiability != nil {
		if err := p.settleAssessment(ctx, tx, j, req, resolved); err != nil {
			return err
		}
	}
	if req.AdvanceApplication != nil {
		if err := p.applyAdvances(ctx, tx, j, resolved, *req.AdvanceApplication); err != nil {
			return fmt.Errorf("apply advance: %w", err)
		}
	}
	if req.AllocateCredits {
		if err := p.allocateCredits(ctx, tx, j, resolved); err != nil {
			return fmt.Errorf("allocate credit: %w", err)
		}
	}
	if err := p.settleWrittenOffLiability(ctx, tx, j, req.WrittenOffLiability, req.Entries[0]); err != nil {
		return err
	}
	return nil
}

func (p journalPoster) settleAssessment(ctx context.Context, tx pgx.Tx, j postedJournal, req journalRequest, resolved *resolvedJournal) error {
	if req.ReleaseAllocations {
		if err := p.releaseExcessAllocations(ctx, tx, j, resolved, req.AssessmentLiability.id); err != nil {
			return fmt.Errorf("release excess allocations: %w", err)
		}
	}
	if err := p.placeRefundHolds(ctx, tx, req, j); err != nil {
		return err
	}
	return req.AssessmentLiability.settle(ctx, tx, req.Correlation, j)
}

func startJournal(ctx context.Context, tx pgx.Tx, pack *countrypack.Pack, req journalRequest, at time.Time, day string) (postedJournal, error) {
	if req.yearEndPeriod != "" {
		return req.insertJournal(ctx, tx, at, req.yearEndPeriod, pack.Edition)
	}
	period, err := openPeriod(ctx, tx, pack, day, at)
	if err != nil {
		return postedJournal{}, fmt.Errorf("open posting period: %w", err)
	}
	return req.insertJournal(ctx, tx, at, period, pack.Edition)
}

// appendEntry adds one derived entry to an already started journal.
func (p journalPoster) appendEntry(ctx context.Context, tx pgx.Tx, journalID int64, day string, entry postingEntry) (int64, []string, error) {
	entries := []postingEntry{entry}
	digests, err := p.postingDigests(entries)
	if err != nil {
		return 0, nil, err
	}
	resolved, rules, err := p.resolveEntries(entries, day)
	if err != nil {
		return 0, nil, err
	}
	id, err := insertPostingEntry(ctx, tx, journalID, resolved[0], p.pack.Currency, digests[0])
	return id, rules, err
}

func (p journalPoster) postingAccounts(entries []postingEntry) ([]int64, error) {
	if len(entries) == 0 {
		return nil, errors.New("journal requires entries")
	}
	ids := make(map[int64]struct{})
	for _, e := range entries {
		if _, err := p.service.authorisedMovement(e.MovementInstruction); err != nil {
			return nil, err
		}
		if len(e.Parts) == 0 {
			return nil, errors.New("entry requires a posting amount")
		}
		for _, part := range e.Parts {
			ids[part.Debit.AccountID] = struct{}{}
			ids[part.Credit.AccountID] = struct{}{}
		}
	}
	delete(ids, 0) // Chart-only side.
	return slices.Collect(maps.Keys(ids)), nil
}

type resolvedEntry struct {
	postingEntry
	effective time.Time
	lines     []postingLine
}

type postingLine struct {
	postingTarget
	code, side, component, bank, taxType string
	minor                                int64
}

func (p journalPoster) resolveEntries(entries []postingEntry, day string) ([]resolvedEntry, []string, error) {
	resolved := make([]resolvedEntry, 0, len(entries))
	var rules []string
	for _, e := range entries {
		effective, err := time.Parse(time.DateOnly, e.EffectiveOn)
		if err != nil {
			return nil, nil, err
		}
		entry := resolvedEntry{postingEntry: e, effective: effective}
		var credits []postingLine
		for _, part := range e.Parts {
			rule, err := p.resolveRule(e.Kind, part, day)
			if err != nil {
				return nil, nil, fmt.Errorf("resolve %s posting: %w", e.Kind, err)
			}
			rules = append(rules, rule.ID)
			minor := part.Amount.MinorUnits()
			if minor == 0 {
				continue
			}
			// A reversal must mirror the recorded chart leaves,
			// including a credit grant or a rule from an earlier edition.
			if part.original != nil {
				rule.Debit, rule.Credit = part.original.credit, part.original.debit
			}
			entry.lines = append(entry.lines, postingLine{part.Debit, rule.Debit, "debit", cmp.Or(part.DebitComponent, part.Component), part.BankAccount, part.TaxType, minor})
			credits = append(credits, postingLine{part.Credit, rule.Credit, "credit", part.Component, part.BankAccount, part.TaxType, minor})
		}
		entry.lines = append(entry.lines, credits...)
		resolved = append(resolved, entry)
	}
	return resolved, rules, nil
}

func (p journalPoster) resolveRule(kind string, part postingPart, day string) (countrypack.PostingRule, error) {
	if kind == NonTaxReceiptKind {
		return p.nonTaxReceiptRule(part)
	}
	if kind == RefundAgencyOffsetKind {
		return p.refundAgencyOffsetRule(part, day)
	}
	rule, err := p.pack.ResolvePostingRule(countrypack.PostingKey{
		Kind: kind, TaxType: part.TaxType, Component: part.Component, BankAccount: part.BankAccount,
		CreditAssessment: part.CreditAssessment, FXLoss: part.FXLoss,
	}, day)
	if kind == setOffKind {
		// Each tax balances against the same general ledger clearing leaf.
		if part.Debit.AccountID == 0 {
			rule.Debit = p.pack.Accounting.SetOff.ClearingAccount
		}
		if part.Credit.AccountID == 0 {
			rule.Credit = p.pack.Accounting.SetOff.ClearingAccount
		}
	}
	if err == nil && kind == refundKind && part.BankAccount != "" && !refundBankMatches(p.pack, part.BankAccount, rule.Credit) {
		return countrypack.PostingRule{}, countrypack.ErrMissingPolicy
	}
	if err != nil || (kind != paymentKind && kind != fxDifferenceKind) {
		return rule, err
	}
	return p.validatePaymentRule(part, rule)
}

func (p journalPoster) validatePaymentRule(part postingPart, rule countrypack.PostingRule) (countrypack.PostingRule, error) {
	// Never fall back to an ordinary payment rule for unidentified money.
	if part.Component == suspenseComponent && !slices.ContainsFunc(p.pack.Accounting.Chart, func(a countrypack.ChartAccount) bool {
		return a.Code == rule.Credit && a.Component == suspenseComponent && !a.TaxpayerLevel
	}) {
		return countrypack.PostingRule{}, countrypack.ErrMissingPolicy
	}
	// A wildcard rule may select a different bank's cash account.
	cash := rule.Debit
	if part.FXLoss {
		cash = rule.Credit
	}
	if !slices.ContainsFunc(p.pack.Accounting.BankAccounts, func(bank countrypack.BankAccount) bool {
		return bank.Code == part.BankAccount && bank.ChartAccount == cash
	}) {
		return countrypack.PostingRule{}, countrypack.ErrMissingPolicy
	}
	return rule, nil
}
