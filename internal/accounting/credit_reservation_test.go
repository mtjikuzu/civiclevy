package accounting

import (
	"context"
	"errors"
	"net/http"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/accounting/acctest"
	"github.com/mtjikuzu/civiclevy/internal/accounting/allocation"
	"github.com/mtjikuzu/civiclevy/internal/api"
	"github.com/mtjikuzu/civiclevy/internal/clock"
	"github.com/mtjikuzu/civiclevy/internal/domain"
)

const (
	testCreditID       = 7
	reservationPurpose = "refund"
	insufficientReason = "credit_insufficient"
	allocationKind     = "allocation"
	reallocationKind   = "reallocation"
)

type reservationFixture struct {
	postingFixture
	CreditReservations
}

func newReservationFixture(t *testing.T) reservationFixture {
	t.Helper()
	f := newPostingFixture(t)
	amount, err := f.pack.Money("100.00")
	if err != nil {
		t.Fatal(err)
	}
	f.amount = amount
	if _, err := f.post(t.Context(), f.payment()); err != nil {
		t.Fatal(err)
	}
	for _, kind := range []string{allocationKind, reallocationKind} {
		m := f.service.movements[kind]
		m.handle = func(context.Context, MovementInstruction) error { return nil }
		f.service.movements[kind] = m
	}
	return reservationFixture{f, CreditReservations{Clock: f.clock, Actor: testPayments}}
}

