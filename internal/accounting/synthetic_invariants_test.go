package accounting

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/accounting/acctest"
	"github.com/mtjikuzu/civiclevy/internal/clock"
	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/store/storetest"
)

const (
	syntheticKindNone        = "none"
	syntheticEntriesField    = "entries"
	syntheticKindField       = "kind"
	syntheticReversalKind    = "reverse"
	syntheticNegativePrefix  = "-"
	syntheticJournalCountSQL = `SELECT count(*) FROM ledger_journal`
)

type syntheticFixture struct {
	fixtures acctest.Fixtures
	stores   []*Store
	nilMu    *sync.Mutex
}

func newSyntheticFixture(t *testing.T) syntheticFixture {
	t.Helper()
	ctx := t.Context()
	fixtures := acctest.New(t)
	url := storetest.AccountingURL(t)
	stores := make([]*Store, 4)
	for i := range stores {
		st, err := OpenStore(ctx, url)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(st.Close)
		stores[i] = st
	}
	if err := stores[0].ApplyRuntimeGrants(ctx); err != nil {
		t.Fatal(err)
	}
	if err := LoadChart(ctx, stores[0], fixtures.Pack.Accounting.Chart); err != nil {
		t.Fatal(err)
	}
	return syntheticFixture{fixtures: fixtures, stores: stores, nilMu: &sync.Mutex{}}
}

type syntheticClock struct{ at time.Time }

func (c *syntheticClock) Now() time.Time { return c.at }

type syntheticRunner struct {
	fixture   syntheticFixture
	seq       acctest.SyntheticSequence
	worker    int
	clock     *syntheticClock
	service   *Service
	intake    HandoffIntake
	next      int
	applied   map[string]HandoffResult
	creditIDs map[string]int64
}

func newSyntheticRunner(t *testing.T, fixture syntheticFixture, seq acctest.SyntheticSequence, worker int) *syntheticRunner {
	t.Helper()
	clock := &syntheticClock{at: seq.Steps[0].At}
	handlers := append(AssessmentHandlers(fixture.fixtures.Pack, clock), AllocationHandler())
	handlers = append(handlers, ChargeHandlers(fixture.fixtures.Pack, clock)...)
	service, err := NewService(func(kind string) bool {
		_, err := fixture.fixtures.Pack.ResolvePostingRule(countrypack.PostingKey{Kind: kind}, fixture.fixtures.Pack.ValidFrom)
		return err == nil
	}, handlers...)
	if err != nil {
		t.Fatal(err)
	}
	return &syntheticRunner{
		fixture: fixture, seq: seq, worker: worker, clock: clock, service: service,
		intake:    HandoffIntake{Pack: fixture.fixtures.Pack, Clock: clock},
		applied:   make(map[string]HandoffResult),
		creditIDs: make(map[string]int64),
	}
}

func (r *syntheticRunner) store() *Store {
	return r.fixture.stores[r.worker%len(r.fixture.stores)]
}

func (r *syntheticRunner) runAll(ctx context.Context) error {
	return r.runUntil(ctx, len(r.seq.Steps))
}

func (r *syntheticRunner) runUntil(ctx context.Context, stop int) error {
	for r.next < stop {
		if err := r.execute(ctx, r.seq.Steps[r.next]); err != nil {
			return fmt.Errorf("step %d (%s): %w", r.next, r.seq.Steps[r.next].Operation, err)
		}
		r.next++
	}
	return nil
}

func (r *syntheticRunner) execute(ctx context.Context, step acctest.SyntheticStep) error {
	if step.Operation == acctest.OpNil {
		r.fixture.nilMu.Lock()
		defer r.fixture.nilMu.Unlock()
	}
	r.clock.at = step.At
	switch step.Operation {
	case acctest.OpDuplicateDelivery:
		return r.executeDuplicate(ctx, step)
	case acctest.OpPost, acctest.OpReversal, acctest.OpReplacement, acctest.OpNil:
		return r.executeApplied(ctx, step)
	case acctest.OpReplay:
		return r.executeReplay(ctx, step)
	case acctest.OpRetryChanged:
		return r.executeRetry(ctx, step)
	case acctest.OpReserve:
		return r.executeReserve(ctx, step)
	case acctest.OpReserveRace:
		return r.executeRace(ctx, step)
	default:
		return fmt.Errorf("unknown synthetic operation %q", step.Operation)
	}
}

func (r *syntheticRunner) executeApplied(ctx context.Context, step acctest.SyntheticStep) error {
	result, err := r.apply(ctx, step.Handoff)
	if err != nil {
		return err
	}
	if result.Refusal != "" || result.JournalID == 0 || result.Replayed {
		return fmt.Errorf("expected applied handoff, got %+v", result)
	}
	r.applied[syntheticHandoffRef(step)] = result
	return nil
}

func (r *syntheticRunner) executeReplay(ctx context.Context, step acctest.SyntheticStep) error {
	previous, ok := r.applied[step.ReplayOf]
	if !ok {
		return fmt.Errorf("replay of unknown handoff %q", step.ReplayOf)
	}
	result, err := r.apply(ctx, step.Handoff)
	if err != nil {
		return err
	}
	if result.Refusal != "" || !result.Replayed || result.JournalID != previous.JournalID ||
		!result.AppliedAt.Equal(previous.AppliedAt) {
		return fmt.Errorf("replay = %+v, want %+v", result, previous)
	}
	return nil
}

func (r *syntheticRunner) executeReserve(ctx context.Context, step acctest.SyntheticStep) error {
	result, err := r.reserve(ctx, step)
	if err != nil {
		return err
	}
	if result.Refusal != "" || result.ID == 0 || result.State != reservationActive || result.Revision != 1 {
		return fmt.Errorf("reserve = %+v", result)
	}
	return nil
}

func (r *syntheticRunner) apply(ctx context.Context, payload acctest.Payload) (HandoffResult, error) {
	raw, err := json.Marshal(payload)
	if err != nil {
		return HandoffResult{}, err
	}
	var result HandoffResult
	err = r.store().WithTx(ctx, func(ctx context.Context, tx pgx.Tx) error {
		var applyErr error
		result, applyErr = r.intake.Apply(ctx, tx, raw, r.service.PostAssessment)
		return applyErr
	})
	return result, err
}

func (r *syntheticRunner) executeRetry(ctx context.Context, step acctest.SyntheticStep) error {
	result, err := r.apply(ctx, step.Handoff)
	switch step.Outcome {
	case acctest.OutcomeHandoffConflict:
		if err != nil {
			return err
		}
		if result.Refusal != string(step.Outcome) || result.JournalID != 0 {
			return fmt.Errorf("changed handoff retry = %+v, want %s", result, step.Outcome)
		}
		return nil
	case acctest.OutcomeBusinessConflict:
		if !errors.Is(err, ErrBusinessReferenceConflict) {
			return fmt.Errorf("changed business retry: %w (result %+v)", err, result)
		}
		return nil
	default:
		return fmt.Errorf("unknown retry outcome %q", step.Outcome)
	}
}

func (r *syntheticRunner) executeDuplicate(ctx context.Context, step acctest.SyntheticStep) error {
	raw, err := json.Marshal(step.Handoff)
	if err != nil {
		return err
	}
	var results [2]HandoffResult
	var errs [2]error
	var ready, done sync.WaitGroup
	ready.Add(2)
	for i := range 2 {
		store := r.fixture.stores[(r.worker+i)%len(r.fixture.stores)]
		done.Go(func() {
			arrive := sync.OnceFunc(ready.Done)
			defer arrive()
			errs[i] = store.WithTx(ctx, func(ctx context.Context, tx pgx.Tx) error {
				arrive()
				ready.Wait()
				var applyErr error
				results[i], applyErr = r.intake.Apply(ctx, tx, raw, r.service.PostAssessment)
				return applyErr
			})
		})
	}
	done.Wait()
	if err := errors.Join(errs[:]...); err != nil {
		return err
	}
	if results[0].Refusal != "" || results[1].Refusal != "" {
		return fmt.Errorf("duplicate delivery refused: %+v", results)
	}
	if results[0].JournalID == 0 || results[0].JournalID != results[1].JournalID {
		return fmt.Errorf("duplicate delivery journals = %+v", results)
	}
	if results[0].Replayed == results[1].Replayed {
		return fmt.Errorf("duplicate delivery expected one replay: %+v", results)
	}
	applied := results[0]
	if applied.Replayed {
		applied = results[1]
	}
	r.applied[syntheticHandoffRef(step)] = applied
	return nil
}

