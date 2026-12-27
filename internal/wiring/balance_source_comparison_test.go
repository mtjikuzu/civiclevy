package wiring

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/mtjikuzu/civiclevy/internal/accounting"
	"github.com/mtjikuzu/civiclevy/internal/api"
	"github.com/mtjikuzu/civiclevy/internal/auth"
	"github.com/mtjikuzu/civiclevy/internal/registration"
	"github.com/mtjikuzu/civiclevy/internal/store"
)

type pushedRow struct {
	at         time.Time
	revision   string
	debitMinor int64
	activePlan string
	unpaid     bool
	noticeDate string
	receivedAt time.Time
}

func insertPushedSnapshot(t *testing.T, registry *store.Store, currency string, row pushedRow) {
	t.Helper()
	var notice *string
	if row.noticeDate != "" {
		notice = &row.noticeDate
	}
	_, err := registry.Exec(t.Context(), `INSERT INTO registration_balance_snapshot
		(registration, tax_type, currency, cutoff, source_revision, debit_minor, credit_minor,
		 reserved_credit_minor, active_plan, unpaid, payment_notice_date, actor, request_id, received_at)
		VALUES ($1, 'vat', $2, $3, $4, $5, 0, 0, $6, $7, $8::date, 'principal-service', 'req-a2f', $9)`,
		wiringRegistration, currency, row.at, row.revision, row.debitMinor, row.activePlan,
		row.unpaid, notice, row.receivedAt)
	if err != nil {
		t.Fatalf("insert pushed snapshot %s: %v", row.revision, err)
	}
}

func a2fFetchComparisons(t *testing.T, handler http.Handler) []accounting.BalanceSourceComparison {
	t.Helper()
	actor := auth.Principal{
		ID: "accounting-a", Roles: []auth.Role{"accounting_officer"},
		Office: "A", Offices: []auth.Office{"A"},
	}
	ctx := auth.WithPrincipal(api.WithRequestID(t.Context(), "req-a2f"), actor)
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, httptest.NewRequestWithContext(ctx, http.MethodGet,
		accounting.BalanceSourceComparisonsPath, nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("comparison status = %d, body %s", rec.Code, rec.Body)
	}
	var rows []accounting.BalanceSourceComparison
	if err := json.Unmarshal(rec.Body.Bytes(), &rows); err != nil {
		t.Fatalf("decode comparisons: %v", err)
	}
	return rows
}

func TestA2fSnapshotArchiveSuppliesLatestPerRegistration(t *testing.T) {
	t.Parallel()
	registry, _ := a1rStores(t)
	c, pack := a1rPack(t)
	at := c.Now()
	a1rSeedCase(t, registry, pack, at)
	received := at.Add(2 * time.Second)
	insertPushedSnapshot(t, registry, pack.Currency, pushedRow{
		at: at.Add(-time.Hour), revision: "rev-1", debitMinor: 100000, receivedAt: at,
	})
	insertPushedSnapshot(t, registry, pack.Currency, pushedRow{
		at: at, revision: "rev-2", debitMinor: 120000, activePlan: "PLAN-1",
		unpaid: true, noticeDate: "2027-01-21", receivedAt: received,
	})
	rows, err := NewPushedSnapshotArchive(registry).LatestPushedSnapshots(t.Context())
	if err != nil {
		t.Fatalf("latest pushed snapshots: %v", err)
	}
	want := accounting.PushedSnapshot{
		Registration: wiringRegistration, TaxType: "vat", Currency: pack.Currency,
		Cutoff: at, SourceRevision: "rev-2", DebitMinor: 120000,
		ActivePlan: "PLAN-1", Unpaid: true, PaymentNoticeDate: "2027-01-21", ReceivedAt: received,
	}
	if len(rows) != 1 || rows[0] != want {
		t.Fatalf("pushed snapshots = %+v, want [%+v]", rows, want)
	}
}

func TestA2fSnapshotArchiveErrors(t *testing.T) {
	t.Parallel()
	canceled, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := NewPushedSnapshotArchive(nil).LatestPushedSnapshots(canceled); !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled archive read = %v, want context canceled", err)
	}
	if _, err := NewPushedSnapshotArchive(nil).LatestPushedSnapshots(t.Context()); err == nil {
		t.Fatal("nil archive store read succeeded")
	}
	var nilArchive *pushedSnapshotArchive
	if _, err := nilArchive.LatestPushedSnapshots(t.Context()); err == nil {
		t.Fatal("nil archive read succeeded")
	}
}

