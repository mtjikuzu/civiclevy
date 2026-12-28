package accounting

import (
	"context"
	"errors"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/accounting/acctest"
	"github.com/mtjikuzu/civiclevy/internal/clock"
	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/domain"
	"github.com/mtjikuzu/civiclevy/internal/testpack"
)

type postingFixture struct {
	journalPoster
	store   *Store
	account TaxpayerAccount
	amount  domain.Money
}

func newPostingFixture(t *testing.T, extraKinds ...string) postingFixture {
	t.Helper()
	ctx := t.Context()
	c := clock.NewFixedClock(time.Date(2026, 1, 31, 23, 30, 0, 0, time.UTC))
	p, err := testpack.Default(c)
	if err != nil {
		t.Fatal(err)
	}
	p.Timezone = "Etc/GMT-2"
	st := accountStore(t)
	if err := st.ApplyRuntimeGrants(ctx); err != nil {
		t.Fatal(err)
	}
	if err := LoadChart(ctx, st, p.Accounting.Chart); err != nil {
		t.Fatal(err)
	}
	handle := func(context.Context, MovementInstruction) error { return nil }
	handlers := []MovementHandler{{Kind: testAssessment, Handle: handle}, {Kind: "payment", Handle: handle}}
	for _, kind := range extraKinds {
		handlers = append(handlers, MovementHandler{Kind: kind, Handle: handle})
	}
	service, err := NewService(func(kind string) bool {
		_, err := p.ResolvePostingRule(countrypack.PostingKey{Kind: kind}, p.ValidFrom)
		return err == nil
	}, handlers...)
	if err != nil {
		t.Fatal(err)
	}
	amount, err := p.Money("12.34")
	if err != nil {
		t.Fatal(err)
	}
	f := postingFixture{journalPoster: journalPoster{service: service, pack: p, clock: c}, store: st, amount: amount}
	err = st.WithTx(ctx, func(ctx context.Context, tx pgx.Tx) error {
		key := AccountKey{Registration: "reg-1", TaxType: "vat", Currency: p.Currency}
		var err error
		f.account, err = FindOrOpenAccount(ctx, tx, p, key, "tp-1")
		if err != nil {
			return err
		}
		if _, err = tx.Exec(ctx, acctest.InsertLiability, 42, f.account.ID); err != nil {
			return err
		}
		_, err = tx.Exec(ctx, acctest.InsertCredit, 7, f.account.ID)
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	return f
}

func (f postingFixture) entry(ref string) postingEntry {
	return postingEntry{
		MovementInstruction: MovementInstruction{Kind: testAssessment, Source: testFiling},
		BusinessReference:   ref, EffectiveOn: "2026-01-25",
		Parts: []postingPart{{Amount: f.amount, TaxType: "vat", Component: "TAXLB",
			Debit: postingTarget{AccountID: f.account.ID, LiabilityID: 42}}},
	}
}

func (f postingFixture) payment() postingEntry {
	payment := f.entry("cleared")
	payment.MovementInstruction = MovementInstruction{Kind: "payment", Source: testPayments}
	payment.Parts = []postingPart{{Amount: f.amount, BankAccount: "cash", TaxType: "vat",
		Credit: postingTarget{AccountID: f.account.ID, CreditID: 7}}}
	return payment
}

func (f postingFixture) post(ctx context.Context, entries ...postingEntry) (postedJournal, error) {
	var result postedJournal
	err := f.store.WithTx(ctx, func(ctx context.Context, tx pgx.Tx) error {
		var err error
		result, err = f.postJournal(ctx, tx, journalRequest{Actor: "worker", Correlation: "request", Entries: entries})
		return err
	})
	return result, err
}

func (f postingFixture) openSecondAccount(t *testing.T) int64 {
	t.Helper()
	var other int64
	err := f.store.QueryRow(t.Context(), `INSERT INTO taxpayer_account
		(registration_reference, taxpayer_reference, tax_type, currency)
		VALUES ('reg-2', 'tp-2', 'vat', $1) RETURNING id`, f.pack.Currency).Scan(&other)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.store.Exec(t.Context(), acctest.InsertLiability, 43, other); err != nil {
		t.Fatal(err)
	}
	return other
}

func TestPostJournalUsesLocalPostingMonthAndOneSetOfLines(t *testing.T) {
	t.Parallel()
	f := newPostingFixture(t)
	ctx := t.Context()
	if _, err := f.store.Exec(ctx, "SELECT nextval('journal_reference_seq')"); err != nil {
		t.Fatal(err)
	}
	entry := f.entry("return")
	entry.Parts = append(entry.Parts, entry.Parts[0])
	other := f.openSecondAccount(t)
	entry.Parts[1].Debit = postingTarget{AccountID: other, LiabilityID: 43}
	payment := f.payment()
	j, err := f.post(ctx, entry, payment)
	if err != nil {
		t.Fatal(err)
	}
	if j.Reference != "JRN-000002" || !j.RecordedAt.Equal(f.clock.Now()) {
		t.Fatalf("posted journal = %+v", j)
	}
	var ok bool
	err = f.store.QueryRow(ctx, `SELECT j.posting_period = '2026-02' AND j.recorded_at = $2
		AND j.pack_version = $3 AND e.effective_on = '2026-01-25' AND e.currency = $4
		AND j.actor = 'worker' AND h.actor = j.actor AND m.actor = j.actor
		AND h.recorded_at = j.recorded_at AND m.recorded_at = j.recorded_at
		AND h.correlation_reference = 'request' AND h.metadata->'posting_rules' ? 'cash-payment'
		FROM ledger_journal j JOIN ledger_entry e ON e.journal_id = j.id
		JOIN core.history_record h ON h.target = j.journal_reference
		JOIN core.mutation_audit m ON m.target = h.target
		WHERE j.journal_reference = $1 AND e.business_reference = 'return'`,
		j.Reference, j.RecordedAt, f.pack.Edition, f.pack.Currency).Scan(&ok)
	if err != nil || !ok {
		t.Fatalf("journal dates and evidence = %v, %v", ok, err)
	}
	ledger, err := acctest.Load(ctx, f.store)
	if err != nil {
		t.Fatal(err)
	}
	if ledger.Total != (acctest.Balance{Debit: 3702, Credit: 3702}) || len(ledger.Accounts) != 2 || ledger.Accounts[f.account.Reference].Net() != 0 ||
		ledger.Chart["1100"].Debit != 2468 || ledger.Chart["4100"].Credit != 2468 || ledger.Chart["1030"].Debit != 1234 ||
		ledger.Credits["7"].Credit != 1234 || ledger.Liabilities[acctest.LiabilityComponent{Liability: "42", Component: "TAXLB"}].Debit != 1234 {
		t.Fatalf("unexpected ledger %+v", ledger)
	}
	f.checkRevision(t, 1)
	var revision int
	if err := f.store.QueryRow(ctx, "SELECT revision FROM taxpayer_account WHERE id=$1", other).Scan(&revision); err != nil || revision != 1 {
		t.Fatalf("second account revision = %d, %v", revision, err)
	}
}

func (f postingFixture) checkRevision(t *testing.T, want int) {
	t.Helper()
	var revision, links int
	err := f.store.QueryRow(t.Context(), `SELECT a.revision, count(c.revision)
		FROM taxpayer_account a LEFT JOIN account_chain c ON c.account_id = a.id
		WHERE a.id = $1 GROUP BY a.id`, f.account.ID).Scan(&revision, &links)
	if err != nil || revision != want || links != want {
		t.Fatalf("revision %d, links %d, error %v, want %d", revision, links, err, want)
	}
}

func (f postingFixture) racePosts(t *testing.T, entries [2]postingEntry) [2]postedJournal {
	t.Helper()
	var results [2]postedJournal
	f.raceTransactions(t, func(ctx context.Context, tx pgx.Tx, i int) error {
		var err error
		results[i], err = f.postJournal(ctx, tx, journalRequest{Actor: "worker", Entries: []postingEntry{entries[i]}})
		return err
	})
	return results
}

func (f postingFixture) raceTransactions(t *testing.T, run func(context.Context, pgx.Tx, int) error) {
	t.Helper()
	ctx := t.Context()
	var ready, done sync.WaitGroup
	var errs [2]error
	ready.Add(len(errs))
	for i := range errs {
		done.Go(func() {
			arrive := sync.OnceFunc(ready.Done)
			defer arrive()
			errs[i] = f.store.WithTx(ctx, func(ctx context.Context, tx pgx.Tx) error {
				arrive()
				ready.Wait()
				return run(ctx, tx, i)
			})
		})
	}
	done.Wait()
	if err := errors.Join(errs[:]...); err != nil {
		t.Fatal(err)
	}
}

func TestPostJournalConcurrentRevisionsNeverFork(t *testing.T) {
	t.Parallel()
	f := newPostingFixture(t)
	ctx := t.Context()
	f.racePosts(t, [2]postingEntry{f.entry("first"), f.entry("second")})
	f.checkRevision(t, 2)
	var linked bool
	err := f.store.QueryRow(ctx, `SELECT a.sha256 = b.previous_sha256 AND a.journal_id < b.journal_id
		FROM account_chain a JOIN account_chain b USING(account_id)
		WHERE a.account_id=$1 AND a.revision=1 AND b.revision=2`, f.account.ID).Scan(&linked)
	if err != nil || !linked {
		t.Fatalf("chain follows posting order = %t, %v", linked, err)
	}
}

func (f postingFixture) checkEmpty(t *testing.T) {
	t.Helper()
	f.checkRevision(t, 0)
	var empty bool
	err := f.store.QueryRow(t.Context(), `SELECT NOT EXISTS (SELECT FROM ledger_journal)
		AND NOT EXISTS (SELECT FROM ledger_entry) AND NOT EXISTS (SELECT FROM ledger_line)
		AND NOT EXISTS (SELECT FROM accounting_period) AND NOT EXISTS (SELECT FROM account_chain) AND NOT EXISTS (SELECT FROM accounting.outbox)
		AND NOT EXISTS (SELECT FROM core.history_record WHERE target_kind='ledger_journal')
		AND NOT EXISTS (SELECT FROM core.mutation_audit WHERE target_kind='ledger_journal')`).Scan(&empty)
	if err != nil || !empty {
		t.Fatalf("journal and evidence empty = %t, %v", empty, err)
	}
}

func TestPostJournalMissingRuleRejectsWholeJournal(t *testing.T) {
	t.Parallel()
	f := newPostingFixture(t)
	f.pack.Accounting.PostingRules = slices.DeleteFunc(f.pack.Accounting.PostingRules, func(r countrypack.PostingRule) bool {
		return r.Kind == "payment"
	})
	_, err := f.post(t.Context(), f.entry("first"), f.payment())
	if !errors.Is(err, countrypack.ErrMissingPolicy) {
		t.Fatalf("missing rule returned %v", err)
	}
	f.checkEmpty(t)
}

func TestPostJournalFailureAfterLinesRollsBackRevision(t *testing.T) {
	t.Parallel()
	f := newPostingFixture(t)
	ctx := t.Context()
	entry := f.entry("return")
	err := f.store.WithTx(ctx, func(ctx context.Context, tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `RESET ROLE;
			CREATE FUNCTION accounting.fail_link() RETURNS trigger LANGUAGE plpgsql AS $$
			BEGIN
				IF (SELECT count(*) FROM ledger_line) = 2 THEN
					RAISE EXCEPTION 'injected failure after both lines';
				END IF;
				RETURN NEW;
			END $$;
			CREATE TRIGGER fail_link BEFORE INSERT ON account_chain
				FOR EACH ROW EXECUTE FUNCTION accounting.fail_link();
			SET ROLE civiclevy_accounting_runtime`)
		if err != nil {
			return err
		}
		_, err = f.postJournal(ctx, tx, journalRequest{Actor: "worker", Entries: []postingEntry{entry}})
		return err
	})
	if err == nil || !strings.Contains(err.Error(), "injected failure after both lines") {
		t.Fatalf("chain failure returned %v", err)
	}
	f.checkEmpty(t)
	if _, err := f.post(ctx, entry); err != nil {
		t.Fatal(err)
	}
	f.checkRevision(t, 1)
}

func TestPostJournalRejectsInvalidEntries(t *testing.T) {
	t.Parallel()
	f := newPostingFixture(t)
	ctx := t.Context()
	negative, err := domain.NewMoney(f.pack.Currency, f.pack.FractionalDigits, -1)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.post(ctx); err == nil {
		t.Fatal("empty journal accepted")
	}
	for _, tc := range []struct {
		name   string
		change func(*postingEntry)
		want   error
	}{
		{"inactive", func(e *postingEntry) { e.Kind = testAssessmentReversal }, ErrKindUnknown},
		{"wrong source", func(e *postingEntry) { e.Source = testPayments }, ErrSourceNotAuthorised},
		{"missing account", func(e *postingEntry) { e.Parts[0].Debit.AccountID++ }, domain.ErrNotFound},
		{"missing amount", func(e *postingEntry) { e.Parts = nil }, nil},
		{"wrong unit", func(e *postingEntry) { e.Parts[0].Amount = domain.Money{} }, ErrCurrencyNotLedgerCurrency},
		{"negative amount", func(e *postingEntry) { e.Parts[0].Amount = negative }, nil},
		{"relative date", func(e *postingEntry) { e.EffectiveOn = "today" }, nil},
		{"unassigned taxpayer leaf", func(e *postingEntry) { e.Parts[0].Debit = postingTarget{} }, nil},
	} {
		e := f.entry("invalid")
		tc.change(&e)
		if _, err := f.post(ctx, e); err == nil || (tc.want != nil && !errors.Is(err, tc.want)) {
			t.Errorf("%s returned %v", tc.name, err)
		}
	}
	f.checkEmpty(t)
}

func TestPostJournalCallerRollbackIncludesAuditAndBalanceEvent(t *testing.T) {
	t.Parallel()
	f := newPostingFixture(t)
	abort := errors.New("caller failed")
	err := f.store.WithTx(t.Context(), func(ctx context.Context, tx pgx.Tx) error {
		_, err := f.postJournal(ctx, tx, journalRequest{Actor: "worker", Entries: []postingEntry{f.entry("return")}})
		if err != nil {
			return err
		}
		var balances, settlements int
		if err := tx.QueryRow(ctx, `SELECT
			count(*) FILTER (WHERE event_type = 'io.civiclevy.accounting.account_balance_changed'),
			count(*) FILTER (WHERE event_type = $1) FROM accounting.outbox`, settlementEventType).Scan(&balances, &settlements); err != nil {
			return err
		}
		if balances != 1 || settlements != 1 {
			t.Errorf("before rollback got %d balance and %d settlement events, want one each", balances, settlements)
		}
		return abort
	})
	if !errors.Is(err, abort) {
		t.Fatal(err)
	}
	f.checkEmpty(t)
}

func TestPostJournalZeroAmountKeepsEntryWithoutLines(t *testing.T) {
	t.Parallel()
	f := newPostingFixture(t)
	e := f.entry("nil")
	zero, err := f.pack.Money("0")
	if err != nil {
		t.Fatal(err)
	}
	e.Parts[0].Amount = zero
	j, err := f.post(t.Context(), e)
	if err != nil {
		t.Fatal(err)
	}
	var ok bool
	err = f.store.QueryRow(t.Context(), `SELECT e.nil AND c.account_id=0 AND NOT EXISTS(SELECT FROM ledger_line)
		AND NOT EXISTS(SELECT FROM accounting.outbox)
		FROM ledger_entry e JOIN account_chain c USING (journal_id) WHERE e.id=$1`, j.EntryIDs[0]).Scan(&ok)
	if err != nil || !ok {
		t.Fatalf("nil entry on general chain = %t, %v", ok, err)
	}

	// Race without a taxpayer account lock to serialise the two postings.
	e.BusinessReference = "general"
	e.Parts[0].Debit = postingTarget{}
	got := f.racePosts(t, [2]postingEntry{e, e})
	checkSameJournal(t, got[1], got[0])
	f.checkRevision(t, 0)
}