func (r *syntheticRunner) reserve(ctx context.Context, step acctest.SyntheticStep) (ReservationResult, error) {
	creditID, err := r.creditID(ctx, step)
	if err != nil {
		return ReservationResult{}, err
	}
	var result ReservationResult
	err = r.store().WithTx(ctx, func(ctx context.Context, tx pgx.Tx) error {
		s := CreditReservations{Clock: r.clock, Actor: testPayments}
		var reserveErr error
		result, reserveErr = s.Reserve(ctx, tx, creditID, step.Reservation.Purpose, step.Reservation.Reference, step.Reservation.Minor)
		return reserveErr
	})
	return result, err
}

func (r *syntheticRunner) creditID(ctx context.Context, step acctest.SyntheticStep) (int64, error) {
	if id, ok := r.creditIDs[step.CreditReference]; ok {
		return id, nil
	}
	account := r.seq.Accounts[step.Account]
	var id int64
	err := r.store().QueryRow(ctx, `SELECT c.id FROM credit c
		JOIN taxpayer_account a ON a.id = c.account_id
		WHERE a.registration_reference = $1 AND a.tax_type = $2 AND a.currency = $3
		  AND c.origin = 'assessment' AND c.origin_reference = $4`,
		account.Registration, account.TaxType, account.Currency, step.CreditReference).Scan(&id)
	if err != nil {
		return 0, err
	}
	r.creditIDs[step.CreditReference] = id
	return id, nil
}

func (r *syntheticRunner) executeRace(ctx context.Context, step acctest.SyntheticStep) error {
	creditID, err := r.creditID(ctx, step)
	if err != nil {
		return err
	}
	results, err := r.raceReservations(ctx, creditID, step.Race, step.RaceOrder)
	if err != nil {
		return err
	}
	successes := 0
	for _, result := range results {
		switch {
		case result.Refusal == "" && result.ID != 0 && result.State == reservationActive:
			successes++
		case result.Refusal == insufficientReason && result.ID == 0 && result.State == "" && result.Revision == 0:
		default:
			return fmt.Errorf("unexpected reservation race result %+v", result)
		}
	}
	if successes != 1 {
		return fmt.Errorf("reservation race succeeded %d times: %+v", successes, results)
	}
	return nil
}

func (r *syntheticRunner) raceReservations(ctx context.Context, creditID int64, race [2]acctest.Reservation, order int) ([2]ReservationResult, error) {
	first := r.fixture.stores[r.worker%len(r.fixture.stores)]
	second := r.fixture.stores[(r.worker+1)%len(r.fixture.stores)]
	switch order {
	case 0:
		return r.simultaneousReservations(ctx, first, second, creditID, race)
	case 1:
		return r.orderedReservations(ctx, first, second, creditID, race[0], race[1])
	case 2:
		swapped, err := r.orderedReservations(ctx, second, first, creditID, race[1], race[0])
		return [2]ReservationResult{swapped[1], swapped[0]}, err
	default:
		return [2]ReservationResult{}, fmt.Errorf("unknown race interleaving %d", order)
	}
}

func (r *syntheticRunner) simultaneousReservations(ctx context.Context, first, second *Store,
	creditID int64, race [2]acctest.Reservation) ([2]ReservationResult, error) {
	var results [2]ReservationResult
	var errs [2]error
	var ready, done sync.WaitGroup
	ready.Add(2)
	stores := [2]*Store{first, second}
	for i := range 2 {
		done.Go(func() {
			arrive := sync.OnceFunc(ready.Done)
			defer arrive()
			errs[i] = stores[i].WithTx(ctx, func(ctx context.Context, tx pgx.Tx) error {
				arrive()
				ready.Wait()
				s := CreditReservations{Clock: r.clock, Actor: testPayments}
				var err error
				results[i], err = s.Reserve(ctx, tx, creditID, race[i].Purpose, race[i].Reference, race[i].Minor)
				return err
			})
		})
	}
	done.Wait()
	return results, errors.Join(errs[:]...)
}

func (r *syntheticRunner) orderedReservations(ctx context.Context, first, second *Store,
	creditID int64, firstSpec, secondSpec acctest.Reservation) ([2]ReservationResult, error) {
	var results [2]ReservationResult
	var errs [2]error
	firstReady := make(chan struct{})
	secondStarted := make(chan struct{})
	var firstOnce, secondOnce sync.Once
	signalFirst := func() { firstOnce.Do(func() { close(firstReady) }) }
	signalSecond := func() { secondOnce.Do(func() { close(secondStarted) }) }
	var done sync.WaitGroup
	done.Add(2)
	go func() {
		defer done.Done()
		defer signalFirst()
		errs[0] = first.WithTx(ctx, func(ctx context.Context, tx pgx.Tx) error {
			s := CreditReservations{Clock: r.clock, Actor: testPayments}
			var err error
			results[0], err = s.Reserve(ctx, tx, creditID, firstSpec.Purpose, firstSpec.Reference, firstSpec.Minor)
			if err != nil {
				return err
			}
			signalFirst()
			<-secondStarted
			return nil
		})
	}()
	<-firstReady
	go func() {
		defer done.Done()
		defer signalSecond()
		errs[1] = second.WithTx(ctx, func(ctx context.Context, tx pgx.Tx) error {
			signalSecond()
			s := CreditReservations{Clock: r.clock, Actor: testPayments}
			var err error
			results[1], err = s.Reserve(ctx, tx, creditID, secondSpec.Purpose, secondSpec.Reference, secondSpec.Minor)
			return err
		})
	}()
	done.Wait()
	return results, errors.Join(errs[:]...)
}

func syntheticHandoffRef(step acctest.SyntheticStep) string {
	ref, _ := step.Handoff["handoff_reference"].(string)
	return ref
}

func syntheticExpectedCounts(seqs []acctest.SyntheticSequence) (int, int, int) {
	var journals, entries, reversals int
	for _, seq := range seqs {
		for _, step := range seq.Steps {
			if !syntheticAppliedOperation(step.Operation) {
				continue
			}
			journals++
			reversals += syntheticReversalCount(step)
			items, _ := step.Handoff[syntheticEntriesField].([]acctest.Payload)
			entries += len(items)
		}
	}
	return journals, entries, reversals
}

func syntheticAppliedOperation(operation acctest.Operation) bool {
	switch operation {
	case acctest.OpPost, acctest.OpReversal, acctest.OpReplacement, acctest.OpNil, acctest.OpDuplicateDelivery:
		return true
	default:
		return false
	}
}

func syntheticReversalCount(step acctest.SyntheticStep) int {
	items, _ := step.Handoff[syntheticEntriesField].([]acctest.Payload)
	count := 0
	for _, item := range items {
		if item[syntheticKindField] == syntheticReversalKind {
			count++
		}
	}
	return count
}

func syntheticStepIndex(seq acctest.SyntheticSequence, match func(acctest.SyntheticStep) bool) int {
	for i, step := range seq.Steps {
		if match(step) {
			return i
		}
	}
	return -1
}

func syntheticStepOutcome(operation acctest.Operation, outcome acctest.Outcome) func(acctest.SyntheticStep) bool {
	return func(step acctest.SyntheticStep) bool {
		return step.Operation == operation && step.Outcome == outcome
	}
}

func syntheticCreditPost(step acctest.SyntheticStep) bool {
	if step.Operation != acctest.OpPost || step.Outcome != acctest.OutcomeApplied {
		return false
	}
	entries, _ := step.Handoff[syntheticEntriesField].([]acctest.Payload)
	if len(entries) != 1 {
		return false
	}
	amount, _ := entries[0]["amount"].(string)
	return strings.HasPrefix(amount, syntheticNegativePrefix)
}

func syntheticSequenceStarting(t *testing.T, fixture syntheticFixture,
	match func(acctest.SyntheticSequence) bool) acctest.SyntheticSequence {
	t.Helper()
	for seed := acctest.SyntheticFixedSeed; seed < acctest.SyntheticFixedSeed+512; seed++ {
		seq := acctest.Synthetic(fixture.fixtures, seed)
		if match(seq) {
			return seq
		}
	}
	t.Fatal("no synthetic sequence matches")
	return acctest.SyntheticSequence{}
}

