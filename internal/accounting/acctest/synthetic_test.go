package acctest_test

import (
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/mtjikuzu/civiclevy/internal/accounting"
	"github.com/mtjikuzu/civiclevy/internal/accounting/acctest"
)

const (
	fieldEntries   = "entries"
	fieldKind      = "kind"
	fieldAmount    = "amount"
	kindPost       = "post"
	kindReverse    = "reverse"
	journalFirst   = "J1"
	journalNil     = "J2"
	journalSecond  = "J3"
	accountFirst   = "A"
	nilHashContent = "[]"
)

var syntheticRequiredOperations = map[acctest.Operation]bool{
	acctest.OpPost: true, acctest.OpReversal: true, acctest.OpReplacement: true,
	acctest.OpNil: true, acctest.OpReplay: true, acctest.OpRetryChanged: true,
	acctest.OpDuplicateDelivery: true, acctest.OpReserve: true, acctest.OpReserveRace: true,
}

func TestSyntheticGeneratorDeterministicAndComplete(t *testing.T) {
	t.Parallel()
	f := acctest.New(t)
	syntheticAssertDeterministic(t, f)
	batch := acctest.SyntheticBatch(f, acctest.SyntheticFixedSeed, 200)
	if len(batch) != 200 {
		t.Fatalf("batch length = %d, want 200", len(batch))
	}
	syntheticAssertBatch(t, f, batch)
}

func syntheticAssertDeterministic(t *testing.T, f acctest.Fixtures) {
	t.Helper()
	first := acctest.Synthetic(f, acctest.SyntheticFixedSeed)
	if !reflect.DeepEqual(first, acctest.Synthetic(f, acctest.SyntheticFixedSeed)) {
		t.Fatal("the same seed produced different sequences")
	}
	if reflect.DeepEqual(first, acctest.Synthetic(f, acctest.SyntheticFixedSeed+1)) {
		t.Fatal("different seeds produced identical sequences")
	}
}

func syntheticAssertBatch(t *testing.T, f acctest.Fixtures, batch []acctest.SyntheticSequence) {
	t.Helper()
	orders := map[int]bool{}
	retries := map[acctest.Outcome]bool{}
	seenBatch := map[acctest.Operation]bool{}
	multi := false
	for _, seq := range batch {
		if len(seq.Accounts) < 1 || len(seq.Accounts) > 2 || len(seq.Steps) < 2 {
			t.Fatalf("sequence %d has %d accounts and %d steps", seq.Seed, len(seq.Accounts), len(seq.Steps))
		}
		multi = multi || len(seq.Accounts) > 1
		syntheticAssertSequence(t, f, seq, orders, retries, seenBatch)
	}
	if len(orders) != 3 {
		t.Fatalf("generator produced race orders %v, want all three interleavings", orders)
	}
	if !retries[acctest.OutcomeHandoffConflict] || !retries[acctest.OutcomeBusinessConflict] {
		t.Fatalf("generator produced retry outcomes %v, want both conflict kinds", retries)
	}
	if !multi {
		t.Fatal("generator produced no sequence across several accounts")
	}
	for op := range syntheticRequiredOperations {
		if !seenBatch[op] {
			t.Fatalf("batch is missing operation %s", op)
		}
	}
}

func syntheticAssertSequence(t *testing.T, f acctest.Fixtures,
	seq acctest.SyntheticSequence, orders map[int]bool, retries map[acctest.Outcome]bool, seen map[acctest.Operation]bool) {
	t.Helper()
	credit, single := int64(-1), int64(-1)
	for _, step := range seq.Steps {
		seen[step.Operation] = true
		if step.Operation == acctest.OpRetryChanged {
			retries[step.Outcome] = true
		}
		if step.Operation == acctest.OpReserveRace {
			orders[step.RaceOrder] = true
			syntheticAssertRace(t, step, credit, single)
		}
		if amount, ok, err := syntheticStepCredit(f, step); err != nil {
			t.Fatal(err)
		} else if ok {
			credit = amount
		}
		if step.Operation == acctest.OpReserve {
			if step.Reservation.Minor <= 0 || step.CreditReference == "" {
				t.Fatalf("invalid reservation step %+v", step)
			}
			single = step.Reservation.Minor
		}
		syntheticAssertStepPayload(t, step)
	}
}

func syntheticStepCredit(f acctest.Fixtures, step acctest.SyntheticStep) (int64, bool, error) {
	if step.Operation != acctest.OpPost {
		return 0, false, nil
	}
	entries, ok := step.Handoff[fieldEntries].([]acctest.Payload)
	if !ok || len(entries) != 1 {
		return 0, false, fmt.Errorf("post step = %+v", step.Handoff)
	}
	amount, _ := entries[0][fieldAmount].(string)
	if !strings.HasPrefix(amount, "-") {
		return 0, false, nil
	}
	parsed, err := f.Pack.Money(strings.TrimPrefix(amount, "-"))
	if err != nil {
		return 0, false, err
	}
	return parsed.MinorUnits(), true, nil
}

