package accounting

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"strconv"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/mtjikuzu/civiclevy/internal/audit"
	"github.com/mtjikuzu/civiclevy/internal/clock"
	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/domain"
)

func snapshotKey(f postingFixture) AccountKey {
	return AccountKey{Registration: "reg-1", TaxType: "vat", Currency: f.pack.Currency}
}

func snapshotBalanceAt(t *testing.T, f postingFixture, key AccountKey, cutoff time.Time) BalanceSnapshot {
	t.Helper()
	b, err := BalanceQuery{Store: f.store, Pack: f.pack}.Balance(t.Context(), key, cutoff)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func minorOf(t *testing.T, pack *countrypack.Pack, value string) int64 {
	t.Helper()
	m, err := pack.Money(value)
	if err != nil {
		t.Fatal(err)
	}
	return m.MinorUnits()
}

func assertSnapshotMatchesBalance(t *testing.T, pack *countrypack.Pack, s AccountSnapshot, b BalanceSnapshot) {
	t.Helper()
	if !s.Cutoff.Equal(b.Cutoff) || s.Revision != b.Revision ||
		s.DebitMinor != minorOf(t, pack, b.Debit) || s.CreditMinor != minorOf(t, pack, b.Credit) ||
		s.ReservedMinor != minorOf(t, pack, b.ReservedCredit) ||
		s.AvailableMinor != minorOf(t, pack, b.AvailableCredit) {
		t.Fatalf("snapshot %+v matches balance %+v", s, b)
	}
	net := s.NetMinor
	if net < 0 {
		net = -net
	}
	if net != minorOf(t, pack, b.Amount) {
		t.Fatalf("snapshot net %d matches balance amount %s", s.NetMinor, b.Amount)
	}
}

func TestAccountSnapshotMatchesBalanceQueryAtCutoff(t *testing.T) {
	t.Parallel()
	f := newReservationFixture(t)
	ctx := t.Context()
	debt := f.entry("debt")
	amount, err := f.pack.Money("12.34")
	if err != nil {
		t.Fatal(err)
	}
	debt.Parts[0].Amount = amount
	if _, err := f.post(ctx, debt); err != nil {
		t.Fatal(err)
	}
	if r := f.reserve(t, "held", 3000); r.State != reservationActive {
		t.Fatalf("reserve = %+v", r)
	}
	asOf, err := f.pack.LocalDay(f.clock.Now())
	if err != nil {
		t.Fatal(err)
	}
	w := jobWorker(t, f.store, f.clock.Now())
	run, err := w.SnapshotAccounts(ctx, f.pack, asOf)
	if err != nil || run.State != finished {
		t.Fatalf("snapshot run = %+v, %v", run, err)
	}
	s, err := ReadAccountSnapshot(ctx, f.store, f.account.Reference, run.Cutoff)
	if err != nil {
		t.Fatal(err)
	}
	balance := snapshotBalanceAt(t, f.postingFixture, snapshotKey(f.postingFixture), run.Cutoff)
	assertSnapshotMatchesBalance(t, f.pack, s, balance)
	if s.NetMinor != 1234-10000 || s.CollectableArrearsMinor != 1234 ||
		s.ReservedMinor != 3000 || s.AvailableMinor != 5766 {
		t.Fatalf("snapshot figures = %+v", s)
	}
	var taxlb, unassigned AccountSnapshotComponent
	for _, c := range s.Components {
		switch c.Component {
		case "TAXLB":
			taxlb = c
		case "":
			unassigned = c
		}
	}
	if taxlb != (AccountSnapshotComponent{"TAXLB", 1234, 0, 1234}) ||
		unassigned != (AccountSnapshotComponent{"", 0, 10000, -10000}) {
		t.Fatalf("component balances = %+v", s.Components)
	}
	if _, err := ReadAccountSnapshot(ctx, f.store, "unknown", run.Cutoff); !errors.Is(err, domain.ErrNotFound) {
		t.Fatalf("unknown snapshot = %v", err)
	}
	if _, err := ReadAccountSnapshot(ctx, f.store, f.account.Reference, run.Cutoff.Add(time.Second)); !errors.Is(err, domain.ErrNotFound) {
		t.Fatalf("missing cutoff snapshot = %v", err)
	}
}

func TestAccountSnapshotUnchangedByLaterBackdatedPosting(t *testing.T) {
	t.Parallel()
	f := newPostingFixture(t)
	ctx := t.Context()
	firstAt := f.clock.Now()
	if _, err := f.post(ctx, f.entry("first")); err != nil {
		t.Fatal(err)
	}
	asOf, err := f.pack.LocalDay(firstAt)
	if err != nil {
		t.Fatal(err)
	}
	w := jobWorker(t, f.store, firstAt)
	firstRun, err := w.SnapshotAccounts(ctx, f.pack, asOf)
	if err != nil {
		t.Fatal(err)
	}
	before, err := ReadAccountSnapshot(ctx, f.store, f.account.Reference, firstRun.Cutoff)
	if err != nil {
		t.Fatal(err)
	}
	balanceBefore := snapshotBalanceAt(t, f, snapshotKey(f), firstRun.Cutoff)

	laterAt := firstAt.Add(time.Hour)
	f.clock = clock.NewFixedClock(laterAt)
	backdated := f.entry("backdated")
	backdated.EffectiveOn = "2026-01-20"
	if _, err := f.post(ctx, backdated); err != nil {
		t.Fatal(err)
	}
	after, err := ReadAccountSnapshot(ctx, f.store, f.account.Reference, firstRun.Cutoff)
	if err != nil {
		t.Fatal(err)
	}
	if after.AccountID != before.AccountID || after.Revision != before.Revision ||
		after.DebitMinor != before.DebitMinor || after.Components == nil ||
		len(after.Components) != len(before.Components) || after.Components[0] != before.Components[0] {
		t.Fatalf("earlier snapshot changed from %+v to %+v", before, after)
	}
	if got := snapshotBalanceAt(t, f, snapshotKey(f), firstRun.Cutoff); got != balanceBefore {
		t.Fatalf("earlier balance changed from %+v to %+v", balanceBefore, got)
	}
	secondWorker := jobWorker(t, f.store, laterAt)
	secondRun, err := secondWorker.Start(ctx, accountSnapshotsKind, asOf, f.pack.Edition)
	if err != nil {
		t.Fatal(err)
	}
	if err := secondWorker.Run(ctx, accountSnapshotsKind, secondRun.ID, accountSnapshotItem(f.pack)); err != nil {
		t.Fatal(err)
	}
	laterSnapshot, err := ReadAccountSnapshot(ctx, f.store, f.account.Reference, secondRun.Cutoff)
	if err != nil || laterSnapshot.DebitMinor != before.DebitMinor+1234 || laterSnapshot.Revision != 2 {
		t.Fatalf("later snapshot = %+v, %v", laterSnapshot, err)
	}
}

func localDayOf(t *testing.T, pack *countrypack.Pack, at time.Time) string {
	t.Helper()
	day, err := pack.LocalDay(at)
	if err != nil {
		t.Fatal(err)
	}
	return day
}

func snapshotCount(t *testing.T, f postingFixture) int {
	t.Helper()
	var count int
	if err := f.store.QueryRow(t.Context(), `SELECT count(*) FROM account_snapshot`).Scan(&count); err != nil {
		t.Fatal(err)
	}
	return count
}

func requireSnapshot(t *testing.T, f postingFixture, account string, cutoff time.Time) AccountSnapshot {
	t.Helper()
	snapshot, err := ReadAccountSnapshot(t.Context(), f.store, account, cutoff)
	if err != nil {
		t.Fatal(err)
	}
	return snapshot
}

func requireSnapshotRun(t *testing.T, w *JobWorker, f postingFixture, asOf string) JobRun {
	t.Helper()
	run, err := w.SnapshotAccounts(t.Context(), f.pack, asOf)
	if err != nil || run.State != finished {
		t.Fatalf("snapshot run = %+v, %v", run, err)
	}
	return run
}

func runPrivileged(t *testing.T, f postingFixture, statement string) {
	t.Helper()
	err := f.store.WithTx(t.Context(), func(ctx context.Context, tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, "RESET ROLE"); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, statement); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, "SET ROLE civiclevy_accounting_runtime")
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
}

