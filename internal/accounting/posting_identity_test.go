package accounting

import (
	"errors"
	"slices"
	"testing"

	"github.com/mtjikuzu/civiclevy/internal/clock"
)

func checkSameJournal(t *testing.T, got, want postedJournal) {
	t.Helper()
	if got.ID != want.ID || got.Reference != want.Reference || !got.RecordedAt.Equal(want.RecordedAt) || !slices.Equal(got.EntryIDs, want.EntryIDs) {
		t.Fatalf("replay = %+v, want %+v", got, want)
	}
}

func (f postingFixture) checkSinglePosting(t *testing.T, entries int) {
	t.Helper()
	f.checkRevision(t, 1)
	var ok bool
	err := f.store.QueryRow(t.Context(), `SELECT (SELECT count(*) FROM ledger_journal) = 1
		AND (SELECT count(*) FROM ledger_entry) = $1
		AND (SELECT count(*) FROM ledger_line) = 2 * $1
		AND (SELECT count(*) FROM core.history_record WHERE target_kind='ledger_journal') = 1
		AND (SELECT count(*) FROM core.mutation_audit WHERE target_kind='ledger_journal') = 1
		AND nextval('journal_reference_seq') = 2`, entries).Scan(&ok)
	if err != nil || !ok {
		t.Fatalf("single journal, lines, evidence and reference = %v, %v", ok, err)
	}
}

func TestPostJournalReplayAcrossDeliveries(t *testing.T) {
	t.Parallel()
	f := newPostingFixture(t)
	ctx := t.Context()
	entries := []postingEntry{f.entry("cleared"), f.payment()}
	entries[0].EventID = "original"
	first, err := f.post(ctx, entries...)
	if err != nil {
		t.Fatal(err)
	}
	f.clock = clock.NewFixedClock(first.RecordedAt.AddDate(0, 1, 0))
	f.pack.Accounting.PostingRules = nil // A replay must not resolve current rules.
	for _, delivery := range []string{"original", "redelivery"} {
		entries[0].EventID = delivery
		got, err := f.post(ctx, entries...)
		if err != nil {
			t.Fatal(err)
		}
		checkSameJournal(t, got, first)
	}
	f.checkSinglePosting(t, len(entries))
}

func TestPostJournalBusinessReferenceConflict(t *testing.T) {
	t.Parallel()
	f := newPostingFixture(t)
	ctx := t.Context()
	const ref = "assessment-1"
	if _, err := f.post(ctx, f.entry(ref)); err != nil {
		t.Fatal(err)
	}
	changed, err := f.pack.Money("12.35")
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name   string
		change func(*postingEntry)
	}{
		{"amount", func(e *postingEntry) { e.Parts[0].Amount = changed }},
		{"effective day", func(e *postingEntry) { e.EffectiveOn = "2026-01-26" }},
		{"reversal", func(e *postingEntry) { id := int64(7); e.ReversesEntryID = &id }},
		{"reason", func(e *postingEntry) { e.Reason = "correction" }},
		{"tax type", func(e *postingEntry) { e.Parts[0].TaxType = "other" }},
		{"component", func(e *postingEntry) { e.Parts[0].Component = "other" }},
		{"bank", func(e *postingEntry) { e.Parts[0].BankAccount = "other" }},
		{"account", func(e *postingEntry) { e.Parts[0].Debit.AccountID++ }},
		{"liability", func(e *postingEntry) { e.Parts[0].Debit.LiabilityID++ }},
		{"credit", func(e *postingEntry) { e.Parts[0].Credit.CreditID++ }},
		{"additional part", func(e *postingEntry) { e.Parts = append(e.Parts, e.Parts[0]) }},
	} {
		entry := f.entry(ref)
		tc.change(&entry)
		if _, err := f.post(ctx, entry); !errors.Is(err, ErrBusinessReferenceConflict) {
			t.Errorf("changed %s returned %v", tc.name, err)
		}
	}
	f.checkSinglePosting(t, 1)
}

func TestPostJournalRejectsMixedAndRepeatedKeys(t *testing.T) {
	t.Parallel()
	f := newPostingFixture(t)
	ctx := t.Context()
	first, second := f.entry("first"), f.entry("second")
	if _, err := f.post(ctx, first); err != nil {
		t.Fatal(err)
	}
	for _, entries := range [][]postingEntry{{first, second}, {second, second}} {
		if _, err := f.post(ctx, entries...); !errors.Is(err, ErrBusinessReferenceConflict) {
			t.Fatalf("mixed or repeated keys returned %v", err)
		}
	}
	f.checkSinglePosting(t, 1)
	if _, err := f.post(ctx, second); err != nil {
		t.Fatal(err)
	}
	if _, err := f.post(ctx, first, second); !errors.Is(err, ErrBusinessReferenceConflict) {
		t.Fatalf("replay across two journals returned %v", err)
	}
	f.checkRevision(t, 2)
}

func TestPostJournalConcurrentReplay(t *testing.T) {
	t.Parallel()
	f := newPostingFixture(t)
	entry := f.entry("race")
	got := f.racePosts(t, [2]postingEntry{entry, entry})
	checkSameJournal(t, got[0], got[1])
	f.checkSinglePosting(t, 1)
}
