package accounting

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/accounting/acctest"
	"github.com/mtjikuzu/civiclevy/internal/accounting/calc"
	"github.com/mtjikuzu/civiclevy/internal/api"
	"github.com/mtjikuzu/civiclevy/internal/auth"
	"github.com/mtjikuzu/civiclevy/internal/clock"
	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/domain"
	"github.com/mtjikuzu/civiclevy/internal/testpack"
)

const reportsURL = "/api/v1/accounting-reports/"

func reportRequest(t *testing.T, h http.Handler, method, kind string, role auth.Role, status int) string {
	t.Helper()
	ctx := api.WithRequestID(t.Context(), "example-request")
	if role != "" {
		ctx = auth.WithPrincipal(ctx, auth.Principal{ID: "reader", Roles: []auth.Role{role}, Office: "A"})
	}
	req := httptest.NewRequestWithContext(ctx, method, reportsURL+kind, nil)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != status || (status >= 400 && rec.Header().Get("Content-Type") != api.ProblemMediaType) {
		t.Fatalf("%s %s = %d %s, want %d", method, kind, rec.Code, rec.Body, status)
	}
	return rec.Body.String()
}

func readArrearsReport(t *testing.T, h http.Handler) ReportView {
	t.Helper()
	body := reportRequest(t, h, http.MethodGet, "arrears", officer, http.StatusOK)
	var report ReportView
	if err := json.Unmarshal([]byte(body), &report); err != nil {
		t.Fatal(err)
	}
	return report
}

func reportValueMinor(t *testing.T, pack *countrypack.Pack, value string) int64 {
	t.Helper()
	amount, err := pack.Money(value)
	if err != nil {
		t.Fatal(err)
	}
	return amount.MinorUnits()
}

func buildReportAtMonthEnd(t *testing.T, f postingFixture, holds string) (JobRun, ReportView) {
	t.Helper()
	ctx := t.Context()
	if holds != "" {
		runPrivileged(t, f, holds)
	}
	snapRun := requireSnapshotRun(t, jobWorker(t, f.store, f.clock.Now()), f, "2026-01-31")
	job := ReportSnapshots{Store: f.store, Pack: f.pack, Clock: f.clock}
	if err := job.RunDaily(ctx, ""); err != nil {
		t.Fatal(err)
	}
	return snapRun, readArrearsReport(t, NewReportHandler(f.store, f.pack, f.clock))
}

func TestArrearsReportTotalMatchesSnapshotsWithCategories(t *testing.T) {
	t.Parallel()
	f := newPostingFixture(t)
	ctx := t.Context()
	if _, err := f.post(ctx, f.entry("first")); err != nil {
		t.Fatal(err)
	}
	other := f.openSecondAccount(t)
	second := f.entry("second")
	second.Parts[0].Debit = postingTarget{AccountID: other, LiabilityID: 43}
	if _, err := f.post(ctx, second); err != nil {
		t.Fatal(err)
	}
	since := f.clock.Now().Add(-time.Hour).UTC().Format(time.RFC3339Nano)
	holds := fmt.Sprintf(`INSERT INTO hold
		(source,hold_reference,kind,account_id,liability_id,amount_minor,stops_interest,
		 stops_penalty,stops_collection,effective_from,effective_to,state,revision)
		VALUES ('source-a','hold-1','dispute',%d,42,500,false,false,true,'%s',NULL,'active',1),
		       ('source-a','hold-2','relief',%d,NULL,NULL,false,false,true,'%s',NULL,'active',1)`,
		f.account.ID, since, other, since)
	snapRun, report := buildReportAtMonthEnd(t, f, holds)
	assertReportMatchesSnapshotTotal(t, f, snapRun, report)
	if report.Kind != reportKindArrears || report.FlowMonth != "2026-02" ||
		len(report.AgeBands) != len(f.pack.Accounting.Reports.ArrearsAgeBands) {
		t.Fatalf("report header = %+v", report)
	}
	want := map[string]int64{
		"vat|0-30|collectable": 734,
		"vat|0-30|disputed":    500,
		"vat|0-30|held":        1234,
	}
	if got := stockAmounts(t, f.pack, report.Stock); !reflect.DeepEqual(got, want) {
		t.Fatalf("stock = %v, want %v", got, want)
	}
}