func syntheticAssertRace(t *testing.T, step acctest.SyntheticStep, credit, single int64) {
	t.Helper()
	race := step.Race
	if race[0].Minor+race[1].Minor <= 0 || race[0].Reference == race[1].Reference {
		t.Fatalf("invalid race reservations %+v", race)
	}
	if credit <= 0 || single < 0 || single > credit || race[0].Minor > credit-single ||
		race[0].Minor+race[1].Minor <= credit {
		t.Fatalf("race %+v does not exceed credit %d after reservation %d", race, credit, single)
	}
}

func syntheticAssertStepPayload(t *testing.T, step acctest.SyntheticStep) {
	t.Helper()
	if step.Operation == acctest.OpReplacement {
		entries, ok := step.Handoff[fieldEntries].([]acctest.Payload)
		if !ok || len(entries) != 2 || entries[0][fieldKind] != kindReverse || entries[1][fieldKind] != kindPost {
			t.Fatalf("replacement step = %+v", step.Handoff)
		}
	}
	if step.Handoff == nil {
		return
	}
	raw, err := json.Marshal(step.Handoff)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := accounting.ReadLiabilityHandoffRequested(raw); err != nil {
		t.Fatalf("sequence step %s: %v", step.Operation, err)
	}
}

func TestFoldIncludesNilJournalGeneralChain(t *testing.T) {
	t.Parallel()
	lines := []acctest.Line{
		{Journal: journalFirst, Account: accountFirst, LedgerAccount: "1100", Side: acctest.Debit, AmountMinor: 25},
		{Journal: journalFirst, Account: accountFirst, LedgerAccount: "4100", Side: acctest.Credit, AmountMinor: 25},
		{Journal: journalNil, Entry: "nil", NilEntry: true},
		{Journal: journalSecond, Account: accountFirst, LedgerAccount: "2100", Side: acctest.Debit, AmountMinor: 10},
		{Journal: journalSecond, Account: accountFirst, LedgerAccount: "1100", Side: acctest.Credit, AmountMinor: 10},
	}
	got := acctest.Fold(lines)
	chain := got.Chains[acctest.GeneralChain]
	wantHash := sha256.Sum256(append(make([]byte, sha256.Size), []byte(nilHashContent)...))
	if len(chain) != 1 || chain[0].Journal != journalNil || chain[0].Revision != 1 ||
		chain[0].Previous != [sha256.Size]byte{} || chain[0].Hash != wantHash {
		t.Fatalf("nil journal chain = %+v, want hash %x", chain, wantHash)
	}
	if got.Accounts[accountFirst] != (acctest.Balance{Debit: 35, Credit: 35}) || len(got.Liabilities) != 0 {
		t.Fatalf("nil marker changed balances: %+v", got)
	}
}

func TestLoadModelsNilJournalCutoffAndChains(t *testing.T) {
	t.Parallel()
	db := journalDB(t)
	startEntry(t, db, true)
	hash := sha256.Sum256(append(make([]byte, sha256.Size), []byte(nilHashContent)...))
	execSQL(t, db, `INSERT INTO account_chain (account_id, revision, journal_id, previous_sha256, sha256)
		VALUES (0, 1, (SELECT id FROM ledger_journal WHERE journal_reference=$1),
		        decode(repeat('00', 32), 'hex'), $2)`, journalFirst, hash[:])
	execSQL(t, db, commit)
	ctx := t.Context()
	all, err := acctest.Load(ctx, db)
	if err != nil {
		t.Fatal(err)
	}
	if len(all.Chains[acctest.GeneralChain]) != 1 || all.Chains[acctest.GeneralChain][0].Journal != journalFirst {
		t.Fatalf("folded nil journal = %+v", all.Chains)
	}
	chains, err := acctest.LoadChains(ctx, db)
	if err != nil || !reflect.DeepEqual(chains, all.Chains) {
		t.Fatalf("loaded chains = %+v, %v, want %+v", chains, err, all.Chains)
	}
	before, err := acctest.LoadAsOf(ctx, db, time.Date(2026, 2, 16, 11, 59, 59, 0, time.UTC))
	if err != nil || len(before.Chains) != 0 || before.Total != (acctest.Balance{}) {
		t.Fatalf("cutoff before journal = %+v, %v", before, err)
	}
	at, err := acctest.LoadAsOf(ctx, db, time.Date(2026, 2, 16, 12, 0, 0, 0, time.UTC))
	if err != nil || !reflect.DeepEqual(at, all) {
		t.Fatalf("cutoff at journal = %+v, %v, want %+v", at, err, all)
	}
}