func (f reservationFixture) reserve(t *testing.T, ref string, minor int64) ReservationResult {
	t.Helper()
	var result ReservationResult
	err := f.store.WithTx(t.Context(), func(ctx context.Context, tx pgx.Tx) error {
		var err error
		result, err = f.Reserve(ctx, tx, testCreditID, reservationPurpose, ref, minor)
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	return result
}

func (f reservationFixture) checkBalance(t *testing.T, at time.Time, reserved, available int64) {
	t.Helper()
	key := AccountKey{Registration: "reg-1", TaxType: "vat", Currency: f.pack.Currency}
	b, err := ReadCreditBalance(t.Context(), f.store, key, at)
	if err != nil || b.ReservedMinor != reserved || b.AvailableMinor != available {
		t.Fatalf("balance at %v = %+v, %v, want reserved %d available %d", at, b, err, reserved, available)
	}
}

func TestCompetingCreditReservationsCommitOneRefusal(t *testing.T) {
	t.Parallel()
	f := newReservationFixture(t)
	var results [2]ReservationResult
	f.raceTransactions(t, func(ctx context.Context, tx pgx.Tx, i int) error {
		var err error
		results[i], err = f.Reserve(ctx, tx, testCreditID, reservationPurpose, []string{"A", "B"}[i], 7000)
		return err
	})
	if results[0].Refusal != "" {
		results[0], results[1] = results[1], results[0]
	}
	if results[0].ID == 0 || results[0].State != "active" || results[0].Revision != 1 ||
		results[1] != (ReservationResult{Refusal: insufficientReason}) {
		t.Fatalf("expected one reservation and one refusal, got %+v", results)
	}
	f.checkBalance(t, f.Clock.Now(), 7000, 3000)
}

func TestCreditReservationBalanceAndRelease(t *testing.T) {
	t.Parallel()
	f := newReservationFixture(t)
	const ref = "claim"
	at := f.Clock.Now().Add(time.Minute)
	f.Clock = clock.NewFixedClock(at)
	r := f.reserve(t, ref, 3000)
	if replay := f.reserve(t, ref, 3000); replay != r {
		t.Fatalf("replay = %+v, want %+v", replay, r)
	}
	f.checkBalance(t, f.clock.Now(), 0, 10000)
	f.checkBalance(t, at, 3000, 7000)
	f.Clock = clock.NewFixedClock(at.Add(time.Minute))
	release := func(revision int) error {
		return f.store.WithTx(t.Context(), func(ctx context.Context, tx pgx.Tx) error {
			return f.Release(ctx, tx, r.ID, revision)
		})
	}
	if err := release(0); !errors.Is(err, domain.ErrConflict) {
		t.Fatalf("stale release = %v", err)
	}
	if err := release(r.Revision); err != nil {
		t.Fatal(err)
	}
	if err := release(r.Revision + 1); !errors.Is(err, domain.ErrConflict) {
		t.Fatalf("second release = %v", err)
	}
	f.checkBalance(t, at, 3000, 7000)
	f.checkBalance(t, f.Clock.Now(), 0, 10000)
	var count int
	err := f.store.QueryRow(t.Context(), `SELECT count(*) FROM core.history_record
		WHERE target_kind='credit_reservation' AND correlation_reference=$1
		AND (next_state='active' AND target_revision=1 OR next_state='released' AND target_revision=2)`, ref).Scan(&count)
	if err != nil || count != 2 {
		t.Fatalf("reservation history = %d, %v", count, err)
	}
}

func (f reservationFixture) spend(kind, ref string, amount domain.Money) postingEntry {
	e := f.entry(ref)
	e.MovementInstruction = MovementInstruction{Kind: kind, Source: accountingSource}
	part := &e.Parts[0]
	part.Amount = amount
	part.Credit = part.Debit
	part.Debit = postingTarget{AccountID: f.account.ID, CreditID: testCreditID}
	if kind == reallocationKind {
		part.Credit = postingTarget{AccountID: f.account.ID, CreditID: 8}
	}
	return e
}

func TestSweepAllocatesOnlyUnreservedCredit(t *testing.T) {
	t.Parallel()
	f := newReservationFixture(t)
	ctx := t.Context()
	if _, err := f.post(ctx, f.entry("debt")); err != nil {
		t.Fatal(err)
	}
	f.reserve(t, "held", 3000)
	if err := f.store.WithTx(ctx, f.allocateAvailable); err != nil {
		t.Fatal(err)
	}
	if got := f.reserve(t, "extra", 1); got.Refusal != insufficientReason {
		t.Fatalf("reservation after sweep = %+v", got)
	}
	if _, err := f.store.Exec(ctx, acctest.InsertCredit, 8, f.account.ID); err != nil {
		t.Fatal(err)
	}
	one, err := f.pack.Money("0.01")
	if err != nil {
		t.Fatal(err)
	}
	for _, kind := range []string{allocationKind, reallocationKind} {
		_, err = f.post(ctx, f.spend(kind, "stale", one))
		fields, ok := api.ConflictFields(err)
		if !ok || api.Status(err) != http.StatusConflict || fields[0].Reason != "credit_reserved" {
			t.Fatalf("%s against reserved remainder = %v (%v)", kind, err, fields)
		}
	}
}

func (f reservationFixture) allocateAvailable(ctx context.Context, tx pgx.Tx) error {
	credits, err := SpendableCredits(ctx, tx, f.account.ID, f.pack)
	if err != nil {
		return err
	}
	if len(credits) != 1 || credits[0].ID != testCreditID {
		return errors.New("missing sweep credit")
	}
	debt := allocation.Component{LiabilityReference: "debt", Code: "TAXLB", Open: f.amount}
	plan, err := allocation.Allocate([]allocation.Component{debt}, credits[0].Available, allocation.Policy{ComponentOrder: []string{debt.Code}})
	if err != nil {
		return err
	}
	if len(plan.Allocations) != 1 || plan.Allocations[0].Amount.MinorUnits() != 7000 {
		return errors.New("sweep did not use exactly the available amount")
	}
	entry := f.spend(allocationKind, "sweep", plan.Allocations[0].Amount)
	_, err = f.postJournal(ctx, tx, journalRequest{Actor: accountingSource, Entries: []postingEntry{entry}})
	if err != nil {
		return err
	}
	remaining, err := SpendableCredits(ctx, tx, f.account.ID, f.pack)
	if len(remaining) != 0 {
		return errors.New("reserved remainder still eligible for sweep")
	}
	return err
}

func TestConsumeCreditReservationRequiresMatchingSpend(t *testing.T) {
	t.Parallel()
	f := newReservationFixture(t)
	r := f.reserve(t, "consume", 10000)
	consume := func(post func(context.Context, pgx.Tx) error) error {
		return f.store.WithTx(t.Context(), func(ctx context.Context, tx pgx.Tx) error {
			return f.Consume(ctx, tx, r.ID, r.Revision, post)
		})
	}
	if err := consume(nil); !errors.Is(err, domain.ErrInvalid) {
		t.Fatalf("missing posting = %v", err)
	}
	if err := consume(func(context.Context, pgx.Tx) error { return domain.ErrUnavailable }); !errors.Is(err, domain.ErrUnavailable) {
		t.Fatalf("failed posting = %v", err)
	}
	if err := consume(func(context.Context, pgx.Tx) error { return nil }); err == nil {
		t.Fatal("consumed without a journal debit")
	}
	f.checkBalance(t, f.Clock.Now(), 10000, 0)
	err := consume(func(ctx context.Context, tx pgx.Tx) error {
		entry := f.spend(allocationKind, "consume", f.amount)
		_, err := f.postJournal(ctx, tx, journalRequest{Actor: accountingSource, Entries: []postingEntry{entry}})
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	var ok bool
	err = f.store.QueryRow(t.Context(), `SELECT r.state='consumed' AND r.revision=2
		AND b.spent_minor=r.amount_minor AND b.reserved_minor=0 AND b.available_minor=0
		FROM credit_reservation r JOIN credit_balance b USING(credit_id) WHERE r.id=$1`, r.ID).Scan(&ok)
	if err != nil || !ok {
		t.Fatalf("consumed credit = %t, %v", ok, err)
	}
}

func TestCreditReservationValidationAndBalanceEvent(t *testing.T) {
	t.Parallel()
	f := newReservationFixture(t)
	ctx := t.Context()
	const ref = "pending"
	f.reserve(t, ref, 3000)
	for _, tc := range []struct {
		credit, amount int64
		want           error
	}{
		{testCreditID, 0, domain.ErrInvalid},
		{testCreditID, 3001, ErrBusinessReferenceConflict},
		{999, 1, domain.ErrNotFound},
	} {
		err := f.store.WithTx(ctx, func(ctx context.Context, tx pgx.Tx) error {
			_, err := f.Reserve(ctx, tx, tc.credit, reservationPurpose, ref, tc.amount)
			return err
		})
		if !errors.Is(err, tc.want) {
			t.Fatalf("reserve %+v = %v", tc, err)
		}
	}
	debit := f.entry("charge")
	ten, err := f.pack.Money("10.00")
	if err != nil {
		t.Fatal(err)
	}
	debit.Parts[0].Amount = ten
	j, err := f.post(ctx, debit)
	if err != nil {
		t.Fatal(err)
	}
	events := f.balanceEvents(t, j)
	if len(events) != 1 || events[0].Data.AvailableCredit != "60.00" {
		t.Fatalf("balance after debit = %+v", events)
	}
	f.checkBalance(t, f.Clock.Now(), 3000, 6000)
}

func TestReservationDoesNotInventMissingAccountOrCredit(t *testing.T) {
	t.Parallel()
	f := newPostingFixture(t)
	ctx := t.Context()
	key := AccountKey{Registration: "missing", TaxType: "vat", Currency: f.pack.Currency}
	if _, err := ReadCreditBalance(ctx, f.store, key, f.clock.Now()); !errors.Is(err, domain.ErrNotFound) {
		t.Fatalf("unknown registration = %v", err)
	}
	s := CreditReservations{Clock: f.clock, Actor: testPayments}
	err := f.store.WithTx(ctx, func(ctx context.Context, tx pgx.Tx) error {
		if _, err := SpendableCredits(ctx, tx, 999, f.pack); !errors.Is(err, domain.ErrNotFound) {
			return errors.New("unknown account returned spendable credits")
		}
		if err := s.Release(ctx, tx, 999, 1); !errors.Is(err, domain.ErrNotFound) {
			return errors.New("unknown reservation released")
		}
		r, err := s.Reserve(ctx, tx, testCreditID, reservationPurpose, "no-grant", 1)
		if err != nil {
			return err
		}
		if r.Refusal != insufficientReason {
			return errors.New("reserved credit before grant")
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}