func syntheticFindStep(t *testing.T, fixture syntheticFixture, start int64, used map[int64]bool,
	match func(acctest.SyntheticStep) bool) (acctest.SyntheticSequence, int) {
	t.Helper()
	for seed := start; seed < start+128; seed++ {
		if used[seed] {
			continue
		}
		seq := acctest.Synthetic(fixture.fixtures, seed)
		if index := syntheticStepIndex(seq, match); index >= 0 {
			used[seed] = true
			return seq, index
		}
	}
	t.Fatal("no synthetic step matches")
	return acctest.SyntheticSequence{}, -1
}

func syntheticHasOperation(seq acctest.SyntheticSequence, operation acctest.Operation) bool {
	return syntheticStepIndex(seq, func(step acctest.SyntheticStep) bool {
		return step.Operation == operation
	}) >= 0
}

func syntheticRaceStep(order int) func(acctest.SyntheticStep) bool {
	return func(step acctest.SyntheticStep) bool {
		return step.Operation == acctest.OpReserveRace && step.RaceOrder == order
	}
}

func syntheticAmount(t *testing.T, fixture syntheticFixture, handoff acctest.Payload, entry int) int64 {
	t.Helper()
	items, ok := handoff[syntheticEntriesField].([]acctest.Payload)
	if !ok || entry < 0 || entry >= len(items) {
		t.Fatal("synthetic handoff missing entry")
	}
	text, _ := items[entry]["amount"].(string)
	negative := strings.HasPrefix(text, syntheticNegativePrefix)
	parsed, err := fixture.fixtures.Pack.Money(strings.TrimPrefix(text, syntheticNegativePrefix))
	if err != nil {
		t.Fatalf("parse amount %q: %v", text, err)
	}
	if negative {
		return -parsed.MinorUnits()
	}
	return parsed.MinorUnits()
}

func syntheticAccountKey(account acctest.SyntheticAccount) AccountKey {
	return AccountKey{Registration: account.Registration, TaxType: account.TaxType, Currency: account.Currency}
}

type syntheticAccountRow struct {
	Reference string
	Revision  int
}

