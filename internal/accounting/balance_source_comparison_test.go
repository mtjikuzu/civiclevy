package accounting

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/mtjikuzu/civiclevy/internal/api"
	"github.com/mtjikuzu/civiclevy/internal/auth"
	"github.com/mtjikuzu/civiclevy/internal/clock"
	"github.com/mtjikuzu/civiclevy/internal/store/storetest"
)

type staticArchive struct {
	snapshots []PushedSnapshot
	err       error
}

func (a staticArchive) LatestPushedSnapshots(ctx context.Context) ([]PushedSnapshot, error) {
	if a.err != nil {
		return nil, a.err
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	return a.snapshots, nil
}

func comparisonFixture(t *testing.T) (postingFixture, time.Time) {
	t.Helper()
	f := newPostingFixture(t)
	at := time.Date(2026, 1, 25, 12, 0, 0, 0, time.UTC)
	f.clock = clock.NewFixedClock(at)
	amount, err := f.pack.Money("1200.00")
	if err != nil {
		t.Fatal(err)
	}
	entry := f.entry("assessed-1200")
	entry.Parts[0].Amount = amount
	if _, err := f.post(t.Context(), entry); err != nil {
		t.Fatal(err)
	}
	return f, at
}

func pushedAt(f postingFixture, at time.Time, debitMinor int64) PushedSnapshot {
	return PushedSnapshot{
		Registration:   "reg-1",
		TaxType:        "vat",
		Currency:       f.pack.Currency,
		Cutoff:         at,
		SourceRevision: "rev-1",
		DebitMinor:     debitMinor,
		ReceivedAt:     at.Add(time.Second),
	}
}

func comparisonFor(t *testing.T, f postingFixture, archive SnapshotArchive) []BalanceSourceComparison {
	t.Helper()
	comparator := BalanceSourceComparator{Ledger: BalanceQuery{Store: f.store, Pack: f.pack}, Archive: archive}
	rows, err := comparator.Compare(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	return rows
}

func TestBalanceSourceComparisonListsAgreeingPair(t *testing.T) {
	t.Parallel()
	f, at := comparisonFixture(t)
	rows := comparisonFor(t, f, staticArchive{snapshots: []PushedSnapshot{pushedAt(f, at, 120000)}})
	if len(rows) != 1 {
		t.Fatalf("comparison rows = %d, want 1", len(rows))
	}
	row := rows[0]
	if row.Registration != "reg-1" || row.TaxType != "vat" || row.Currency != f.pack.Currency ||
		!row.Cutoff.Equal(at) || row.Result != BalanceSourcesAgree || row.LedgerReason != "" {
		t.Fatalf("comparison row = %+v, want agreeing pair", row)
	}
	if row.Pushed.Debit != "1200.00" || row.Pushed.Credit != "0.00" || row.Pushed.Amount != "1200.00" ||
		row.Pushed.Kind != "debit" || row.Pushed.AvailableCredit != "0.00" || row.Pushed.Unpaid ||
		row.Pushed.ReceivedAt != at.Add(time.Second) {
		t.Fatalf("pushed side = %+v", row.Pushed)
	}
	if row.Ledger == nil || row.Ledger.Debit != "1200.00" || row.Ledger.Amount != "1200.00" ||
		row.Ledger.Kind != "debit" || row.Ledger.Revision != 1 {
		t.Fatalf("ledger side = %+v", row.Ledger)
	}
}

func TestBalanceSourceComparisonListsDisagreementWithBothAmounts(t *testing.T) {
	t.Parallel()
	f, at := comparisonFixture(t)
	snapshot := pushedAt(f, at, 60000)
	snapshot.Unpaid = true
	snapshot.ActivePlan = "PLAN-1"
	rows := comparisonFor(t, f, staticArchive{snapshots: []PushedSnapshot{snapshot}})
	if len(rows) != 1 || rows[0].Result != BalanceSourcesDiffer {
		t.Fatalf("comparison rows = %+v, want one differ", rows)
	}
	row := rows[0]
	if row.Pushed.Debit != "600.00" || !row.Pushed.Unpaid || row.Pushed.ActivePlan != "PLAN-1" {
		t.Fatalf("pushed side = %+v", row.Pushed)
	}
	if row.Ledger == nil || row.Ledger.Debit != "1200.00" || row.Ledger.Unpaid || row.Ledger.ActivePlan != "" {
		t.Fatalf("ledger side = %+v", row.Ledger)
	}
}

func TestBalanceSourceComparisonDerivesPushedTotals(t *testing.T) {
	t.Parallel()
	f, at := comparisonFixture(t)
	credit := pushedAt(f, at, 0)
	credit.Registration = "reg-unknown"
	credit.CreditMinor = 50000
	credit.ReservedMinor = 20000
	zero := pushedAt(f, at, 0)
	zero.Registration = "reg-unknown"
	rows := comparisonFor(t, f, staticArchive{snapshots: []PushedSnapshot{credit, zero}})
	if len(rows) != 2 {
		t.Fatalf("comparison rows = %+v, want 2", rows)
	}
	creditSide := rows[0].Pushed
	if creditSide.Kind != "credit" || creditSide.Credit != "500.00" || creditSide.ReservedCredit != "200.00" ||
		creditSide.AvailableCredit != "300.00" || creditSide.Amount != "500.00" {
		t.Fatalf("credit pushed side = %+v", creditSide)
	}
	zeroSide := rows[1].Pushed
	if zeroSide.Kind != "none" || zeroSide.Amount != "0.00" || zeroSide.AvailableCredit != "0.00" {
		t.Fatalf("zero pushed side = %+v", zeroSide)
	}
}

func TestBalanceSourceComparisonCountsTheNotYetDueFigure(t *testing.T) {
	t.Parallel()
	f := newPostingFixture(t)
	// The tax is posted on 10 January and falls due on 25 January.
	at := time.Date(2026, 1, 10, 9, 0, 0, 0, time.UTC)
	f.clock = clock.NewFixedClock(at)
	f.mustPost(t, f.entry("assessment"))
	waiting := pushedAt(f, at, 0)
	waiting.NotYetDueMinor = 1234
	forgotten := pushedAt(f, at, 0)
	forgotten.SourceRevision = "rev-2"
	for snapshot, want := range map[*PushedSnapshot]string{&waiting: BalanceSourcesAgree, &forgotten: BalanceSourcesDiffer} {
		rows := comparisonFor(t, f, staticArchive{snapshots: []PushedSnapshot{*snapshot}})
		if len(rows) != 1 || rows[0].Result != want || rows[0].Ledger == nil || rows[0].Ledger.NotYetDue != "12.34" {
			t.Fatalf("snapshot %+v compared as %+v, want %s against a ledger figure of 12.34", *snapshot, rows, want)
		}
	}
	if got := comparisonFor(t, f, staticArchive{snapshots: []PushedSnapshot{waiting}})[0].Pushed.NotYetDue; got != "12.34" {
		t.Fatalf("pushed not yet due = %q, want 12.34", got)
	}
}

func TestBalanceSourceComparisonReportsLedgerFailure(t *testing.T) {
	t.Parallel()
	f, at := comparisonFixture(t)
	unknown := pushedAt(f, at, 120000)
	unknown.Registration = "reg-unknown"
	rows := comparisonFor(t, f, staticArchive{snapshots: []PushedSnapshot{unknown}})
	if len(rows) != 1 || rows[0].Result != BalanceSourcesDiffer || rows[0].Ledger != nil ||
		rows[0].LedgerReason != ErrBalanceUnavailable.Error() {
		t.Fatalf("unavailable ledger = %+v", rows)
	}
	if err := storetest.EnableAccountingSimulation(t.Context(), f.store); err != nil {
		t.Fatal(err)
	}
	if _, err := f.store.Exec(t.Context(), `INSERT INTO accounting.handoff_acknowledgement
		(handoff_reference, source, request_digest, business_references, journal_reference, acknowledged_at)
		VALUES ('HO-A2F', 'urn:civiclevy:filing', repeat('a', 64), '["x"]'::jsonb, 'JRN-A2F', $1)`, at); err != nil {
		t.Fatalf("mark import unfinished: %v", err)
	}
	rows = comparisonFor(t, f, staticArchive{snapshots: []PushedSnapshot{pushedAt(f, at, 120000)}})
	if len(rows) != 1 || rows[0].Result != BalanceSourcesDiffer || rows[0].Ledger != nil ||
		rows[0].LedgerReason != string(ErrBalanceIncomplete.Code()) {
		t.Fatalf("incomplete ledger = %+v", rows)
	}
}

func TestBalanceSourceComparisonErrorsAndEmptyArchive(t *testing.T) {
	t.Parallel()
	f, at := comparisonFixture(t)
	canceled, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := (BalanceSourceComparator{}).Compare(canceled); !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled compare = %v, want context canceled", err)
	}
	for _, comparator := range []BalanceSourceComparator{
		{},
		{Ledger: BalanceQuery{Store: f.store}, Archive: staticArchive{}},
		{Ledger: BalanceQuery{Pack: f.pack}, Archive: staticArchive{}},
		{Ledger: BalanceQuery{Store: f.store, Pack: f.pack}},
	} {
		if _, err := comparator.Compare(t.Context()); !errors.Is(err, ErrBalanceUnavailable) {
			t.Fatalf("incomplete comparator %+v = %v, want balance unavailable", comparator, err)
		}
	}
	archiveErr := errors.New("archive failed")
	if _, err := (BalanceSourceComparator{
		Ledger: BalanceQuery{Store: f.store, Pack: f.pack}, Archive: staticArchive{err: archiveErr},
	}).Compare(t.Context()); !errors.Is(err, archiveErr) {
		t.Fatalf("archive failure = %v, want archive failed", err)
	}
	rows := comparisonFor(t, f, staticArchive{})
	if rows == nil || len(rows) != 0 {
		t.Fatalf("empty archive rows = %#v, want empty list", rows)
	}
	// A pushed snapshot with a cutoff encoding still formats the pack currency.
	badPack := *f.pack
	badPack.FractionalDigits = -1
	comparator := BalanceSourceComparator{
		Ledger: BalanceQuery{Store: f.store, Pack: &badPack}, Archive: staticArchive{snapshots: []PushedSnapshot{pushedAt(f, at, 1)}},
	}
	if _, err := comparator.Compare(t.Context()); err == nil {
		t.Fatal("invalid pack scale formatted a pushed snapshot")
	}
}

func TestBalanceSourceComparisonHandler(t *testing.T) {
	t.Parallel()
	f, at := comparisonFixture(t)
	archive := staticArchive{snapshots: []PushedSnapshot{pushedAt(f, at, 120000)}}
	handler := NewBalanceSourceComparisonHandler(f.store, f.pack, archive)
	officer := accountOfficer()
	var rows []BalanceSourceComparison
	getLedgerResource(t, handler, officer, BalanceSourceComparisonsPath, http.StatusOK, &rows)
	if len(rows) != 1 || rows[0].Result != BalanceSourcesAgree || rows[0].Pushed.Debit != "1200.00" {
		t.Fatalf("comparison response = %+v", rows)
	}
	for _, actor := range []auth.Principal{
		{ID: "stranger", Roles: []auth.Role{auth.RoleMaker}},
		{},
	} {
		getLedgerResource(t, handler, actor, BalanceSourceComparisonsPath, http.StatusForbidden, nil)
	}
	ctx := auth.WithPrincipal(api.WithRequestID(t.Context(), "post"), officer)
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, httptest.NewRequestWithContext(ctx, http.MethodPost, BalanceSourceComparisonsPath, nil))
	if rec.Code != http.StatusMethodNotAllowed || rec.Header().Get("Allow") != http.MethodGet {
		t.Fatalf("POST comparison = %d, allow %q", rec.Code, rec.Header().Get("Allow"))
	}
	failing := NewBalanceSourceComparisonHandler(f.store, f.pack, staticArchive{err: errors.New("archive failed")})
	getLedgerResource(t, failing, officer, BalanceSourceComparisonsPath, http.StatusInternalServerError, nil)
	unavailable := NewBalanceSourceComparisonHandler(nil, f.pack, archive)
	getLedgerResource(t, unavailable, officer, BalanceSourceComparisonsPath, http.StatusInternalServerError, nil)
}