func assertReportMatchesSnapshotTotal(t *testing.T, f postingFixture, snapRun JobRun, report ReportView) {
	t.Helper()
	var sum int64
	err := f.store.QueryRow(t.Context(), `SELECT coalesce(sum(collectable_arrears_minor),0)::bigint
		FROM account_snapshot WHERE cutoff=$1`, snapRun.Cutoff).Scan(&sum)
	if err != nil {
		t.Fatal(err)
	}
	if reportValueMinor(t, f.pack, report.Total) != sum || !report.Cutoff.Equal(snapRun.Cutoff) {
		t.Fatalf("report total %s at %v, snapshot sum %d at %v", report.Total, report.Cutoff, sum, snapRun.Cutoff)
	}
}

func stockAmounts(t *testing.T, pack *countrypack.Pack, rows []ReportStockRow) map[string]int64 {
	t.Helper()
	out := make(map[string]int64, len(rows))
	for _, row := range rows {
		out[row.TaxType+"|"+row.AgeBand+"|"+row.Category] = reportValueMinor(t, pack, row.Amount)
	}
	return out
}

func TestReportViewReadRequiresCompleteSnapshotAndKnownKind(t *testing.T) {
	t.Parallel()
	f := newPostingFixture(t)
	ctx := t.Context()
	h := NewReportHandler(f.store, f.pack, f.clock)
	if body := reportRequest(t, h, http.MethodGet, "arrears", officer, http.StatusConflict); !strings.Contains(body, "report_not_ready") {
		t.Fatalf("missing snapshot = %s", body)
	}
	if body := reportRequest(t, h, http.MethodGet, "unknown", officer, http.StatusUnprocessableEntity); !strings.Contains(body, "report_kind_unknown") || !strings.Contains(body, "/kind") {
		t.Fatalf("unknown kind = %s", body)
	}
	reportRequest(t, h, http.MethodGet, "refund", officer, http.StatusConflict)
	reportRequest(t, h, http.MethodGet, "arrears", "", http.StatusUnauthorized)
	reportRequest(t, h, http.MethodGet, "arrears", auth.RoleApplicant, http.StatusForbidden)
	reportRequest(t, h, http.MethodPost, "arrears", officer, http.StatusMethodNotAllowed)

	if _, err := f.post(ctx, f.entry("first")); err != nil {
		t.Fatal(err)
	}
	_, complete := buildReportAtMonthEnd(t, f, "")
	later := complete.Cutoff.Add(time.Hour)
	_, err := f.store.Exec(ctx, `INSERT INTO report_snapshot (kind,cutoff,state,pack_version,rows)
		VALUES ('arrears',$1,'building',$2,'[{"section":"stock"}]'::jsonb)`, later, f.pack.Edition)
	if err != nil {
		t.Fatal(err)
	}
	again := readArrearsReport(t, h)
	if !again.Cutoff.Equal(complete.Cutoff) || again.Total != complete.Total {
		t.Fatalf("part-built snapshot served: %+v, want cutoff %v", again, complete.Cutoff)
	}
}

func TestArrearsReportFlowMatchesJournalFold(t *testing.T) {
	t.Parallel()
	f := newPostingFixture(t, allocationKind)
	ctx := t.Context()
	f.clock = clock.NewFixedClock(time.Date(2026, 1, 15, 12, 0, 0, 0, time.UTC))
	prior := f.entry("prior")
	prior.EffectiveOn = "2026-01-10"
	if _, err := f.post(ctx, prior); err != nil {
		t.Fatal(err)
	}
	f.clock = clock.NewFixedClock(time.Date(2026, 2, 14, 12, 0, 0, 0, time.UTC))
	current := f.entry("current")
	current.EffectiveOn = "2026-02-10"
	if _, err := f.post(ctx, current); err != nil {
		t.Fatal(err)
	}
	payment := f.payment()
	payment.EffectiveOn = "2026-02-10"
	if _, err := f.post(ctx, payment); err != nil {
		t.Fatal(err)
	}
	allocated := f.entry("allocated")
	allocated.MovementInstruction = MovementInstruction{Kind: allocationKind, Source: accountingSource}
	allocated.EffectiveOn = "2026-02-10"
	allocated.Parts = []postingPart{{Amount: f.amount, TaxType: "vat", Component: "TAXLB",
		Debit:  postingTarget{AccountID: f.account.ID, CreditID: 7},
		Credit: postingTarget{AccountID: f.account.ID, LiabilityID: 42}}}
	if _, err := f.post(ctx, allocated); err != nil {
		t.Fatal(err)
	}
	f.clock = clock.NewFixedClock(time.Date(2026, 2, 15, 2, 0, 0, 0, time.UTC))
	snapRun := requireSnapshotRun(t, jobWorker(t, f.store, f.clock.Now()), f, "2026-02-14")
	job := ReportSnapshots{Store: f.store, Pack: f.pack, Clock: f.clock}
	if err := job.RunDaily(ctx, ""); err != nil {
		t.Fatal(err)
	}
	report := readArrearsReport(t, NewReportHandler(f.store, f.pack, f.clock))
	assertReportMatchesSnapshotTotal(t, f, snapRun, report)
	if report.FlowMonth != "2026-02" {
		t.Fatalf("flow month = %s", report.FlowMonth)
	}
	wantRaised, wantCleared := foldMonthFlow(t, f, report)
	if wantRaised["vat"] == 0 || wantCleared["vat"] == 0 {
		t.Fatalf("fold flow is empty: raised %v cleared %v", wantRaised, wantCleared)
	}
	gotRaised, gotCleared := reportFlowTotals(t, f.pack, report.Flow)
	if !reflect.DeepEqual(gotRaised, wantRaised) || !reflect.DeepEqual(gotCleared, wantCleared) {
		t.Fatalf("report flow raised %v cleared %v, fold raised %v cleared %v",
			gotRaised, gotCleared, wantRaised, wantCleared)
	}
}