func TestAccountSnapshotDailyChangedAndMonthEndAllAccounts(t *testing.T) {
	t.Parallel()
	f := newPostingFixture(t)
	ctx := t.Context()
	at := time.Date(2026, 1, 15, 12, 0, 0, 0, time.UTC)
	f.clock = clock.NewFixedClock(at)
	if _, err := f.post(ctx, f.entry("first")); err != nil {
		t.Fatal(err)
	}
	if f.openSecondAccount(t) == 0 {
		t.Fatal("missing empty account")
	}
	daily := requireSnapshotRun(t, jobWorker(t, f.store, at), f, localDayOf(t, f.pack, at))
	assertDailySnapshot(t, f, daily)
	monthEndAt := time.Date(2026, 1, 31, 22, 0, 0, 0, time.UTC)
	monthEnd := requireSnapshotRun(t, jobWorker(t, f.store, monthEndAt), f, "2026-01-31")
	assertMonthEndSnapshots(t, f, monthEnd)
}

func assertDailySnapshot(t *testing.T, f postingFixture, daily JobRun) {
	t.Helper()
	if count := snapshotCount(t, f); count != 1 {
		t.Fatalf("daily snapshots = %d", count)
	}
	snapshot := requireSnapshot(t, f, f.account.Reference, daily.Cutoff)
	assertSnapshotMatchesBalance(t, f.pack, snapshot, snapshotBalanceAt(t, f, snapshotKey(f), daily.Cutoff))
	if _, err := ReadAccountSnapshot(t.Context(), f.store, "ACC-2", daily.Cutoff); !errors.Is(err, domain.ErrNotFound) {
		t.Fatalf("unchanged account snapshot = %v", err)
	}
}