func syntheticAccounts(ctx context.Context, t *testing.T, fixture syntheticFixture) map[AccountKey]syntheticAccountRow {
	t.Helper()
	rows, err := fixture.stores[0].Query(ctx,
		`SELECT registration_reference, tax_type, currency, account_reference, revision FROM taxpayer_account`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	accounts := make(map[AccountKey]syntheticAccountRow)
	for rows.Next() {
		var key AccountKey
		var row syntheticAccountRow
		if err := rows.Scan(&key.Registration, &key.TaxType, &key.Currency, &row.Reference, &row.Revision); err != nil {
			t.Fatal(err)
		}
		accounts[key] = row
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return accounts
}

func syntheticCount(ctx context.Context, t *testing.T, st *Store, query string) int {
	t.Helper()
	var count int
	if err := st.QueryRow(ctx, query).Scan(&count); err != nil {
		t.Fatal(err)
	}
	return count
}

func verifySyntheticLedger(ctx context.Context, t *testing.T, fixture syntheticFixture, seqs []acctest.SyntheticSequence, cutoff time.Time) {
	t.Helper()
	st := fixture.stores[0]
	if bad := syntheticCount(ctx, t, st, `SELECT count(*) FROM (
		SELECT j.id FROM ledger_journal j JOIN ledger_entry e ON e.journal_id = j.id
		LEFT JOIN ledger_line l ON l.entry_id = e.id GROUP BY j.id
		HAVING coalesce(sum(CASE WHEN l.side = 'debit' THEN l.amount_minor ELSE 0 END), 0)
		    <> coalesce(sum(CASE WHEN l.side = 'credit' THEN l.amount_minor ELSE 0 END), 0)) bad`); bad != 0 {
		t.Fatalf("%d journals have unequal debits and credits", bad)
	}
	if bad := syntheticCount(ctx, t, st, `SELECT count(*) FROM (
		SELECT e.id FROM ledger_entry e LEFT JOIN ledger_line l ON l.entry_id = e.id
		GROUP BY e.id, e.nil
		HAVING (e.nil AND count(l.id) <> 0)
		    OR (NOT e.nil AND (count(l.id) < 2
		        OR coalesce(sum(CASE WHEN l.side = 'debit' THEN l.amount_minor ELSE 0 END), 0)
		           <> coalesce(sum(CASE WHEN l.side = 'credit' THEN l.amount_minor ELSE 0 END), 0)))) bad`); bad != 0 {
		t.Fatalf("%d entries violate balance or nil rules", bad)
	}
	if bad := syntheticCount(ctx, t, st, `SELECT count(*) FROM (
		SELECT reverses_entry_id FROM ledger_entry WHERE reverses_entry_id IS NOT NULL
		GROUP BY reverses_entry_id HAVING count(*) > 1) bad`); bad != 0 {
		t.Fatalf("%d entries are reversed more than once", bad)
	}
	journals, entries, reversals := syntheticExpectedCounts(seqs)
	if got := syntheticCount(ctx, t, st, syntheticJournalCountSQL); got != journals {
		t.Fatalf("journal count = %d, want %d", got, journals)
	}
	if got := syntheticCount(ctx, t, st, `SELECT count(*) FROM ledger_entry`); got != entries {
		t.Fatalf("entry count = %d, want %d", got, entries)
	}
	if got := syntheticCount(ctx, t, st, `SELECT count(*) FROM ledger_entry WHERE reverses_entry_id IS NOT NULL`); got != reversals {
		t.Fatalf("reversal count = %d, want %d", got, reversals)
	}
	fold, err := acctest.Load(ctx, st)
	if err != nil {
		t.Fatal(err)
	}
	if fold.Total.Debit != fold.Total.Credit {
		t.Fatalf("trial balance debit %d != credit %d", fold.Total.Debit, fold.Total.Credit)
	}
	verifySyntheticProjections(ctx, t, st, fold, cutoff)
	verifySyntheticControls(ctx, t, st, fold)
	chains, err := acctest.LoadChains(ctx, st)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(chains, fold.Chains) {
		t.Fatalf("stored chains differ: stored %d keys, folded %d keys, general %d/%d",
			len(chains), len(fold.Chains), len(chains[acctest.GeneralChain]), len(fold.Chains[acctest.GeneralChain]))
	}
	accounts := syntheticAccounts(ctx, t, fixture)
	for _, row := range accounts {
		if want := len(fold.Chains[row.Reference]); row.Revision != want {
			t.Fatalf("account %s revision = %d, want %d", row.Reference, row.Revision, want)
		}
	}
	verifySyntheticBalances(ctx, t, fixture, seqs, accounts, fold, cutoff)
}

func verifySyntheticProjections(ctx context.Context, t *testing.T, st *Store, fold acctest.Ledger, cutoff time.Time) {
	t.Helper()
	liabilities := make(map[acctest.LiabilityComponent]acctest.Balance)
	rows, err := st.Query(ctx, `SELECT liability_id::text, component, debit_minor, credit_minor FROM liability_balance`)
	if err != nil {
		t.Fatal(err)
	}
	var liability acctest.LiabilityComponent
	var balance acctest.Balance
	var rowErr error
	_, rowErr = pgx.ForEachRow(rows, []any{&liability.Liability, &liability.Component, &balance.Debit, &balance.Credit}, func() error {
		liabilities[liability] = balance
		return nil
	})
	if rowErr != nil {
		t.Fatal(rowErr)
	}
	if !maps.Equal(liabilities, fold.Liabilities) {
		t.Fatalf("liability projections = %+v, want %+v", liabilities, fold.Liabilities)
	}
	type creditProjection struct{ granted, spent, reserved, available int64 }
	projections := make(map[string]creditProjection)
	rows, err = st.Query(ctx, `SELECT credit_id::text, granted_minor, spent_minor, reserved_minor, available_minor FROM credit_balance`)
	if err != nil {
		t.Fatal(err)
	}
	var id string
	var projection creditProjection
	_, rowErr = pgx.ForEachRow(rows, []any{&id, &projection.granted, &projection.spent, &projection.reserved, &projection.available}, func() error {
		projections[id] = projection
		return nil
	})
	if rowErr != nil {
		t.Fatal(rowErr)
	}
	reserved := syntheticReservedAt(ctx, t, st, cutoff)
	credits := make(map[string]acctest.Balance, len(projections))
	for creditID, p := range projections {
		credits[creditID] = acctest.Balance{Debit: p.spent, Credit: p.granted}
		if p.reserved != reserved.credits[creditID] || p.available != p.granted-p.spent-p.reserved {
			t.Fatalf("credit %s projection = %+v, reserved reservations %d", creditID, p, reserved.credits[creditID])
		}
	}
	if !maps.Equal(credits, fold.Credits) {
		t.Fatalf("credit projections = %+v, want %+v", credits, fold.Credits)
	}
}

func verifySyntheticControls(ctx context.Context, t *testing.T, st *Store, fold acctest.Ledger) {
	t.Helper()
	chart := make(map[string]acctest.Balance)
	rows, err := st.Query(ctx, `SELECT ledger_account,
		coalesce(sum(amount_minor) FILTER (WHERE side = 'debit'), 0)::bigint,
		coalesce(sum(amount_minor) FILTER (WHERE side = 'credit'), 0)::bigint
		FROM ledger_line GROUP BY ledger_account`)
	if err != nil {
		t.Fatal(err)
	}
	var code string
	var balance acctest.Balance
	_, rowErr := pgx.ForEachRow(rows, []any{&code, &balance.Debit, &balance.Credit}, func() error {
		chart[code] = balance
		return nil
	})
	if rowErr != nil {
		t.Fatal(rowErr)
	}
	if !maps.Equal(chart, fold.Chart) {
		t.Fatalf("chart totals = %+v, want %+v", chart, fold.Chart)
	}
	controls := make(map[string]acctest.Balance)
	rows, err = st.Query(ctx, `SELECT l.ledger_account,
		coalesce(sum(l.amount_minor) FILTER (WHERE l.side = 'debit'), 0)::bigint,
		coalesce(sum(l.amount_minor) FILTER (WHERE l.side = 'credit'), 0)::bigint
		FROM ledger_line l JOIN taxpayer_account a ON a.id = l.account_id GROUP BY l.ledger_account`)
	if err != nil {
		t.Fatal(err)
	}
	_, rowErr = pgx.ForEachRow(rows, []any{&code, &balance.Debit, &balance.Credit}, func() error {
		controls[code] = balance
		return nil
	})
	if rowErr != nil {
		t.Fatal(rowErr)
	}
	if !maps.Equal(controls, fold.Controls) {
		t.Fatalf("control totals = %+v, want %+v", controls, fold.Controls)
	}
}

type syntheticReservations struct {
	accounts map[string]int64
	credits  map[string]int64
}

func syntheticReservedAt(ctx context.Context, t *testing.T, st *Store, cutoff time.Time) syntheticReservations {
	t.Helper()
	reserved := syntheticReservations{accounts: make(map[string]int64), credits: make(map[string]int64)}
	rows, err := st.Query(ctx, `SELECT a.account_reference, c.id::text, coalesce(sum(r.amount_minor), 0)::bigint
		FROM credit_reservation r JOIN credit c ON c.id = r.credit_id
		JOIN taxpayer_account a ON a.id = c.account_id
		WHERE r.reserved_at <= $1 AND (r.ended_at IS NULL OR r.ended_at > $1)
		GROUP BY a.account_reference, c.id`, cutoff)
	if err != nil {
		t.Fatal(err)
	}
	var ref, creditID string
	var amount int64
	_, rowErr := pgx.ForEachRow(rows, []any{&ref, &creditID, &amount}, func() error {
		reserved.accounts[ref] += amount
		reserved.credits[creditID] = amount
		return nil
	})
	if rowErr != nil {
		t.Fatal(rowErr)
	}
	return reserved
}

type syntheticBalanceCheck struct {
	key           AccountKey
	row           syntheticAccountRow
	want          acctest.Balance
	wantRevision  int
	wantReserved  int64
	wantAvailable int64
	wantKind      string
	wantAmount    int64
	got           BalanceSnapshot
	err           error
}

func verifySyntheticBalances(ctx context.Context, t *testing.T, fixture syntheticFixture,
	seqs []acctest.SyntheticSequence, accounts map[AccountKey]syntheticAccountRow, fold acctest.Ledger, cutoff time.Time) {
	t.Helper()
	reserved := syntheticReservedAt(ctx, t, fixture.stores[0], cutoff)
	checks := syntheticBalanceChecks(t, seqs, accounts, fold, reserved)
	syntheticRunBalanceChecks(ctx, t, fixture, checks, cutoff)
	syntheticAssertBalanceChecks(t, fixture, checks, cutoff)
}

func syntheticBalanceChecks(t *testing.T, seqs []acctest.SyntheticSequence, accounts map[AccountKey]syntheticAccountRow,
	fold acctest.Ledger, reserved syntheticReservations) []syntheticBalanceCheck {
	t.Helper()
	var checks []syntheticBalanceCheck
	for _, seq := range seqs {
		for _, account := range seq.Accounts {
			key := syntheticAccountKey(account)
			row, ok := accounts[key]
			if !ok {
				t.Fatalf("account %s was not opened", key.Registration)
			}
			checks = append(checks, syntheticBalanceCheckFor(key, row, fold, reserved))
		}
	}
	return checks
}

func syntheticBalanceCheckFor(key AccountKey, row syntheticAccountRow,
	fold acctest.Ledger, reserved syntheticReservations) syntheticBalanceCheck {
	check := syntheticBalanceCheck{key: key, row: row, want: fold.Accounts[row.Reference],
		wantRevision: len(fold.Chains[row.Reference]), wantReserved: reserved.accounts[row.Reference]}
	check.wantAvailable = max(max(check.want.Credit-check.want.Debit, 0)-check.wantReserved, 0)
	check.wantKind, check.wantAmount = syntheticExpectedKind(check.want)
	return check
}

func syntheticExpectedKind(balance acctest.Balance) (string, int64) {
	net := balance.Debit - balance.Credit
	switch {
	case net > 0:
		return acctest.Debit, net
	case net < 0:
		return acctest.Credit, -net
	default:
		return syntheticKindNone, 0
	}
}

func syntheticRunBalanceChecks(ctx context.Context, t *testing.T, fixture syntheticFixture,
	checks []syntheticBalanceCheck, cutoff time.Time) {
	t.Helper()
	const workers = 8
	var wait sync.WaitGroup
	for worker := range workers {
		wait.Add(1)
		go func() {
			defer wait.Done()
			query := BalanceQuery{Store: fixture.stores[worker%len(fixture.stores)], Pack: fixture.fixtures.Pack}
			for i := worker; i < len(checks); i += workers {
				checks[i].got, checks[i].err = query.Balance(ctx, checks[i].key, cutoff)
			}
		}()
	}
	wait.Wait()
}

func syntheticAssertBalanceChecks(t *testing.T, fixture syntheticFixture, checks []syntheticBalanceCheck, cutoff time.Time) {
	t.Helper()
	for _, check := range checks {
		if check.err != nil {
			t.Fatalf("balance for %s: %v", check.key.Registration, check.err)
		}
		got, row := check.got, check.row
		if got.Reference != row.Reference || got.Registration != check.key.Registration ||
			got.TaxType != check.key.TaxType || got.Currency != check.key.Currency ||
			got.Revision != check.wantRevision || !got.Cutoff.Equal(cutoff) || got.Kind != check.wantKind ||
			!syntheticMoneyIs(t, fixture, got.Amount, check.wantAmount) ||
			!syntheticMoneyIs(t, fixture, got.Debit, check.want.Debit) ||
			!syntheticMoneyIs(t, fixture, got.Credit, check.want.Credit) ||
			!syntheticMoneyIs(t, fixture, got.ReservedCredit, check.wantReserved) ||
			!syntheticMoneyIs(t, fixture, got.AvailableCredit, check.wantAvailable) {
			t.Fatalf("balance for %s = %+v; want debit %d credit %d reserved %d available %d revision %d kind %s amount %d",
				row.Reference, got, check.want.Debit, check.want.Credit, check.wantReserved,
				check.wantAvailable, check.wantRevision, check.wantKind, check.wantAmount)
		}
	}
}

func syntheticMoneyIs(t *testing.T, fixture syntheticFixture, value string, want int64) bool {
	t.Helper()
	parsed, err := fixture.fixtures.Pack.Money(value)
	if err != nil {
		t.Fatalf("parse money %q: %v", value, err)
	}
	return parsed.MinorUnits() == want
}

func syntheticLatestCutoff(seqs []acctest.SyntheticSequence) time.Time {
	var latest time.Time
	for _, seq := range seqs {
		for _, step := range seq.Steps {
			if step.At.After(latest) {
				latest = step.At
			}
		}
	}
	return latest
}

type syntheticErrors struct {
	mutex sync.Mutex
	first error
}

func (e *syntheticErrors) add(err error) {
	e.mutex.Lock()
	defer e.mutex.Unlock()
	if e.first == nil {
		e.first = err
	}
}

func runSyntheticSequences(ctx context.Context, t *testing.T, fixture syntheticFixture, seqs []acctest.SyntheticSequence) {
	t.Helper()
	const workers = 8
	runners := syntheticPreparedRunners(t, fixture, seqs, workers)
	var wait sync.WaitGroup
	errs := &syntheticErrors{}
	for worker := range workers {
		wait.Add(1)
		go func() {
			defer wait.Done()
			syntheticRunWorker(ctx, runners, seqs, worker, workers, errs)
		}()
	}
	wait.Wait()
	if errs.first != nil {
		t.Fatal(errs.first)
	}
}

func syntheticPreparedRunners(t *testing.T, fixture syntheticFixture, seqs []acctest.SyntheticSequence, workers int) []*syntheticRunner {
	t.Helper()
	runners := make([]*syntheticRunner, len(seqs))
	for i := range seqs {
		runners[i] = newSyntheticRunner(t, fixture, seqs[i], i%workers)
	}
	return runners
}

func syntheticRunWorker(ctx context.Context, runners []*syntheticRunner, seqs []acctest.SyntheticSequence,
	worker, workers int, errs *syntheticErrors) {
	for i := worker; i < len(runners); i += workers {
		if err := runners[i].runAll(ctx); err != nil {
			errs.add(fmt.Errorf("sequence %d: %w", seqs[i].Seed, err))
		}
	}
}

func TestSyntheticSequencesSatisfyJournalInvariants(t *testing.T) {
	t.Parallel()
	fixture := newSyntheticFixture(t)
	ctx := t.Context()
	seqs := acctest.SyntheticBatch(fixture.fixtures, acctest.SyntheticFixedSeed, 200)
	start := clock.RealClock{}.Now()
	runSyntheticSequences(ctx, t, fixture, seqs)
	ran := time.Since(start)
	verifySyntheticLedger(ctx, t, fixture, seqs, syntheticLatestCutoff(seqs))
	elapsed := time.Since(start)
	t.Logf("synthetic generator fixed seed ran 200 sequences in %s; verified in %s", ran, elapsed)
	if elapsed >= 10*time.Second {
		t.Fatalf("synthetic generator took %s, want under 10s", elapsed)
	}
}

func TestSyntheticDuplicateDeliveryAndReversalReplay(t *testing.T) {
	t.Parallel()
	fixture := newSyntheticFixture(t)
	ctx := t.Context()
	seq := syntheticSequenceStarting(t, fixture, func(seq acctest.SyntheticSequence) bool {
		return syntheticStepIndex(seq, syntheticStepOutcome(acctest.OpDuplicateDelivery, acctest.OutcomeApplied)) >= 0 &&
			syntheticStepIndex(seq, syntheticStepOutcome(acctest.OpReplay, acctest.OutcomeReplay)) >= 0
	})
	runner := newSyntheticRunner(t, fixture, seq, 0)
	duplicateAt := syntheticStepIndex(seq, syntheticStepOutcome(acctest.OpDuplicateDelivery, acctest.OutcomeApplied))
	if err := runner.runUntil(ctx, duplicateAt+1); err != nil {
		t.Fatal(err)
	}
	if got := syntheticCount(ctx, t, fixture.stores[0], syntheticJournalCountSQL); got != 1 {
		t.Fatalf("duplicate delivery journals = %d, want 1", got)
	}
	replacementAt := syntheticStepIndex(seq, syntheticStepOutcome(acctest.OpReplacement, acctest.OutcomeApplied))
	if err := runner.runUntil(ctx, replacementAt+1); err != nil {
		t.Fatal(err)
	}
	replayAt := syntheticStepIndex(seq, syntheticStepOutcome(acctest.OpReplay, acctest.OutcomeReplay))
	if err := runner.runUntil(ctx, replayAt+1); err != nil {
		t.Fatal(err)
	}
	if journals := syntheticCount(ctx, t, fixture.stores[0], syntheticJournalCountSQL); journals != 2 {
		t.Fatalf("replayed reversal journals = %d, want 2", journals)
	}
	if entries := syntheticCount(ctx, t, fixture.stores[0], `SELECT count(*) FROM ledger_entry`); entries != 3 {
		t.Fatalf("replayed reversal entries = %d, want 3", entries)
	}
	if reversals := syntheticCount(ctx, t, fixture.stores[0],
		`SELECT count(*) FROM ledger_entry WHERE reverses_entry_id IS NOT NULL`); reversals != 1 {
		t.Fatalf("replayed reversal count = %d, want 1", reversals)
	}
}

func TestSyntheticCompetingReservationsAcrossInterleavings(t *testing.T) {
	t.Parallel()
	fixture := newSyntheticFixture(t)
	ctx := t.Context()
	used := make(map[int64]bool)
	for order := range 3 {
		syntheticAssertCompetingInterleaving(ctx, t, fixture, order, used)
	}
}

func syntheticAssertCompetingInterleaving(ctx context.Context, t *testing.T, fixture syntheticFixture, order int, used map[int64]bool) {
	t.Helper()
	seq, index := syntheticFindStep(t, fixture, acctest.SyntheticFixedSeed+500+int64(order)*37, used, syntheticRaceStep(order))
	runner := newSyntheticRunner(t, fixture, seq, order)
	if err := runner.runAll(ctx); err != nil {
		t.Fatalf("race order %d: %v", order, err)
	}
	step := seq.Steps[index]
	creditID, err := runner.creditID(ctx, step)
	if err != nil {
		t.Fatal(err)
	}
	active, rows, reserved, projected := syntheticRaceReservationCounts(ctx, t, fixture, creditID)
	reserveAt := syntheticStepIndex(seq, syntheticStepOutcome(acctest.OpReserve, acctest.OutcomeReserved))
	if reserveAt < 0 {
		t.Fatal("synthetic sequence has no single reservation")
	}
	wantReserved := seq.Steps[reserveAt].Reservation.Minor + step.Race[0].Minor
	if active != 2 || rows != 2 || reserved != wantReserved {
		t.Fatalf("race order %d reservations active=%d rows=%d reserved=%d", order, active, rows, reserved)
	}
	if projected != reserved {
		t.Fatalf("race order %d projection reserved %d, reservations %d", order, projected, reserved)
	}
}

func syntheticRaceReservationCounts(ctx context.Context, t *testing.T, fixture syntheticFixture, creditID int64) (int, int, int64, int64) {
	t.Helper()
	var active, rows int
	var reserved, projected int64
	err := fixture.stores[0].QueryRow(ctx, `SELECT count(*) FILTER (WHERE state = 'active'), count(*),
		coalesce(sum(amount_minor) FILTER (WHERE state = 'active'), 0)::bigint
		FROM credit_reservation WHERE credit_id = $1`, creditID).Scan(&active, &rows, &reserved)
	if err != nil {
		t.Fatal(err)
	}
	if err := fixture.stores[0].QueryRow(ctx, `SELECT reserved_minor FROM credit_balance WHERE credit_id = $1`, creditID).
		Scan(&projected); err != nil {
		t.Fatal(err)
	}
	return active, rows, reserved, projected
}

func TestSyntheticDirectionFollowsJournalSides(t *testing.T) {
	t.Parallel()
	fixture := newSyntheticFixture(t)
	ctx := t.Context()
	syntheticAssertLiabilityDirection(ctx, t, fixture)
	syntheticAssertCreditDirection(ctx, t, fixture)
}

func syntheticAssertLiabilityDirection(ctx context.Context, t *testing.T, fixture syntheticFixture) {
	t.Helper()
	seq := syntheticSequenceStarting(t, fixture, func(seq acctest.SyntheticSequence) bool {
		return syntheticHasOperation(seq, acctest.OpDuplicateDelivery) && syntheticHasOperation(seq, acctest.OpReplacement)
	})
	runner := newSyntheticRunner(t, fixture, seq, 0)
	query := BalanceQuery{Store: fixture.stores[0], Pack: fixture.fixtures.Pack}
	postAt := syntheticStepIndex(seq, syntheticStepOutcome(acctest.OpDuplicateDelivery, acctest.OutcomeApplied))
	principal := syntheticAmount(t, fixture, seq.Steps[postAt].Handoff, 0)
	if err := runner.runUntil(ctx, postAt+1); err != nil {
		t.Fatal(err)
	}
	accounts := syntheticAccounts(ctx, t, fixture)
	key := syntheticAccountKey(seq.Accounts[0])
	row := accounts[key]
	got, err := query.Balance(ctx, key, seq.Steps[postAt].At)
	if err != nil {
		t.Fatal(err)
	}
	if got.Kind != acctest.Debit || got.Revision != 1 || !syntheticMoneyIs(t, fixture, got.Amount, principal) ||
		!syntheticMoneyIs(t, fixture, got.Debit, principal) || !syntheticMoneyIs(t, fixture, got.Credit, 0) {
		t.Fatalf("assessment direction = %+v", got)
	}
	replacementAt := syntheticStepIndex(seq, syntheticStepOutcome(acctest.OpReplacement, acctest.OutcomeApplied))
	replacement := syntheticAmount(t, fixture, seq.Steps[replacementAt].Handoff, 1)
	if err := runner.runUntil(ctx, replacementAt+1); err != nil {
		t.Fatal(err)
	}
	got, err = query.Balance(ctx, key, seq.Steps[replacementAt].At)
	if err != nil {
		t.Fatal(err)
	}
	if got.Kind != acctest.Debit || got.Revision != 2 ||
		!syntheticMoneyIs(t, fixture, got.Debit, principal+replacement) ||
		!syntheticMoneyIs(t, fixture, got.Credit, principal) ||
		!syntheticMoneyIs(t, fixture, got.Amount, replacement) {
		t.Fatalf("replacement direction = %+v", got)
	}
	foldAfter, err := acctest.Load(ctx, fixture.stores[0])
	if err != nil || foldAfter.Accounts[row.Reference].Net() != replacement {
		t.Fatalf("replacement fold net = %+v, %v", foldAfter.Accounts[row.Reference], err)
	}
}

func syntheticAssertCreditDirection(ctx context.Context, t *testing.T, fixture syntheticFixture) {
	t.Helper()
	seq := syntheticSequenceStarting(t, fixture, func(seq acctest.SyntheticSequence) bool {
		return syntheticStepIndex(seq, syntheticCreditPost) >= 0 && syntheticHasOperation(seq, acctest.OpReserve)
	})
	runner := newSyntheticRunner(t, fixture, seq, 1)
	creditAt := syntheticStepIndex(seq, syntheticCreditPost)
	credit := -syntheticAmount(t, fixture, seq.Steps[creditAt].Handoff, 0)
	reserveAt := syntheticStepIndex(seq, syntheticStepOutcome(acctest.OpReserve, acctest.OutcomeReserved))
	single := seq.Steps[reserveAt].Reservation.Minor
	if err := runner.runUntil(ctx, reserveAt+1); err != nil {
		t.Fatal(err)
	}
	query := BalanceQuery{Store: fixture.stores[0], Pack: fixture.fixtures.Pack}
	key := syntheticAccountKey(seq.Accounts[seq.Steps[reserveAt].Account])
	got, err := query.Balance(ctx, key, seq.Steps[reserveAt].At)
	if err != nil {
		t.Fatal(err)
	}
	if got.Kind != acctest.Credit || got.Revision != 1 ||
		!syntheticMoneyIs(t, fixture, got.Amount, credit) ||
		!syntheticMoneyIs(t, fixture, got.Debit, 0) || !syntheticMoneyIs(t, fixture, got.Credit, credit) ||
		!syntheticMoneyIs(t, fixture, got.ReservedCredit, single) ||
		!syntheticMoneyIs(t, fixture, got.AvailableCredit, credit-single) {
		t.Fatalf("credit direction = %+v", got)
	}
	creditID, err := runner.creditID(ctx, seq.Steps[reserveAt])
	if err != nil {
		t.Fatal(err)
	}
	granted, spent, reserved, available := syntheticCreditProjection(ctx, t, fixture, creditID)
	if granted != credit || spent != 0 || reserved != single || available != credit-single {
		t.Fatalf("credit projection = %d/%d/%d/%d", granted, spent, reserved, available)
	}
}

func syntheticCreditProjection(ctx context.Context, t *testing.T, fixture syntheticFixture, creditID int64) (int64, int64, int64, int64) {
	t.Helper()
	var granted, spent, reserved, available int64
	err := fixture.stores[0].QueryRow(ctx, `SELECT granted_minor, spent_minor, reserved_minor, available_minor
		FROM credit_balance WHERE credit_id = $1`, creditID).Scan(&granted, &spent, &reserved, &available)
	if err != nil {
		t.Fatal(err)
	}
	return granted, spent, reserved, available
}

func TestSyntheticBalanceAtCutoffIsStable(t *testing.T) {
	t.Parallel()
	fixture := newSyntheticFixture(t)
	ctx := t.Context()
	seq := syntheticSequenceStarting(t, fixture, func(seq acctest.SyntheticSequence) bool {
		return syntheticHasOperation(seq, acctest.OpReversal) && syntheticHasOperation(seq, acctest.OpNil)
	})
	runner := newSyntheticRunner(t, fixture, seq, 0)
	postAt := syntheticStepIndex(seq, syntheticStepOutcome(acctest.OpPost, acctest.OutcomeApplied))
	if postAt < 0 {
		t.Fatal("synthetic sequence has no assessment step")
	}
	if err := runner.runUntil(ctx, postAt+1); err != nil {
		t.Fatal(err)
	}
	cutoff := seq.Steps[postAt].At
	query := BalanceQuery{Store: fixture.stores[0], Pack: fixture.fixtures.Pack}
	keys := syntheticAccountKeys(seq)
	before := syntheticSnapshots(ctx, t, query, keys, cutoff)
	if err := runner.runAll(ctx); err != nil {
		t.Fatal(err)
	}
	syntheticAssertCutoffStable(ctx, t, query, keys, cutoff, before)
	finalCutoff := syntheticLatestCutoff([]acctest.SyntheticSequence{seq})
	syntheticAssertFinalChanged(ctx, t, query, keys, finalCutoff, before)
	syntheticAssertHistoricalFold(ctx, t, fixture, keys, cutoff, before)
	verifySyntheticLedger(ctx, t, fixture, []acctest.SyntheticSequence{seq}, finalCutoff)
}

func syntheticAccountKeys(seq acctest.SyntheticSequence) []AccountKey {
	keys := make([]AccountKey, 0, len(seq.Accounts))
	for _, account := range seq.Accounts {
		keys = append(keys, syntheticAccountKey(account))
	}
	return keys
}

func syntheticSnapshots(ctx context.Context, t *testing.T, query BalanceQuery, keys []AccountKey, cutoff time.Time) map[AccountKey]BalanceSnapshot {
	t.Helper()
	snapshots := make(map[AccountKey]BalanceSnapshot, len(keys))
	for _, key := range keys {
		balance, err := query.Balance(ctx, key, cutoff)
		if err != nil {
			t.Fatal(err)
		}
		snapshots[key] = balance
	}
	return snapshots
}

func syntheticAssertCutoffStable(ctx context.Context, t *testing.T, query BalanceQuery,
	keys []AccountKey, cutoff time.Time, before map[AccountKey]BalanceSnapshot) {
	t.Helper()
	for _, key := range keys {
		after, err := query.Balance(ctx, key, cutoff)
		if err != nil {
			t.Fatal(err)
		}
		if after != before[key] {
			t.Fatalf("balance for %s at cutoff changed: before %+v after %+v", key.Registration, before[key], after)
		}
	}
}

func syntheticAssertFinalChanged(ctx context.Context, t *testing.T, query BalanceQuery,
	keys []AccountKey, cutoff time.Time, before map[AccountKey]BalanceSnapshot) {
	t.Helper()
	changed := false
	for _, key := range keys {
		after, err := query.Balance(ctx, key, cutoff)
		if err != nil {
			t.Fatal(err)
		}
		if after != before[key] {
			changed = true
		}
	}
	if !changed {
		t.Fatal("later entries did not change any final balance")
	}
}

type syntheticExpectedSnapshot struct {
	row       syntheticAccountRow
	balance   acctest.Balance
	revision  int
	reserved  int64
	available int64
}

func syntheticSnapshotMatches(t *testing.T, fixture syntheticFixture, got BalanceSnapshot, want syntheticExpectedSnapshot) bool {
	t.Helper()
	kind, amount := syntheticExpectedKind(want.balance)
	return got.Reference == want.row.Reference && got.Revision == want.revision && got.Kind == kind &&
		syntheticMoneyIs(t, fixture, got.Amount, amount) &&
		syntheticMoneyIs(t, fixture, got.Debit, want.balance.Debit) &&
		syntheticMoneyIs(t, fixture, got.Credit, want.balance.Credit) &&
		syntheticMoneyIs(t, fixture, got.ReservedCredit, want.reserved) &&
		syntheticMoneyIs(t, fixture, got.AvailableCredit, want.available)
}

func syntheticAssertHistoricalFold(ctx context.Context, t *testing.T, fixture syntheticFixture,
	keys []AccountKey, cutoff time.Time, before map[AccountKey]BalanceSnapshot) {
	t.Helper()
	past, err := acctest.LoadAsOf(ctx, fixture.stores[0], cutoff)
	if err != nil {
		t.Fatal(err)
	}
	accounts := syntheticAccounts(ctx, t, fixture)
	reserved := syntheticReservedAt(ctx, t, fixture.stores[0], cutoff)
	for _, key := range keys {
		row := accounts[key]
		want := past.Accounts[row.Reference]
		wantReserved := reserved.accounts[row.Reference]
		expected := syntheticExpectedSnapshot{row: row, balance: want, revision: len(past.Chains[row.Reference]),
			reserved: wantReserved, available: max(max(want.Credit-want.Debit, 0)-wantReserved, 0)}
		if !syntheticSnapshotMatches(t, fixture, before[key], expected) {
			t.Fatalf("historical balance for %s = %+v, want %+v", row.Reference, before[key], want)
		}
	}
}

type syntheticFailureCase struct {
	table     string
	operation acctest.Operation
	match     func(acctest.SyntheticStep) bool
	journal   bool
}

var syntheticFailureCases = []syntheticFailureCase{
	{"taxpayer_account", acctest.OpReplacement, syntheticStepOutcome(acctest.OpReplacement, acctest.OutcomeApplied), true},
	{"liability", acctest.OpReplacement, syntheticStepOutcome(acctest.OpReplacement, acctest.OutcomeApplied), true},
	{"liability_balance", acctest.OpReplacement, syntheticStepOutcome(acctest.OpReplacement, acctest.OutcomeApplied), true},
	{"accounting_period", acctest.OpReplacement, syntheticStepOutcome(acctest.OpReplacement, acctest.OutcomeApplied), true},
	{"ledger_journal", acctest.OpPost, syntheticCreditPost, true},
	{"ledger_entry", acctest.OpPost, syntheticCreditPost, true},
	{"ledger_line", acctest.OpPost, syntheticCreditPost, true},
	{"liability_due_date", acctest.OpPost, syntheticCreditPost, true},
	{"account_chain", acctest.OpPost, syntheticCreditPost, true},
	{"history_record", acctest.OpPost, syntheticCreditPost, true},
	{"mutation_audit", acctest.OpPost, syntheticCreditPost, true},
	{"outbox", acctest.OpPost, syntheticCreditPost, true},
	{"assessment", acctest.OpPost, syntheticCreditPost, true},
	{"instruction", acctest.OpPost, syntheticCreditPost, true},
	{"credit", acctest.OpPost, syntheticCreditPost, true},
	{"credit_balance", acctest.OpPost, syntheticCreditPost, true},
	{"credit_reservation", acctest.OpReserve, syntheticStepOutcome(acctest.OpReserve, acctest.OutcomeReserved), false},
	{"instruction_refusal", acctest.OpRetryChanged, syntheticStepOutcome(acctest.OpRetryChanged, acctest.OutcomeHandoffConflict), false},
	{"audit_link", acctest.OpPost, syntheticCreditPost, true},
	{"audit_head", acctest.OpPost, syntheticCreditPost, true},
}

func installSyntheticFailureTriggers(t *testing.T, fixture syntheticFixture) {
	t.Helper()
	ctx := t.Context()
	const (
		triggerInsert       = "BEFORE INSERT"
		triggerInsertUpdate = "BEFORE INSERT OR UPDATE"
	)
	triggers := []struct{ event, table string }{
		{triggerInsertUpdate, "accounting.taxpayer_account"},
		{triggerInsertUpdate, "accounting.liability"},
		{triggerInsertUpdate, "accounting.liability_balance"},
		{triggerInsert, "accounting.liability_due_date"},
		{triggerInsert, "accounting.assessment"},
		{triggerInsert, "accounting.credit"},
		{triggerInsertUpdate, "accounting.credit_balance"},
		{triggerInsertUpdate, "accounting.credit_reservation"},
		{triggerInsert, "accounting.accounting_period"},
		{triggerInsert, "accounting.ledger_journal"},
		{triggerInsert, "accounting.ledger_entry"},
		{triggerInsert, "accounting.ledger_line"},
		{triggerInsert, "accounting.account_chain"},
		{triggerInsert, "accounting.outbox"},
		{triggerInsert, "accounting.instruction"},
		{triggerInsert, "accounting.instruction_refusal"},
		{triggerInsert, "core.history_record"},
		{triggerInsert, "core.mutation_audit"},
		{triggerInsert, "core.audit_link"},
		{triggerInsertUpdate, "core.audit_head"},
	}
	var ddl strings.Builder
	ddl.WriteString(`
		CREATE TABLE accounting.injected_failure (step text PRIMARY KEY);
		REVOKE ALL ON accounting.injected_failure FROM PUBLIC, civiclevy_runtime, civiclevy_accounting_runtime;
		GRANT SELECT ON accounting.injected_failure TO civiclevy_accounting_runtime;
		CREATE FUNCTION accounting.injected_failure_guard() RETURNS trigger
		LANGUAGE plpgsql SECURITY DEFINER SET search_path = pg_catalog AS $$
		BEGIN
			IF EXISTS (SELECT 1 FROM accounting.injected_failure WHERE step = TG_TABLE_NAME) THEN
				RAISE EXCEPTION 'injected write failure at %', TG_TABLE_NAME;
			END IF;
			RETURN NEW;
		END;
		$$;
		REVOKE ALL ON FUNCTION accounting.injected_failure_guard()
			FROM PUBLIC, civiclevy_runtime, civiclevy_accounting_runtime;
		GRANT EXECUTE ON FUNCTION accounting.injected_failure_guard() TO civiclevy_accounting_runtime;
	`)
	for _, trigger := range triggers {
		fmt.Fprintf(&ddl, "CREATE TRIGGER injected_failure_guard %s ON %s\n\t\t\tFOR EACH ROW EXECUTE FUNCTION accounting.injected_failure_guard();\n",
			trigger.event, trigger.table)
	}
	ddl.WriteString("SET ROLE civiclevy_accounting_runtime")
	err := fixture.stores[0].WithTx(ctx, func(ctx context.Context, tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, "RESET ROLE"); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, ddl.String())
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
}

func setSyntheticFailure(ctx context.Context, t *testing.T, fixture syntheticFixture, step string, insert bool) {
	t.Helper()
	err := fixture.stores[0].WithTx(ctx, func(ctx context.Context, tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, "RESET ROLE"); err != nil {
			return err
		}
		var err error
		if insert {
			_, err = tx.Exec(ctx, "INSERT INTO accounting.injected_failure (step) VALUES ($1)", step)
		} else {
			_, err = tx.Exec(ctx, "DELETE FROM accounting.injected_failure WHERE step = $1", step)
		}
		if err != nil {
			return err
		}
		_, err = tx.Exec(ctx, "SET ROLE civiclevy_accounting_runtime")
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
}

func syntheticState(ctx context.Context, t *testing.T, st *Store) string {
	t.Helper()
	var state string
	err := st.QueryRow(ctx, `SELECT concat_ws('|',
		(SELECT count(*) FROM accounting.taxpayer_account),
		(SELECT coalesce(sum(revision), 0) FROM accounting.taxpayer_account),
		(SELECT count(*) FROM accounting.liability),
		(SELECT count(*) FROM accounting.liability_balance),
		(SELECT count(*) FROM accounting.liability_due_date),
		(SELECT count(*) FROM accounting.assessment),
		(SELECT count(*) FROM accounting.credit),
		(SELECT count(*) FROM accounting.credit_balance),
		(SELECT count(*) FROM accounting.credit_reservation),
		(SELECT coalesce(sum(revision), 0) FROM accounting.credit_reservation),
		(SELECT coalesce(sum(reserved_minor), 0) FROM accounting.credit_balance),
		(SELECT count(*) FROM accounting.accounting_period),
		(SELECT count(*) FROM accounting.ledger_journal),
		(SELECT count(*) FROM accounting.ledger_entry),
		(SELECT count(*) FROM accounting.ledger_line),
		(SELECT count(*) FROM accounting.account_chain),
		(SELECT count(*) FROM core.history_record),
		(SELECT count(*) FROM core.mutation_audit),
		(SELECT count(*) FROM core.audit_link),
		(SELECT coalesce(max(position), 0) FROM core.audit_head),
		(SELECT count(*) FROM accounting.outbox),
		(SELECT count(*) FROM accounting.instruction),
		(SELECT count(*) FROM accounting.instruction_refusal))`).Scan(&state)
	if err != nil {
		t.Fatal(err)
	}
	return state
}

type syntheticHead struct {
	Revision int
	Link     acctest.Link
}

func syntheticAccountHead(ctx context.Context, t *testing.T, st *Store, account acctest.SyntheticAccount) syntheticHead {
	t.Helper()
	var id int64
	var revision int
	err := st.QueryRow(ctx, `SELECT id, revision FROM taxpayer_account
		WHERE registration_reference = $1 AND tax_type = $2 AND currency = $3`,
		account.Registration, account.TaxType, account.Currency).Scan(&id, &revision)
	if errors.Is(err, pgx.ErrNoRows) {
		return syntheticHead{}
	}
	if err != nil {
		t.Fatal(err)
	}
	head := syntheticHead{Revision: revision}
	var previous, hash []byte
	err = st.QueryRow(ctx, `SELECT j.journal_reference, c.revision, c.previous_sha256, c.sha256
		FROM account_chain c JOIN ledger_journal j ON j.id = c.journal_id
		WHERE c.account_id = $1 ORDER BY c.revision DESC LIMIT 1`, id).
		Scan(&head.Link.Journal, &head.Link.Revision, &previous, &hash)
	if errors.Is(err, pgx.ErrNoRows) {
		return head
	}
	if err != nil {
		t.Fatal(err)
	}
	copy(head.Link.Previous[:], previous)
	copy(head.Link.Hash[:], hash)
	return head
}

func TestSyntheticInjectedWriteFailuresRollBack(t *testing.T) {
	t.Parallel()
	fixture := newSyntheticFixture(t)
	ctx := t.Context()
	installSyntheticFailureTriggers(t, fixture)
	seqs := make([]acctest.SyntheticSequence, 0, len(syntheticFailureCases))
	used := make(map[int64]bool)
	for i, failure := range syntheticFailureCases {
		seqs = append(seqs, syntheticExerciseFailure(ctx, t, fixture, i, failure, used))
	}
	verifySyntheticLedger(ctx, t, fixture, seqs, syntheticLatestCutoff(seqs))
}

func syntheticExerciseFailure(ctx context.Context, t *testing.T, fixture syntheticFixture,
	index int, failure syntheticFailureCase, used map[int64]bool) acctest.SyntheticSequence {
	t.Helper()
	seedStart := acctest.SyntheticFixedSeed + 1000 + int64(index)*37
	seq, stepIndex := syntheticFindStep(t, fixture, seedStart, used, failure.match)
	runner := newSyntheticRunner(t, fixture, seq, index%len(fixture.stores))
	if err := runner.runUntil(ctx, stepIndex); err != nil {
		t.Fatal(err)
	}
	step := seq.Steps[stepIndex]
	account := seq.Accounts[step.Account]
	beforeState := syntheticState(ctx, t, fixture.stores[0])
	before := syntheticAccountHead(ctx, t, fixture.stores[0], account)
	state := syntheticFailureState{fixture: fixture, runner: runner, step: step, failure: failure,
		account: account, beforeState: beforeState, before: before}
	syntheticAssertFailureRolledBack(ctx, t, state)
	if err := runner.execute(ctx, step); err != nil {
		t.Fatalf("%s re-execution: %v", failure.table, err)
	}
	runner.next++
	after := syntheticAccountHead(ctx, t, fixture.stores[0], account)
	syntheticAssertFailureRevision(ctx, t, state, after)
	if err := runner.runAll(ctx); err != nil {
		t.Fatalf("%s continuation: %v", failure.table, err)
	}
	return seq
}

type syntheticFailureState struct {
	fixture     syntheticFixture
	runner      *syntheticRunner
	step        acctest.SyntheticStep
	failure     syntheticFailureCase
	account     acctest.SyntheticAccount
	beforeState string
	before      syntheticHead
}

func syntheticAssertFailureRolledBack(ctx context.Context, t *testing.T, state syntheticFailureState) {
	t.Helper()
	setSyntheticFailure(ctx, t, state.fixture, state.failure.table, true)
	err := state.runner.execute(ctx, state.step)
	setSyntheticFailure(ctx, t, state.fixture, state.failure.table, false)
	if err == nil || !strings.Contains(err.Error(), "injected write failure at "+state.failure.table) {
		t.Fatalf("%s failure returned %v", state.failure.table, err)
	}
	if after := syntheticState(ctx, t, state.fixture.stores[0]); after != state.beforeState {
		t.Fatalf("%s failure left partial state: %s != %s", state.failure.table, after, state.beforeState)
	}
	if after := syntheticAccountHead(ctx, t, state.fixture.stores[0], state.account); after.Revision != state.before.Revision ||
		after.Link.Revision != state.before.Link.Revision {
		t.Fatalf("%s failure advanced account revision from %d to %d",
			state.failure.table, state.before.Revision, after.Revision)
	}
}

func syntheticAssertFailureRevision(ctx context.Context, t *testing.T, state syntheticFailureState, after syntheticHead) {
	t.Helper()
	if state.failure.operation == acctest.OpReserve {
		syntheticAssertReservationApplied(ctx, t, state.fixture, state.runner, state.step, state.failure.table)
		if after.Revision != state.before.Revision {
			t.Fatalf("%s reservation changed account revision", state.failure.table)
		}
		return
	}
	if state.failure.journal {
		if after.Revision != state.before.Revision+1 || after.Link.Revision != state.before.Link.Revision+1 ||
			after.Link.Previous != state.before.Link.Hash || after.Link.Journal == "" {
			t.Fatalf("%s next revision gap: before %+v after %+v", state.failure.table, state.before, after)
		}
		return
	}
	if after.Revision != state.before.Revision {
		t.Fatalf("%s refusal changed account revision", state.failure.table)
	}
}

func syntheticAssertReservationApplied(ctx context.Context, t *testing.T, fixture syntheticFixture,
	runner *syntheticRunner, step acctest.SyntheticStep, table string) {
	t.Helper()
	creditID, err := runner.creditID(ctx, step)
	if err != nil {
		t.Fatal(err)
	}
	var reserved int64
	var rows, revision int
	err = fixture.stores[0].QueryRow(ctx, `SELECT b.reserved_minor,
		(SELECT count(*) FROM credit_reservation r WHERE r.credit_id = b.credit_id),
		(SELECT coalesce(max(revision), 0) FROM credit_reservation r WHERE r.credit_id = b.credit_id)
		FROM credit_balance b WHERE b.credit_id = $1`, creditID).Scan(&reserved, &rows, &revision)
	if err != nil {
		t.Fatal(err)
	}
	if reserved != step.Reservation.Minor {
		t.Fatalf("%s reservation reserved %d, want %d", table, reserved, step.Reservation.Minor)
	}
	if rows != 1 || revision != 1 {
		t.Fatalf("%s reservation rows %d revision %d, want one row at revision 1", table, rows, revision)
	}
}