func TestA2fComparisonListsPushedAndLedgerAtSameCutoff(t *testing.T) {
	t.Parallel()
	registry, ledger := a1rStores(t)
	c, pack := a1rPack(t)
	at := c.Now()
	a1rSeedCase(t, registry, pack, at)
	a1rPostReturn(t, ledger, c, pack)
	insertPushedSnapshot(t, registry, pack.Currency, pushedRow{
		at: at, revision: "rev-push-1", debitMinor: 4250000,
		unpaid: true, noticeDate: "2027-01-21", receivedAt: at,
	})
	handler := accounting.NewBalanceSourceComparisonHandler(ledger, pack, NewPushedSnapshotArchive(registry))
	rows := a2fFetchComparisons(t, handler)
	if len(rows) != 1 {
		t.Fatalf("comparison rows = %+v, want 1", rows)
	}
	agree := rows[0]
	if agree.Result != accounting.BalanceSourcesAgree || agree.Pushed.Debit != wiringAmount ||
		agree.Ledger == nil || agree.Ledger.Debit != wiringAmount ||
		!agree.Pushed.Unpaid || agree.Pushed.PaymentNoticeDate != "2027-01-21" ||
		agree.Ledger.PaymentNoticeDate != "2027-01-21" || !agree.Cutoff.Equal(at) {
		t.Fatalf("agreeing comparison = %+v", agree)
	}
	insertPushedSnapshot(t, registry, pack.Currency, pushedRow{
		at: at, revision: "rev-push-2", debitMinor: 4000000,
		unpaid: true, noticeDate: "2027-01-21", receivedAt: at.Add(time.Second),
	})
	rows = a2fFetchComparisons(t, handler)
	if len(rows) != 1 || rows[0].Result != accounting.BalanceSourcesDiffer ||
		rows[0].Pushed.Debit != "40000.00" || rows[0].Ledger == nil || rows[0].Ledger.Debit != wiringAmount {
		t.Fatalf("disagreeing comparison = %+v", rows)
	}
}

func TestA2fSnapshotPushedWithAccountingSourceStoredAndIgnored(t *testing.T) {
	t.Parallel()
	registry, ledger := a1rStores(t)
	c, pack := a1rPack(t)
	at := c.Now()
	a1rSeedCase(t, registry, pack, at)
	a1rPostReturn(t, ledger, c, pack)
	svc := a1rService(t, pack, c, registry, ledger, a1rEnv(string(BalanceSourceAccounting)))
	actor := auth.Principal{
		ID: "principal-service", Roles: []auth.Role{auth.RoleService},
		Office: "A", Offices: []auth.Office{"A"},
	}
	pushed, err := svc.RecordBalanceSnapshot(t.Context(), actor, "req-a2f-push", wiringRegistration,
		registration.BalanceSnapshotRequest{
			Currency: pack.Currency, Cutoff: at.Format(time.RFC3339Nano), SourceRevision: "rev-pushed",
			Debit: "999.00", Credit: "0.00", ReservedCredit: "0.00",
		})
	if err != nil {
		t.Fatalf("push snapshot while accounting source active: %v", err)
	}
	if pushed.Debit != "999.00" || pushed.Kind != registration.BalanceKindDebit {
		t.Fatalf("recorded snapshot = %+v", pushed)
	}
	var stored int64
	var debitMinor int64
	if err := registry.QueryRow(t.Context(), `SELECT count(*), coalesce(min(debit_minor), 0)
		FROM registration_balance_snapshot WHERE registration = $1`, wiringRegistration).Scan(&stored, &debitMinor); err != nil {
		t.Fatalf("read stored snapshot: %v", err)
	}
	if stored != 1 || debitMinor != 99900 {
		t.Fatalf("stored snapshots = %d with debit %d, want the pushed snapshot kept", stored, debitMinor)
	}
	check := a1rGate(t, svc)
	if check.Outcome != registration.SuspensionCheckPassed || check.Detail["amount"] != wiringAmount {
		t.Fatalf("balances gate = %+v, want ledger debit %s", check, wiringAmount)
	}
	handler := accounting.NewBalanceSourceComparisonHandler(ledger, pack, NewPushedSnapshotArchive(registry))
	rows := a2fFetchComparisons(t, handler)
	if len(rows) != 1 || rows[0].Result != accounting.BalanceSourcesDiffer ||
		rows[0].Pushed.Debit != "999.00" || rows[0].Ledger == nil || rows[0].Ledger.Debit != wiringAmount {
		t.Fatalf("comparison of stored snapshot = %+v", rows)
	}
}