func assertMonthEndSnapshots(t *testing.T, f postingFixture, monthEnd JobRun) {
	t.Helper()
	if count := snapshotCount(t, f); count != 3 {
		t.Fatalf("snapshots after month end = %d", count)
	}
	empty := requireSnapshot(t, f, "ACC-2", monthEnd.Cutoff)
	emptyBalance := snapshotBalanceAt(t, f,
		AccountKey{Registration: "reg-2", TaxType: "vat", Currency: f.pack.Currency}, monthEnd.Cutoff)
	assertSnapshotMatchesBalance(t, f.pack, empty, emptyBalance)
	if empty.DebitMinor != 0 || empty.CreditMinor != 0 || empty.CollectableArrearsMinor != 0 ||
		empty.Components == nil || len(empty.Components) != 0 {
		t.Fatalf("empty account month end snapshot = %+v", empty)
	}
	if changed := requireSnapshot(t, f, f.account.Reference, monthEnd.Cutoff); changed.DebitMinor != 1234 {
		t.Fatalf("changed account month end snapshot = %+v", changed)
	}
}

func TestAccountSnapshotWaitsForCompleteEvidence(t *testing.T) {
	t.Parallel()
	f := newPostingFixture(t)
	if _, err := f.post(t.Context(), f.entry("first")); err != nil {
		t.Fatal(err)
	}
	runPrivileged(t, f, `INSERT INTO accounting.import_progress (state) VALUES ('running')`)
	asOf := localDayOf(t, f.pack, f.clock.Now())
	w := jobWorker(t, f.store, f.clock.Now())
	if _, err := w.SnapshotAccounts(t.Context(), f.pack, asOf); !errors.Is(err, ErrBalanceIncomplete) {
		t.Fatalf("incomplete snapshot run = %v", err)
	}
	if count := snapshotCount(t, f); count != 0 {
		t.Fatalf("incomplete snapshots = %d", count)
	}
	runPrivileged(t, f, "UPDATE accounting.import_progress SET state='finished'")
	requireSnapshotRun(t, w, f, asOf)
	if count := snapshotCount(t, f); count != 1 {
		t.Fatalf("complete snapshots = %d", count)
	}
}

func TestAccountSnapshotSchedulerCatchesUpAndReturnsBoundary(t *testing.T) {
	t.Parallel()
	f := newPostingFixture(t)
	ctx := t.Context()
	at := time.Date(2026, 1, 15, 12, 0, 0, 0, time.UTC)
	f.clock = clock.NewFixedClock(at)
	if _, err := f.post(ctx, f.entry("first")); err != nil {
		t.Fatal(err)
	}
	next, err := BuildAccountSnapshots(ctx, f.store, f.pack, f.clock)
	wantNext := time.Date(2026, 1, 15, 22, 0, 0, 0, time.UTC)
	if err != nil || !next.Equal(wantNext) {
		t.Fatalf("first next boundary = %v, %v, want %v", next, err, wantNext)
	}
	var count int
	if err := f.store.QueryRow(ctx, `SELECT count(*) FROM account_snapshot`).Scan(&count); err != nil || count != 0 {
		t.Fatalf("ended day without changes snapshots = %d, %v", count, err)
	}
	f.clock = clock.NewFixedClock(time.Date(2026, 1, 16, 12, 0, 0, 0, time.UTC))
	next, err = BuildAccountSnapshots(ctx, f.store, f.pack, f.clock)
	wantNext = time.Date(2026, 1, 16, 22, 0, 0, 0, time.UTC)
	if err != nil || !next.Equal(wantNext) {
		t.Fatalf("second next boundary = %v, %v, want %v", next, err, wantNext)
	}
	if err := f.store.QueryRow(ctx, `SELECT count(*) FROM account_snapshot`).Scan(&count); err != nil || count != 1 {
		t.Fatalf("changed day snapshots = %d, %v", count, err)
	}
	next, err = BuildAccountSnapshots(ctx, f.store, f.pack, f.clock)
	var runs int
	if err := f.store.QueryRow(ctx, `SELECT count(*) FROM job_run WHERE kind=$1`, accountSnapshotsKind).Scan(&runs); err != nil || runs != 2 {
		t.Fatalf("snapshot runs = %d, %v", runs, err)
	}
	if err != nil || !next.Equal(wantNext) || !next.After(f.clock.Now()) {
		t.Fatalf("repeated build = %v, %v, want %v", next, err, wantNext)
	}
}