func foldMonthFlow(t *testing.T, f postingFixture, report ReportView) (map[string]int64, map[string]int64) {
	t.Helper()
	ctx := t.Context()
	cutoff, err := acctest.LoadAsOf(ctx, f.store, report.Cutoff)
	if err != nil {
		t.Fatal(err)
	}
	start, _, err := f.pack.LocalDayBounds(report.FlowMonth + "-01")
	if err != nil {
		t.Fatal(err)
	}
	before, err := acctest.LoadAsOf(ctx, f.store, start.Add(-time.Nanosecond))
	if err != nil {
		t.Fatal(err)
	}
	taxByLiability := liabilityTaxTypes(t, f)
	raised, cleared := map[string]int64{}, map[string]int64{}
	add := func(key acctest.LiabilityComponent, debit, credit int64) {
		tax := taxByLiability[key.Liability]
		raised[tax] += debit
		cleared[tax] += credit
	}
	for key, current := range cutoff.Liabilities {
		previous := before.Liabilities[key]
		add(key, current.Debit-previous.Debit, current.Credit-previous.Credit)
	}
	for key, previous := range before.Liabilities {
		if _, ok := cutoff.Liabilities[key]; ok {
			continue
		}
		add(key, -previous.Debit, -previous.Credit)
	}
	return raised, cleared
}

