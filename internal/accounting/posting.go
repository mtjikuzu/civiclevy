package accounting

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"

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
	Actor          domain.PrincipalID
	Office         string
	Correlation    string
	Entries        []postingEntry
	NewLiabilities []initialDueDate
}

type postingEntry struct {
	MovementInstruction
	BusinessReference string
	EffectiveOn       string
	ReversesEntryID   *int64
	Reason            string
	Parts             []postingPart
	Assessment        *assessmentFacts
}

// A part resolves to a debit and credit of the same size. The targets
// describe the optional subledger references on each side.
type postingPart struct {
	Amount        domain.Money
	TaxType       string
	Component     string
	BankAccount   string
	Debit, Credit postingTarget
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
	at := p.clock.Now().UTC().Truncate(time.Microsecond)
	day, err := p.pack.LocalDay(at)
	if err != nil {
		return postedJournal{}, err
	}
	entries, rules, err := p.resolveEntries(req.Entries, day)
	if err != nil {
		return postedJournal{}, err
	}
	j, err := startJournal(ctx, tx, p.pack, req.Actor, at, day)
	if err != nil {
		return postedJournal{}, fmt.Errorf("insert journal: %w", err)
	}
	for i, entry := range entries {
		id, err := insertPostingEntry(ctx, tx, j.ID, entry, p.pack.Currency, digests[i])
		if err != nil {
			return postedJournal{}, fmt.Errorf("insert %s entry: %w", entry.Kind, err)
		}
		j.EntryIDs = append(j.EntryIDs, id)
	}
	if err := p.finishJournal(ctx, tx, j, req, rules); err != nil {
		return postedJournal{}, err
	}
	return j, nil
}

// Finish only new journals, after every entry has updated the projections.
func (p journalPoster) finishJournal(ctx context.Context, tx pgx.Tx, j postedJournal, req journalRequest, rules []string) error {
	if err := AppendAccountChains(ctx, tx, j.ID); err != nil {
		return err
	}
	// WriteHistory also appends the mutation audit. Freeze both at the journal instant.
	writer := audit.NewWriter(clock.NewFixedClock(j.RecordedAt))
	err := writer.WriteHistory(ctx, tx, audit.HistoryRecord{
		Target: j.Reference, TargetKind: "ledger_journal", Action: "journal_posted",
		Actor: req.Actor, Office: req.Office, CorrelationReference: req.Correlation,
		Outcome: audit.OutcomeSuccess, Channel: audit.ChannelService,
		Metadata: map[string]any{"posting_rules": rules, packVersionKey: p.pack.Edition},
	})
	if err != nil {
		return err
	}
	created, err := recordInitialDueDates(ctx, tx, j.RecordedAt, req.NewLiabilities)
	if err != nil {
		return fmt.Errorf("record liability due dates: %w", err)
	}
	if err := publishBalanceChanges(ctx, tx, j, p.pack.FractionalDigits); err != nil {
		return fmt.Errorf("publish account balances: %w", err)
	}
	if err := publishSettlementChanges(ctx, tx, j, created, p.pack.FractionalDigits); err != nil {
		return fmt.Errorf("publish liability settlements: %w", err)
	}
	return nil
}

func startJournal(ctx context.Context, tx pgx.Tx, pack *countrypack.Pack, actor domain.PrincipalID, at time.Time, day string) (postedJournal, error) {
	period, err := openPeriod(ctx, tx, pack, day, at)
	if err != nil {
		return postedJournal{}, fmt.Errorf("open posting period: %w", err)
	}
	return insertJournal(ctx, tx, actor, at, period, pack.Edition)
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
			rule, err := p.pack.ResolvePostingRule(countrypack.PostingKey{
				Kind: e.Kind, TaxType: part.TaxType, Component: part.Component, BankAccount: part.BankAccount,
			}, day)
			if err != nil {
				return nil, nil, fmt.Errorf("resolve %s posting: %w", e.Kind, err)
			}
			rules = append(rules, rule.ID)
			minor := part.Amount.MinorUnits()
			if minor == 0 {
				continue
			}
			entry.lines = append(entry.lines, postingLine{part.Debit, rule.Debit, "debit", part.Component, part.BankAccount, part.TaxType, minor})
			credits = append(credits, postingLine{part.Credit, rule.Credit, "credit", part.Component, part.BankAccount, part.TaxType, minor})
		}
		entry.lines = append(entry.lines, credits...)
		resolved = append(resolved, entry)
	}
	return resolved, rules, nil
}