func startDailySnapshot(t *testing.T, f postingFixture) (*JobWorker, JobRun) {
	t.Helper()
	at := f.clock.Now()
	w := jobWorker(t, f.store, at.AddDate(0, 0, 1))
	run, err := w.Start(t.Context(), accountSnapshotsKind, localDayOf(t, f.pack, at), f.pack.Edition)
	if err != nil {
		t.Fatal(err)
	}
	return w, run
}

func TestAccountSnapshotFinishesDuringPeriodOpening(t *testing.T) {
	t.Parallel()
	f := newPostingFixture(t)
	ctx := t.Context()
	if _, err := f.post(ctx, f.entry("first")); err != nil {
		t.Fatal(err)
	}
	head, err := audit.ReadChainHead(ctx, f.store)
	if err != nil {
		t.Fatal(err)
	}
	w, run := startDailySnapshot(t, f)
	if err := w.Run(ctx, run.Kind, run.ID, snapshotDuringPeriodOpenings(f, 1)); err != nil {
		t.Fatal(err)
	}
	got, err := loadJob(ctx, f.store, run.ID)
	if err != nil || got.State != finished || got.Failed != 0 || got.Processed != 1 ||
		got.Checkpoint != strconv.FormatInt(f.account.ID, 10) || !got.Cutoff.Equal(run.Cutoff) {
		t.Fatalf("snapshot run = %+v, %v", got, err)
	}
	assertDailySnapshot(t, f, got)
	var states string
	err = f.store.QueryRow(ctx, `SELECT string_agg(h.next_state, ',' ORDER BY l.position)
		FROM core.history_record h JOIN core.audit_link l ON l.source='history_record' AND l.source_id=h.id
		WHERE h.target_kind='accounting_job' AND h.target=$1`, "accounting-job-"+strconv.FormatInt(run.ID, 10)).Scan(&states)
	if err != nil || states != "claimed,running,finished" {
		t.Fatalf("snapshot history = %q, %v", states, err)
	}
	if err := audit.VerifyChain(ctx, f.store, head); err != nil {
		t.Fatal(err)
	}
}

// Commit period opening's history after the final repeatable read but
// before the snapshot's deferred audit append. Use a fresh month each time
// so the competing job always has work to commit.
func snapshotDuringPeriodOpenings(f postingFixture, openings int) JobItem {
	item := accountSnapshotItem(f.pack)
	month := 0
	return func(ctx context.Context, tx pgx.Tx, run JobRun) (string, error) {
		key, err := item(ctx, tx, run)
		if err == nil && key == "" && month < openings {
			at := run.Cutoff.AddDate(0, month, 0)
			_, err = OpenCurrentPeriod(ctx, f.store, f.pack, clock.NewFixedClock(at))
			month++
		}
		return key, err
	}
}

func TestAccountSnapshotFinishRetriesAreBounded(t *testing.T) {
	t.Parallel()
	f := newPostingFixture(t)
	ctx := t.Context()
	w, run := startDailySnapshot(t, f)
	err := w.Run(ctx, run.Kind, run.ID, snapshotDuringPeriodOpenings(f, 5))
	if pgErr, ok := errors.AsType[*pgconn.PgError](err); !ok || pgErr.Code != "40001" {
		t.Fatalf("persistent contention = %v", err)
	}
	got, err := loadJob(ctx, f.store, run.ID)
	if err != nil || got.State != stopped || got.Failed != 1 || got.Processed != 0 {
		t.Fatalf("stopped snapshot run = %+v, %v", got, err)
	}
	resumed := requireSnapshotRun(t, w, f, run.AsOf)
	if resumed.ID != run.ID || !resumed.Cutoff.Equal(run.Cutoff) || resumed.Failed != 1 {
		t.Fatalf("resumed snapshot run = %+v", resumed)
	}
}

