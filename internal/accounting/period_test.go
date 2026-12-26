package accounting

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/mtjikuzu/civiclevy/internal/audit"
	"github.com/mtjikuzu/civiclevy/internal/auth"
	"github.com/mtjikuzu/civiclevy/internal/clock"
	"github.com/mtjikuzu/civiclevy/internal/countrypack"
)

// JL22. Even a direct insert into an existing journal must check its month.
func TestPeriodLockOnDirectEntry(t *testing.T) {
	t.Parallel()
	db := chainDB(t)
	ctx := t.Context()
	var journal int64
	err := db.QueryRow(ctx, `INSERT INTO ledger_journal
		(journal_reference, recorded_at, posting_period, actor, pack_version)
		VALUES ('J2', '2026-03-15 12:00Z', '2026-03', 'system', 'example') RETURNING id`).Scan(&journal)
	if err != nil {
		t.Fatal(err)
	}
	insert := func(ref string) error {
		_, err := db.Exec(ctx, `INSERT INTO ledger_entry
			(journal_id, source, kind, business_reference, content_sha256, effective_on, currency, nil)
			VALUES ($1, 'accounting', 'adjustment', $2, repeat('a', 64), '2026-02-01', 'local', true)`, journal, ref)
		return err
	}
	requirePeriodLocked(t, insert("missing"))
	_, err = db.Exec(ctx, `RESET ROLE;
		INSERT INTO accounting.accounting_period (period,fiscal_year,state) VALUES ('2026-03',2026,'closing');
		SET ROLE civiclevy_accounting_runtime`)
	if err != nil {
		t.Fatal(err)
	}
	if err := insert("closing"); err != nil {
		t.Fatal(err)
	}
	_, err = db.Exec(ctx, `RESET ROLE;
		UPDATE accounting.accounting_period SET state='closed',revision=revision+1 WHERE period='2026-03';
		SET ROLE civiclevy_accounting_runtime`)
	if err != nil {
		t.Fatal(err)
	}
	requirePeriodLocked(t, insert("closed"))
}

func requirePeriodLocked(t *testing.T, err error) {
	t.Helper()
	e, ok := errors.AsType[*pgconn.PgError](err)
	if !ok || e.Code != "23514" || e.Message != "period_locked" {
		t.Fatalf("expected period_locked, got %v", err)
	}
}

func TestMarchPostingInAprilYearEndsInMarch(t *testing.T) {
	t.Parallel()
	f := newPostingFixture(t)
	ctx := t.Context()
	f.clock = clock.NewFixedClock(time.Date(2026, 3, 15, 12, 0, 0, 0, time.UTC))
	j, err := f.post(ctx, f.entry("march"))
	if err != nil {
		t.Fatal(err)
	}
	var ok bool
	err = f.store.QueryRow(ctx, `SELECT p.period='2026-03' AND p.fiscal_year=2026 AND p.state='open' AND p.revision=1
		FROM ledger_journal j JOIN accounting_period p ON p.period=j.posting_period
		WHERE j.id=$1`, j.ID).Scan(&ok)
	if err != nil || !ok {
		t.Fatalf("March posting in fiscal year ending 31 March 2026 = %t, %v", ok, err)
	}
	err = f.store.WithTx(ctx, closeTestPeriod)
	if err != nil {
		t.Fatal(err)
	}
	_, err = f.post(ctx, f.entry("late"))
	requirePeriodLocked(t, err)
	f.checkRevision(t, 1)
}

func TestPeriodOpeningResumesAtLocalMonthBoundary(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	f := newPostingFixture(t)
	at := time.Date(2026, 3, 31, 22, 0, 0, 0, time.UTC)
	w := jobWorker(t, f.store, at)
	run, err := w.Start(ctx, periodOpening, "2026-04-01", f.pack.Edition)
	if err != nil {
		t.Fatal(err)
	}
	for range 2 {
		next, err := OpenCurrentPeriod(ctx, f.store, f.pack, w.clock)
		if err != nil || !next.Equal(at.AddDate(0, 0, 30)) {
			t.Fatalf("next month at %v, %v", next, err)
		}
	}
	f.clock = clock.NewFixedClock(at)
	if _, err := f.post(ctx, f.entry("april")); err != nil {
		t.Fatal(err)
	}
	var ok bool
	err = f.store.QueryRow(ctx, `SELECT
		(SELECT count(*) FROM accounting.job_run) = 1
		AND (SELECT count(*) FROM core.history_record WHERE target_kind='accounting_period' AND target='2026-04') = 1
		AND state='finished' AND processed=1 AND checkpoint='2026-04'
		FROM accounting.job_run WHERE id=$1`, run.ID).Scan(&ok)
	if err != nil || !ok {
		t.Fatalf("single committed April opening = %v, %v", ok, err)
	}
}

func TestPeriodReadPreservesClosedMonthAndYear(t *testing.T) {
	t.Parallel()
	f := newPostingFixture(t)
	ctx := t.Context()
	f.pack.Accounting.Vouchers.FiscalYearStartMonth = time.January
	at := time.Date(2026, 12, 31, 20, 0, 0, 0, time.UTC)
	if _, err := OpenCurrentPeriod(ctx, f.store, f.pack, clock.NewFixedClock(at)); err != nil {
		t.Fatal(err)
	}
	if err := f.store.WithTx(ctx, closeTestPeriod); err != nil {
		t.Fatal(err)
	}
	f.pack.Accounting.Vouchers.FiscalYearStartMonth = time.April
	handler := NewPeriodHandler(f.store, f.pack, audit.NewWriter(f.clock))
	actor := auth.Principal{ID: "reader", Roles: []auth.Role{officer}, Office: "A", Offices: []auth.Office{"A"}}
	for _, tc := range []struct {
		month  string
		status int
	}{
		{"2026-12", http.StatusOK},
		{"2026-13", http.StatusNotFound},
	} {
		req := httptest.NewRequestWithContext(auth.WithPrincipal(ctx, actor), http.MethodGet, "/api/v1/accounting-periods/"+tc.month, nil)
		res := httptest.NewRecorder()
		handler.ServeHTTP(res, req)
		if res.Code != tc.status {
			t.Fatalf("%s = %d %s", tc.month, res.Code, res.Body)
		}
		if res.Code == http.StatusOK {
			var got Period
			if err := json.Unmarshal(res.Body.Bytes(), &got); err != nil || got != (Period{Period: tc.month, FiscalYear: 2026, State: "closed", Revision: 2}) {
				t.Fatalf("closed period = %+v, %v", got, err)
			}
		}
	}
}

// Only the fixture owner can simulate a close. Posting uses the runtime role.
func closeTestPeriod(ctx context.Context, tx pgx.Tx) error {
	_, err := tx.Exec(ctx, `RESET ROLE;
		UPDATE accounting.accounting_period SET state='closed',revision=revision+1;
		SET ROLE civiclevy_accounting_runtime`)
	return err
}

func TestPeriodSchedulerRetriesAndStops(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		var logs bytes.Buffer
		go RunPeriodOpenings(ctx, nil, &countrypack.Pack{}, clock.NewFixedClock(time.Time{}), slog.New(slog.NewTextHandler(&logs, nil)))
		synctest.Wait()
		time.Sleep(time.Minute)
		synctest.Wait()
		cancel()
		synctest.Wait()
		if n := strings.Count(logs.String(), "accounting period opening failed"); n != 2 {
			t.Fatalf("opening attempts = %d, want 2", n)
		}
	})
}