func liabilityTaxTypes(t *testing.T, f postingFixture) map[string]string {
	t.Helper()
	rows, err := f.store.Query(t.Context(), `SELECT l.id::text, a.tax_type
		FROM liability l JOIN taxpayer_account a ON a.id=l.account_id`)
	if err != nil {
		t.Fatal(err)
	}
	out := map[string]string{}
	for rows.Next() {
		var id, tax string
		if err := rows.Scan(&id, &tax); err != nil {
			t.Fatal(err)
		}
		out[id] = tax
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return out
}

func reportFlowTotals(t *testing.T, pack *countrypack.Pack, rows []ReportFlowRow) (map[string]int64, map[string]int64) {
	t.Helper()
	raised, cleared := map[string]int64{}, map[string]int64{}
	for _, row := range rows {
		raised[row.TaxType] += reportValueMinor(t, pack, row.Raised)
		cleared[row.TaxType] += reportValueMinor(t, pack, row.Cleared)
	}
	return raised, cleared
}

func TestReportSnapshotsBuildsEmptyReportAndSkipsSameDay(t *testing.T) {
	t.Parallel()
	f := newPostingFixture(t)
	ctx := t.Context()
	job := ReportSnapshots{Store: f.store, Pack: f.pack, Clock: f.clock}
	if job.Name() != reportSnapshotsKind {
		t.Fatalf("job name = %s", job.Name())
	}
	w := jobWorker(t, f.store, f.clock.Now())
	if _, err := w.Start(ctx, reportSnapshotsKind, "2026-01-31", f.pack.Edition); err != nil {
		t.Fatal(err)
	}
	if err := job.RunDaily(ctx, ""); err != nil {
		t.Fatal(err)
	}
	report := readArrearsReport(t, NewReportHandler(f.store, f.pack, f.clock))
	if report.Total != "0.00" || len(report.Stock) != 0 || len(report.Flow) != 0 || !report.Cutoff.Equal(f.clock.Now()) {
		t.Fatalf("empty report = %+v", report)
	}
	if err := job.RunDaily(ctx, ""); err != nil {
		t.Fatal(err)
	}
	var runs int
	if err := f.store.QueryRow(ctx, `SELECT count(*) FROM accounting.job_run WHERE kind=$1`, reportSnapshotsKind).Scan(&runs); err != nil || runs != 1 {
		t.Fatalf("report job runs = %d, %v, want 1", runs, err)
	}
}

func TestAgeBandAndReportRowHelpers(t *testing.T) {
	t.Parallel()
	thirty := 30
	bands := []countrypack.AgeBand{{Code: "0-30", FromDays: 0, ToDays: &thirty}, {Code: "over-30", FromDays: 31}}
	for _, tc := range []struct{ day, ref, want string }{
		{"2026-02-15", "2026-01-25", "0-30"},
		{"2026-02-15", "2026-01-01", "over-30"},
		{"2026-02-15", "2026-03-01", "0-30"},
	} {
		if band, err := ageBandFor(tc.day, tc.ref, bands); err != nil || band != tc.want {
			t.Fatalf("ageBandFor(%s, %s) = %q, %v, want %q", tc.day, tc.ref, band, err, tc.want)
		}
	}
	for _, bad := range [][2]string{{"bad", "2026-01-01"}, {"2026-01-01", "bad"}} {
		if _, err := ageBandFor(bad[0], bad[1], bands); err == nil {
			t.Fatalf("ageBandFor(%v) accepted an invalid day", bad)
		}
	}
	if _, err := ageBandFor("2026-01-01", "2026-01-01", nil); err == nil {
		t.Fatal("ageBandFor accepted an empty band set")
	}
	existing := []reportRow{{Section: reportFlowSection, TaxType: "vat", AgeBand: "over-30", Category: "held", RaisedMinor: 5, ClearedMinor: 5}}
	added := []reportRow{
		{Section: reportStockSection, TaxType: "vat", AgeBand: "0-30", Category: "collectable", AmountMinor: 7},
		{Section: reportStockSection, TaxType: "vat", AgeBand: "missing", Category: "held", AmountMinor: 2},
		{Section: reportStockSection, TaxType: "vat", AgeBand: "0-30", Category: "disputed"},
		{Section: reportStockSection, TaxType: "zzz", AgeBand: "over-30", Category: "unknown", AmountMinor: 1},
		{Section: reportStockSection, TaxType: "zzz", AgeBand: "over-30", Category: "collectable", AmountMinor: 3},
	}
	merged := mergeReportRows(existing, added, bands)
	if len(merged) != 5 || merged[0].AmountMinor != 7 || merged[len(merged)-1].Section != reportFlowSection {
		t.Fatalf("merged rows = %+v", merged)
	}
}

func TestReportSnapshotHelpersAndConflictBranches(t *testing.T) {
	t.Parallel()
	f := newPostingFixture(t)
	ctx := t.Context()
	if err := reportSnapshotConflictChecks(ctx, f); err != nil {
		t.Fatal(err)
	}
	_ = NewReportHandler(f.store, f.pack, nil)
	principal := auth.Principal{ID: "reader", Roles: []auth.Role{officer}}
	if _, err := (reportHandler{pack: f.pack}).read(ctx, principal, "id", reportKindArrears); err == nil {
		t.Fatal("nil store read was accepted")
	}
	if err := insertEmptyCompleteReport(ctx, f, f.clock.Now().Add(2*time.Hour)); err != nil {
		t.Fatal(err)
	}
	bad := badScalePack(f.pack)
	reader := reportHandler{store: f.store, pack: &bad, clock: f.clock, roles: f.pack.Permissions[readAccount]}
	if _, err := reader.read(ctx, principal, "id", reportKindArrears); err == nil {
		t.Fatal("invalid pack scale was accepted")
	}
}

func reportSnapshotConflictChecks(ctx context.Context, f postingFixture) error {
	return f.store.WithTx(ctx, func(ctx context.Context, tx pgx.Tx) error {
		cutoff, err := assertBuildingReportConflicts(ctx, tx, f)
		if err != nil {
			return err
		}
		return assertMalformedCompleteRefused(ctx, tx, f, cutoff)
	})
}

func assertBuildingReportConflicts(ctx context.Context, tx pgx.Tx, f postingFixture) (time.Time, error) {
	if _, err := loadBuildingReport(ctx, tx, reportKindArrears); err == nil {
		return time.Time{}, errors.New("missing building report was accepted")
	}
	cutoff := f.clock.Now().UTC().Truncate(time.Microsecond)
	if _, err := tx.Exec(ctx, `INSERT INTO report_snapshot (kind,cutoff,state,pack_version,rows)
		VALUES ('arrears',$1,'building',$2,'[]'::jsonb)`, cutoff, f.pack.Edition); err != nil {
		return time.Time{}, err
	}
	snap, err := loadBuildingReport(ctx, tx, reportKindArrears)
	if err != nil || snap.Kind != reportKindArrears {
		return time.Time{}, fmt.Errorf("load building report = %+v, %w", snap, err)
	}
	rows := []reportRow{{Section: reportStockSection, TaxType: "vat", AgeBand: "0-30", Category: "collectable", AmountMinor: 5}}
	if err := updateReportRows(ctx, tx, snap, rows); err != nil {
		return time.Time{}, err
	}
	if err := completeReportSnapshot(ctx, tx, snap, f.clock.Now()); err != nil {
		return time.Time{}, err
	}
	if err := completeReportSnapshot(ctx, tx, snap, f.clock.Now()); !errors.Is(err, domain.ErrConflict) {
		return time.Time{}, fmt.Errorf("second completion = %w, want conflict", err)
	}
	if err := updateReportRows(ctx, tx, snap, rows); !errors.Is(err, domain.ErrConflict) {
		return time.Time{}, fmt.Errorf("completed row update = %w, want conflict", err)
	}
	return cutoff, nil
}

func assertMalformedCompleteRefused(ctx context.Context, tx pgx.Tx, f postingFixture, cutoff time.Time) error {
	badCutoff := cutoff.Add(time.Hour)
	if _, err := tx.Exec(ctx, `INSERT INTO report_snapshot (kind,cutoff,state,pack_version,rows,built_at)
		VALUES ('arrears',$1,'complete',$2,'[1]'::jsonb,$3)`, badCutoff, f.pack.Edition, f.clock.Now()); err != nil {
		return err
	}
	if _, err := LoadLatestCompleteReport(ctx, tx, reportKindArrears); err == nil || errors.Is(err, domain.ErrNotFound) {
		return errors.New("malformed complete report was accepted")
	}
	return nil
}

func insertEmptyCompleteReport(ctx context.Context, f postingFixture, cutoff time.Time) error {
	_, err := f.store.Exec(ctx, `INSERT INTO report_snapshot (kind,cutoff,state,pack_version,rows,built_at)
		VALUES ('arrears',$1,'complete',$2,'[]'::jsonb,$3)`,
		cutoff.UTC().Truncate(time.Microsecond), f.pack.Edition, f.clock.Now())
	return err
}

func badScalePack(pack *countrypack.Pack) countrypack.Pack {
	bad := *pack
	bad.FractionalDigits = -1
	return bad
}

func TestReportFormattingAndCoverageHelpers(t *testing.T) {
	t.Parallel()
	coverage := holdCoverageSet{}
	if got := coverage.cover(0, true, 1); got != 0 {
		t.Fatalf("zero open hold coverage = %d", got)
	}
	rows := []reportRow{}
	addFlowRow(&rows, "vat", "0-30", categoryCollectable, 0, 0)
	if len(rows) != 0 {
		t.Fatalf("zero flow row was added: %+v", rows)
	}
	if standingCategory(&liabilityStanding{written: 5}) != categoryWrittenOff {
		t.Fatal("written-off liability category was not chosen")
	}
	zero := 0
	if band, err := ageBandFor("2026-02-15", "2026-01-25", []countrypack.AgeBand{{Code: "only", FromDays: 0, ToDays: &zero}}); err != nil || band != "only" {
		t.Fatalf("out-of-band fallback = %q, %v", band, err)
	}
	for cat, want := range map[string]int{
		categoryCollectable: 0, categoryDisputed: 1, categoryHeld: 2, categoryWrittenOff: 3, "unknown": 4,
	} {
		if got := categoryRank(cat); got != want {
			t.Fatalf("categoryRank(%s) = %d, want %d", cat, got, want)
		}
	}
	base := reportRow{Section: reportStockSection, TaxType: "vat", AgeBand: "0-30", Category: categoryCollectable}
	for _, cat := range []string{categoryWrittenOff, "unknown"} {
		other := base
		other.Category = cat
		if compareReportRows(base, other, nil) >= 0 {
			t.Fatalf("category %s did not sort after collectable", cat)
		}
	}
	pack, err := testpack.Default(clock.NewFixedClock(time.Date(2026, 12, 15, 12, 0, 0, 0, time.UTC)))
	if err != nil {
		t.Fatal(err)
	}
	cutoff := time.Date(2026, 12, 15, 12, 0, 0, 0, time.UTC)
	snap := ReportSnapshot{Kind: reportKindArrears, Cutoff: cutoff, Rows: []reportRow{{
		Section: reportStockSection, TaxType: "vat", AgeBand: "0-30", Category: categoryCollectable, AmountMinor: 100,
	}}}
	badTZ := *pack
	badTZ.Timezone = "Invalid/Zone"
	if _, err := formatReportView(&badTZ, snap); err == nil {
		t.Fatal("invalid timezone was accepted")
	}
	badScale := badScalePack(pack)
	if _, err := formatReportView(&badScale, snap); err == nil {
		t.Fatal("invalid scale stock row was accepted")
	}
	flowSnap := snap
	flowSnap.Rows = []reportRow{{
		Section: reportFlowSection, TaxType: "vat", AgeBand: "0-30", Category: categoryCollectable, RaisedMinor: 5,
	}}
	if _, err := formatReportView(&badScale, flowSnap); err == nil {
		t.Fatal("invalid scale flow row was accepted")
	}
}

func TestReportSnapshotRefusesSnapshotMismatch(t *testing.T) {
	t.Parallel()
	f := newPostingFixture(t)
	ctx := t.Context()
	if _, err := f.post(ctx, f.entry("first")); err != nil {
		t.Fatal(err)
	}
	requireSnapshotRun(t, jobWorker(t, f.store, f.clock.Now()), f, "2026-01-31")
	runPrivileged(t, f, fmt.Sprintf("UPDATE account_snapshot SET collectable_arrears_minor=999 WHERE account_id=%d", f.account.ID))
	job := ReportSnapshots{Store: f.store, Pack: f.pack, Clock: f.clock}
	if err := job.RunDaily(ctx, ""); err == nil {
		t.Fatal("report was built from a mismatched snapshot")
	}
	if body := reportRequest(t, NewReportHandler(f.store, f.pack, f.clock), http.MethodGet, "arrears", officer, http.StatusConflict); !strings.Contains(body, "report_not_ready") {
		t.Fatalf("mismatch left a readable report: %s", body)
	}
}

func TestStockRowsUsesPeriodEndWhenNoLiabilities(t *testing.T) {
	t.Parallel()
	pack, err := testpack.Default(clock.NewFixedClock(time.Date(2026, 12, 15, 12, 0, 0, 0, time.UTC)))
	if err != nil {
		t.Fatal(err)
	}
	r := ReportSnapshots{Pack: pack}
	build := reportBuild{
		account: reportAccount{TaxType: "vat"},
		day:     "2026-02-15",
		standings: map[int64]*liabilityStanding{
			1: {open: 0},
			2: {open: 100, periodStart: "2026-01-01", periodEnd: "2026-02-01"},
		},
	}
	periods := []reportPeriod{{start: "2026-02-01", end: "2026-02-01", amount: 100}}
	rows, err := r.stockRows(build, periods)
	if err != nil || len(rows) != 1 || rows[0].AgeBand != "0-30" || rows[0].AmountMinor != 100 {
		t.Fatalf("stock rows = %+v, %v", rows, err)
	}
	build.day = "bad-day"
	if _, err := r.stockRows(build, periods); err == nil {
		t.Fatal("invalid report day was accepted")
	}
}

func TestRegistryBalanceQueryReadsNoReportSnapshot(t *testing.T) {
	t.Parallel()
	f := newPostingFixture(t)
	ctx := t.Context()
	if _, err := f.post(ctx, f.entry("first")); err != nil {
		t.Fatal(err)
	}
	requireSnapshotRun(t, jobWorker(t, f.store, f.clock.Now()), f, "2026-01-31")
	job := ReportSnapshots{Store: f.store, Pack: f.pack, Clock: f.clock}
	if err := job.RunDaily(ctx, ""); err != nil {
		t.Fatal(err)
	}
	runPrivileged(t, f, `REVOKE SELECT ON accounting.report_snapshot FROM civiclevy_accounting_runtime`)
	balance := snapshotBalanceAt(t, f, snapshotKey(f), f.clock.Now())
	if balance.Kind != calc.Debit || balance.Debit != "12.34" {
		t.Fatalf("registry balance read report snapshot: %+v", balance)
	}
}