func TestAccountSnapshotCheckpointValidation(t *testing.T) {
	t.Parallel()
	if got, err := snapshotCheckpoint(""); err != nil || got != 0 {
		t.Fatalf("empty checkpoint = %d, %v", got, err)
	}
	if got, err := snapshotCheckpoint("42"); err != nil || got != 42 {
		t.Fatalf("numeric checkpoint = %d, %v", got, err)
	}
	for _, invalid := range []string{"x", "-1"} {
		if _, err := snapshotCheckpoint(invalid); !errors.Is(err, domain.ErrInvalid) {
			t.Fatalf("invalid checkpoint %q = %v", invalid, err)
		}
	}
}

func TestAccountSnapshotRefusesInvalidPack(t *testing.T) {
	t.Parallel()
	f := newPostingFixture(t)
	ctx := t.Context()
	if _, err := f.post(ctx, f.entry("first")); err != nil {
		t.Fatal(err)
	}
	asOf, err := f.pack.LocalDay(f.clock.Now())
	if err != nil {
		t.Fatal(err)
	}
	f.pack.FractionalDigits = -1
	w := jobWorker(t, f.store, f.clock.Now())
	if _, err := w.SnapshotAccounts(ctx, f.pack, asOf); err == nil {
		t.Fatal("invalid pack published a snapshot")
	}
	var count int
	if err := f.store.QueryRow(ctx, `SELECT count(*) FROM account_snapshot`).Scan(&count); err != nil || count != 0 {
		t.Fatalf("invalid pack snapshots = %d, %v", count, err)
	}
}

func TestReadAccountSnapshotPropagatesReadFailures(t *testing.T) {
	t.Parallel()
	f := newPostingFixture(t)
	ctx := t.Context()
	cutoff := f.clock.Now().UTC().Truncate(time.Microsecond)
	err := f.store.WithTx(ctx, func(ctx context.Context, tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, "RESET ROLE"); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `INSERT INTO accounting.account_snapshot
			(account_id,cutoff,revision,debit_minor,credit_minor,reserved_minor,available_minor,
			 collectable_arrears_minor,component_balances)
			VALUES ($1,$2,0,0,0,0,0,0,'[1]'::jsonb)`, f.account.ID, cutoff); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, "SET ROLE civiclevy_accounting_runtime")
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := ReadAccountSnapshot(ctx, f.store, f.account.Reference, cutoff); err == nil {
		t.Fatal("malformed component balances were accepted")
	}
	canceled, cancel := context.WithCancel(ctx)
	cancel()
	if _, err := ReadAccountSnapshot(canceled, f.store, f.account.Reference, cutoff); err == nil || errors.Is(err, domain.ErrNotFound) {
		t.Fatalf("canceled snapshot read = %v", err)
	}
}

func TestAccountSnapshotSchedulerRetriesAndStops(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		var logs bytes.Buffer
		go RunAccountSnapshots(ctx, nil, &countrypack.Pack{}, clock.NewFixedClock(time.Time{}),
			slog.New(slog.NewTextHandler(&logs, nil)))
		synctest.Wait()
		time.Sleep(time.Minute)
		synctest.Wait()
		cancel()
		synctest.Wait()
		if n := strings.Count(logs.String(), "accounting account snapshot failed"); n != 2 {
			t.Fatalf("snapshot attempts = %d, want 2", n)
		}
	})
}

func TestBalanceQueryDoesNotReadAccountSnapshot(t *testing.T) {
	t.Parallel()
	f := newPostingFixture(t)
	ctx := t.Context()
	if _, err := f.post(ctx, f.entry("first")); err != nil {
		t.Fatal(err)
	}
	cutoff := f.clock.Now()
	err := f.store.WithTx(ctx, func(ctx context.Context, tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, "RESET ROLE"); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `INSERT INTO accounting.account_snapshot
			(account_id,cutoff,revision,debit_minor,credit_minor,reserved_minor,available_minor,
			 collectable_arrears_minor,component_balances)
			VALUES ($1,$2,99,999999,0,0,0,999999,'[]'::jsonb)`, f.account.ID, cutoff.UTC().Truncate(time.Microsecond)); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, "REVOKE SELECT ON accounting.account_snapshot FROM civiclevy_accounting_runtime"); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, "SET ROLE civiclevy_accounting_runtime")
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	balance := snapshotBalanceAt(t, f, snapshotKey(f), cutoff)
	if balance.Revision != 1 || balance.Debit != "12.34" || balance.Kind != "debit" {
		t.Fatalf("balance read snapshot instead of journal: %+v", balance)
	}
}
