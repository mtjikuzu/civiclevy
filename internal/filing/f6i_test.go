package filing_test

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/filing"
	"github.com/mtjikuzu/civiclevy/internal/store"
	"github.com/mtjikuzu/civiclevy/internal/store/storetest"
)

func f6iOpenStore(t *testing.T) (*store.Store, string) {
	t.Helper()
	base := storetest.MigratedURL(t)
	registry, err := store.New(t.Context(), base)
	if err != nil {
		t.Fatalf("open registry store: %v", err)
	}
	if err := registry.Init(t.Context()); err != nil {
		registry.Close()
		t.Fatalf("apply registry migrations: %v", err)
	}
	registry.Close()
	st, err := store.New(t.Context(), base,
		store.WithSchema(filing.Schema),
		store.WithRuntimeRole(filing.RuntimeRole),
		store.WithVersionTable(filing.VersionTable),
		store.WithMigrations(filing.Migrations()),
		store.WithFilingSchemaBootstrap(),
	)
	if err != nil {
		t.Fatalf("open filing store: %v", err)
	}
	t.Cleanup(st.Close)
	if err := st.Init(t.Context()); err != nil {
		t.Fatalf("apply filing migrations: %v", err)
	}
	return st, base
}

func f6iSeedView(t *testing.T, st *store.Store, ref, taxType, segment string) {
	t.Helper()
	if _, err := st.Exec(t.Context(),
		`INSERT INTO registration_view
		 (registration_reference, taxpayer_reference, tin, tax_type, office, segment,
		  owner_principal, parent_state, state, effective_start, frequency,
		  fiscal_year_end, view_state, revision)
		 VALUES ($1, $2, $3, $4, 'A', $5, 'principal-owner', 'active', 'active',
		         '2026-07-01', 'monthly', '12-31', 'ready', 1)`,
		ref, "taxpayer-"+ref, "tin-"+ref, taxType, segment); err != nil {
		t.Fatalf("insert registration view %s: %v", ref, err)
	}
}

func f6iSeedObligation(t *testing.T, st *store.Store,
	ref, registration, periodStart, due, state string,
) {
	t.Helper()
	start, err := time.Parse(time.DateOnly, periodStart)
	if err != nil {
		t.Fatalf("parse period start %q: %v", periodStart, err)
	}
	periodEnd := start.AddDate(0, 1, 0).Format(time.DateOnly)
	if _, err := st.Exec(t.Context(),
		`INSERT INTO obligation
		 (reference, registration_reference, return_type, period_start, period_end,
		  opens_on, statutory_due_date, effective_due_date, extended_due_date,
		  state, filed_return, revision)
		 VALUES ($1, $2, 'vat_monthly', $3, $4, $3, $5, $5, '', $6, '', 1)`,
		ref, registration, periodStart, periodEnd, due, state); err != nil {
		t.Fatalf("insert obligation %s: %v", ref, err)
	}
}

func f6iSeedReturn(t *testing.T, st *store.Store,
	returnRef, registration, obligation string,
) {
	t.Helper()
	if _, err := st.Exec(t.Context(),
		`INSERT INTO tax_return
		 (reference, obligation, registration_reference, return_type,
		  standing_version, latest_version_no, review_flag, linked_return, revision)
		 VALUES ($1, $2, $3, 'vat_monthly', 0, 1, false, '', 1)`,
		returnRef, obligation, registration); err != nil {
		t.Fatalf("insert tax return %s: %v", returnRef, err)
	}
}

type f6iVersionSpec struct {
	returnRef string
	version   int
	kind      string
	state     string
	channel   string
	nilReturn bool
	filedAt   time.Time
	filedOn   string
}

func f6iSeedVersion(t *testing.T, st *store.Store, v f6iVersionSpec) {
	t.Helper()
	if _, err := st.Exec(t.Context(),
		`INSERT INTO return_version
		 ("return", version_no, kind, prior_version, state, channel, definition_code,
		  definition_version, content, content_digest, nil, reason, acknowledged_warnings,
		  submitted_by, on_behalf_of, filed_at, filed_on, revision)
		 VALUES ($1, $2, $3, $4, $5, $6, 'vat_monthly', 1, '{}'::jsonb,
		         repeat('a', 64), $7, '', '[]'::jsonb, 'principal-owner', '', $8, $9, 1)`,
		v.returnRef, v.version, v.kind, v.version-1, v.state, v.channel, v.nilReturn,
		v.filedAt.UTC(), v.filedOn); err != nil {
		t.Fatalf("insert return version %s/v%d: %v", v.returnRef, v.version, err)
	}
}

type f6iFiledReturnSpec struct {
	returnRef    string
	registration string
	obligation   string
	kind         string
	state        string
	channel      string
	nilReturn    bool
	filedAt      time.Time
	filedOn      string
}

func f6iSeedFiledReturn(t *testing.T, st *store.Store, spec f6iFiledReturnSpec) {
	t.Helper()
	f6iSeedReturn(t, st, spec.returnRef, spec.registration, spec.obligation)
	f6iSeedVersion(t, st, f6iVersionSpec{
		returnRef: spec.returnRef, version: 1, kind: spec.kind, state: spec.state,
		channel: spec.channel, nilReturn: spec.nilReturn, filedAt: spec.filedAt,
		filedOn: spec.filedOn,
	})
}

const f6iPeriod = "2027-Q1"

func f6iLoadRows(t *testing.T, st *store.Store) (filing.PerformanceSnapshot, map[string]filing.PerformanceRow) {
	t.Helper()
	snapshot, found, err := filing.LoadLatestCompletePerformanceSnapshot(t.Context(), st, f6iPeriod)
	if err != nil {
		t.Fatalf("load performance snapshot %s: %v", f6iPeriod, err)
	}
	if !found {
		t.Fatalf("no complete performance snapshot for %s", f6iPeriod)
	}
	rows := make(map[string]filing.PerformanceRow, len(snapshot.Rows))
	for _, row := range snapshot.Rows {
		rows[row.TaxType+"|"+row.Segment+"|"+row.Measure] = row
	}
	return snapshot, rows
}

func f6iAssertMeasures(t *testing.T, rows map[string]filing.PerformanceRow,
	taxType, segment string, want map[string][2]int64,
) {
	t.Helper()
	for measure, ratio := range want {
		row, ok := rows[taxType+"|"+segment+"|"+measure]
		if !ok {
			t.Fatalf("missing measure %s/%s/%s/%s", f6iPeriod, taxType, segment, measure)
		}
		if row.Period != f6iPeriod || row.TaxType != taxType || row.Segment != segment ||
			row.Measure != measure || row.Numerator != ratio[0] || row.Denominator != ratio[1] {
			t.Fatalf("measure %s/%s/%s = %+v, want %d/%d",
				f6iPeriod, taxType, segment, row, ratio[0], ratio[1])
		}
	}
}

type f6iCounts struct {
	due, onTime, late, unfiled, electronic int64
	nilReturns, chronic                    int64
	autoCorrected, deemed, replaced        int64
}

func f6iAllMeasures(c f6iCounts) map[string][2]int64 {
	return map[string][2]int64{
		filing.PerformanceMeasureObligationsDue:          {c.due, c.due},
		filing.PerformanceMeasureFiledOnTime:             {c.onTime, c.due},
		filing.PerformanceMeasureFiledLate:               {c.late, c.due},
		filing.PerformanceMeasureUnfiled:                 {c.unfiled, c.due},
		filing.PerformanceMeasureFiledElectronically:     {c.electronic, c.due},
		filing.PerformanceMeasureNil:                     {c.nilReturns, c.due},
		filing.PerformanceMeasureChronicNilRegistrations: {c.chronic, c.due},
		filing.PerformanceMeasureAutoCorrected:           {c.autoCorrected, c.due},
		filing.PerformanceMeasureDeemed:                  {c.deemed, c.due},
		filing.PerformanceMeasureDeemedReplaced:          {c.replaced, c.due},
	}
}

func TestF6iBuildsQuarterSnapshotWithExactOnTimeRate(t *testing.T) {
	t.Parallel()
	st, _ := f6iOpenStore(t)
	pack := f1dReferencePack(t)
	f6iSeedHundredObligations(t, st)
	at := time.Date(2027, time.April, 1, 2, 0, 0, 0, time.UTC)
	c := newDailyTestClock(at)
	daily := filing.NewDaily(st, pack, c)
	if err := daily.RunPerformanceSnapshot(t.Context()); err != nil {
		t.Fatalf("RunPerformanceSnapshot: %v", err)
	}
	snapshot, rows := f6iLoadRows(t, st)
	if !snapshot.Complete || !snapshot.Cutoff.Equal(at) || !snapshot.BuiltAt.Equal(at) ||
		snapshot.Period != f6iPeriod {
		t.Fatalf("snapshot = %+v, want complete at cutoff %s", snapshot, at)
	}
	if len(snapshot.Rows) != 10 {
		t.Fatalf("snapshot rows = %d, want ten measures", len(snapshot.Rows))
	}
	want := f6iAllMeasures(f6iCounts{due: 100, onTime: 80, unfiled: 20, electronic: 80})
	f6iAssertMeasures(t, rows, "vat", "large", want)
	f6iAssertSnapshotCounts(t, st, 1)
	f6iAssertJob(t, st, at, 1)
	if err := daily.RunPerformanceSnapshot(t.Context()); err != nil {
		t.Fatalf("repeat RunPerformanceSnapshot: %v", err)
	}
	f6iAssertSnapshotCounts(t, st, 1)
}

func f6iAssertJob(t *testing.T, st *store.Store, day time.Time, progress int64) {
	t.Helper()
	window := time.Date(day.Year(), day.Month(), day.Day(), 0, 0, 0, 0, time.UTC)
	var completed bool
	var got int64
	if err := st.QueryRow(t.Context(),
		`SELECT completed_at IS NOT NULL, progress FROM job_run
		 WHERE job = $1 AND scope = 'all' AND due_window = $2`,
		filing.JobPerformanceSnapshot, window).Scan(&completed, &got); err != nil {
		t.Fatalf("read performance snapshot job run: %v", err)
	}
	if !completed || got != progress {
		t.Fatalf("performance snapshot job completed=%v progress=%d, want true/%d",
			completed, got, progress)
	}
}

func TestF6iBuildsOneCompleteSnapshotPerReportingPeriod(t *testing.T) {
	t.Parallel()
	st, _ := f6iOpenStore(t)
	pack := f1dReferencePack(t)
	f6iSeedView(t, st, "reg-two-periods", "vat", "large")
	f6iSeedObligation(t, st, "ob-q4", "reg-two-periods", "2026-11-01", "2026-12-20", "filed")
	f6iSeedFiledReturn(t, st, f6iFiledReturnSpec{
		returnRef: "ret-q4", registration: "reg-two-periods", obligation: "ob-q4",
		kind: "original", state: "submitted", channel: "api",
		filedAt: time.Date(2026, 12, 15, 9, 0, 0, 0, time.UTC), filedOn: "2026-12-15",
	})
	f6iSeedObligation(t, st, "ob-q1", "reg-two-periods", "2026-12-01", "2027-01-20", "filed")
	f6iSeedFiledReturn(t, st, f6iFiledReturnSpec{
		returnRef: "ret-q1", registration: "reg-two-periods", obligation: "ob-q1",
		kind: "original", state: "submitted", channel: "api",
		filedAt: time.Date(2027, 1, 15, 9, 0, 0, 0, time.UTC), filedOn: "2027-01-15",
	})
	at := time.Date(2027, time.April, 1, 2, 0, 0, 0, time.UTC)
	if err := filing.NewDaily(st, pack, newDailyTestClock(at)).RunPerformanceSnapshot(t.Context()); err != nil {
		t.Fatalf("RunPerformanceSnapshot: %v", err)
	}
	for _, period := range []string{"2026-Q4", "2027-Q1"} {
		snapshot, found, err := filing.LoadLatestCompletePerformanceSnapshot(t.Context(), st, period)
		if err != nil || !found || !snapshot.Complete || len(snapshot.Rows) != 10 {
			t.Fatalf("snapshot %s found=%v complete=%v rows=%d err=%v, want complete with ten rows",
				period, found, snapshot.Complete, len(snapshot.Rows), err)
		}
	}
	f6iAssertSnapshotCounts(t, st, 2)
	f6iAssertJob(t, st, at, 2)
}

func f6iSeedHundredObligations(t *testing.T, st *store.Store) {
	t.Helper()
	if _, err := st.Exec(t.Context(), `
		INSERT INTO registration_view
		 (registration_reference, taxpayer_reference, tin, tax_type, office, segment,
		  owner_principal, parent_state, state, effective_start, frequency,
		  fiscal_year_end, view_state, revision)
		SELECT 'typereg-perf-' || lpad(n::text, 3, '0'), 'taxpayer-' || n,
		       lpad(n::text, 9, '0'), 'vat', 'A', 'large', 'owner-' || n,
		       'active', 'active', '2026-12-01', 'monthly', '12-31', 'ready', 1
		FROM generate_series(1, 100) AS n`); err != nil {
		t.Fatalf("seed hundred views: %v", err)
	}
	if _, err := st.Exec(t.Context(), `
		INSERT INTO obligation
		 (reference, registration_reference, return_type, period_start, period_end,
		  opens_on, statutory_due_date, effective_due_date, extended_due_date,
		  state, filed_return, first_filed_on, revision)
		SELECT 'ob-perf-' || lpad(n::text, 3, '0'), 'typereg-perf-' || lpad(n::text, 3, '0'),
		       'vat_monthly', '2026-12-01', '2027-01-01', '2027-01-01',
		       '2027-01-20', '2027-01-20', '',
		       CASE WHEN n <= 80 THEN 'filed' ELSE 'open' END,
		       CASE WHEN n <= 80 THEN 'return-perf-' || lpad(n::text, 3, '0') ELSE '' END,
		       CASE WHEN n <= 80 THEN '2027-01-15' ELSE '' END, 1
		FROM generate_series(1, 100) AS n`); err != nil {
		t.Fatalf("seed hundred obligations: %v", err)
	}
	if _, err := st.Exec(t.Context(), `
		INSERT INTO tax_return
		 (reference, obligation, registration_reference, return_type,
		  standing_version, latest_version_no, review_flag, linked_return, revision)
		SELECT 'return-perf-' || lpad(n::text, 3, '0'), 'ob-perf-' || lpad(n::text, 3, '0'),
		       'typereg-perf-' || lpad(n::text, 3, '0'), 'vat_monthly', 1, 1, false, '', 1
		FROM generate_series(1, 80) AS n`); err != nil {
		t.Fatalf("seed hundred returns: %v", err)
	}
	if _, err := st.Exec(t.Context(), `
		INSERT INTO return_version
		 ("return", version_no, kind, prior_version, state, channel, definition_code,
		  definition_version, content, content_digest, nil, reason, acknowledged_warnings,
		  submitted_by, on_behalf_of, filed_at, filed_on, revision)
		SELECT 'return-perf-' || lpad(n::text, 3, '0'), 1, 'original', 0, 'submitted',
		       'api', 'vat_monthly', 1, '{}'::jsonb, repeat('a', 64), false, '',
		       '[]'::jsonb, 'principal-owner', '', $1, '2027-01-15', 1
		FROM generate_series(1, 80) AS n`,
		time.Date(2027, time.January, 15, 9, 0, 0, 0, time.UTC)); err != nil {
		t.Fatalf("seed hundred versions: %v", err)
	}
}

func f6iAssertSnapshotCounts(t *testing.T, st *store.Store, complete int) {
	t.Helper()
	var gotComplete, gotIncomplete int
	if err := st.QueryRow(t.Context(),
		`SELECT count(*) FILTER (WHERE complete), count(*) FILTER (WHERE NOT complete)
		 FROM performance_snapshot`).Scan(&gotComplete, &gotIncomplete); err != nil {
		t.Fatalf("count performance snapshots: %v", err)
	}
	if gotComplete != complete || gotIncomplete != 0 {
		t.Fatalf("performance snapshots complete=%d incomplete=%d, want %d/0",
			gotComplete, gotIncomplete, complete)
	}
}

func TestF6iCountsReturnInsideApprovedExtensionAsOnTime(t *testing.T) {
	t.Parallel()
	f := newF2gFixture(t)
	f.seedObligation(f2fOpenObligation())
	created := f.propose()
	decision := f.decide(f1eCheckerA(), created.Reference, `{"decision":"approve","revision":1}`)
	decodeF2fView(t, decision, http.StatusOK)
	f.clock.Set(time.Date(2027, time.January, 25, 9, 0, 0, 0, time.UTC))
	returns := filing.NewReturnHandler(f.st, f.pack, f.clock, f1oTestOptions()...)
	opened := f1iOpenReturn(t, returns, "ob-dec")
	f1iDecodeReturn(t, f1iRequest(t, returns, f1eOwner1(), http.MethodPut,
		f1iDraftPath(opened.Reference), `{"revision":1,"fields":`+f1jCleanDraft+`}`),
		http.StatusOK)
	submitted := f1lDecodeVersion(t, f1lSubmit(t, returns, f1eOwner1(),
		opened.Reference, `{}`, "f6i-extension-key"), http.StatusCreated)
	if submitted.FiledOn != "2027-01-25" {
		t.Fatalf("filed_on = %s, want 2027-01-25", submitted.FiledOn)
	}
	f.clock.Set(time.Date(2027, time.April, 1, 2, 0, 0, 0, time.UTC))
	if err := filing.NewDaily(f.st, f.pack, f.clock).RunPerformanceSnapshot(t.Context()); err != nil {
		t.Fatalf("RunPerformanceSnapshot: %v", err)
	}
	_, rows := f6iLoadRows(t, f.st)
	want := map[string][2]int64{
		filing.PerformanceMeasureObligationsDue: {1, 1},
		filing.PerformanceMeasureFiledOnTime:    {1, 1},
		filing.PerformanceMeasureFiledLate:      {0, 1},
		filing.PerformanceMeasureUnfiled:        {0, 1},
	}
	f6iAssertMeasures(t, rows, "vat", "small", want)
}

func TestF6iReportsEveryMeasureByTaxTypeAndSegment(t *testing.T) {
	t.Parallel()
	st, _ := f6iOpenStore(t)
	pack := f1dReferencePack(t)
	f6iSeedMeasureMix(t, st)
	at := time.Date(2027, time.April, 15, 2, 0, 0, 0, time.UTC)
	c := newDailyTestClock(at)
	if err := filing.NewDaily(st, pack, c).RunPerformanceSnapshot(t.Context()); err != nil {
		t.Fatalf("RunPerformanceSnapshot: %v", err)
	}
	snapshot, rows := f6iLoadRows(t, st)
	if len(snapshot.Rows) != 30 {
		t.Fatalf("snapshot rows = %d, want 30 for three groups and ten measures", len(snapshot.Rows))
	}
	f6iAssertMeasures(t, rows, "vat", "large",
		f6iAllMeasures(f6iCounts{due: 8, onTime: 3, late: 2, unfiled: 3, electronic: 4, nilReturns: 1, autoCorrected: 1, deemed: 2, replaced: 1}))
	f6iAssertMeasures(t, rows, "vat", "small", map[string][2]int64{
		filing.PerformanceMeasureObligationsDue:          {1, 1},
		filing.PerformanceMeasureFiledOnTime:             {0, 1},
		filing.PerformanceMeasureFiledLate:               {0, 1},
		filing.PerformanceMeasureUnfiled:                 {1, 1},
		filing.PerformanceMeasureFiledElectronically:     {0, 1},
		filing.PerformanceMeasureNil:                     {0, 1},
		filing.PerformanceMeasureChronicNilRegistrations: {0, 1},
		filing.PerformanceMeasureAutoCorrected:           {0, 1},
		filing.PerformanceMeasureDeemed:                  {0, 1},
		filing.PerformanceMeasureDeemedReplaced:          {0, 1},
	})
	f6iAssertMeasures(t, rows, "paye", "large", map[string][2]int64{
		filing.PerformanceMeasureObligationsDue:          {1, 1},
		filing.PerformanceMeasureFiledOnTime:             {1, 1},
		filing.PerformanceMeasureFiledLate:               {0, 1},
		filing.PerformanceMeasureUnfiled:                 {0, 1},
		filing.PerformanceMeasureFiledElectronically:     {1, 1},
		filing.PerformanceMeasureNil:                     {0, 1},
		filing.PerformanceMeasureChronicNilRegistrations: {0, 1},
	})
}

func f6iSeedMeasureMix(t *testing.T, st *store.Store) {
	t.Helper()
	vatLarge := []struct {
		ref     string
		ob      string
		state   string
		due     string
		channel string
		filedOn string
		filedAt time.Time
		nilFlag bool
	}{
		{"reg-l1", "ob-l1", "filed", "2027-01-20", "api", "2027-01-15", time.Date(2027, 1, 15, 9, 0, 0, 0, time.UTC), true},
		{"reg-l2", "ob-l2", "filed", "2027-01-20", "api", "2027-01-18", time.Date(2027, 1, 18, 9, 0, 0, 0, time.UTC), false},
		{"reg-l3", "ob-l3", "filed", "2027-02-20", "counter", "2027-02-25", time.Date(2027, 2, 25, 9, 0, 0, 0, time.UTC), false},
	}
	for i, item := range vatLarge {
		f6iSeedView(t, st, item.ref, "vat", "large")
		f6iSeedObligation(t, st, item.ob, item.ref, "2027-01-01", item.due, item.state)
		f6iSeedFiledReturn(t, st, f6iFiledReturnSpec{
			returnRef: "ret-l" + string(rune('1'+i)), registration: item.ref,
			obligation: item.ob, kind: "original", state: "submitted",
			channel: item.channel, nilReturn: item.nilFlag,
			filedAt: item.filedAt, filedOn: item.filedOn,
		})
	}
	f6iSeedAutoCorrected(t, st)
	f6iSeedDeemedCases(t, st)
	f6iSeedAfterCutoff(t, st)
	f6iSeedExcludedAndOtherGroups(t, st)
}

func f6iSeedAutoCorrected(t *testing.T, st *store.Store) {
	t.Helper()
	f6iSeedView(t, st, "reg-l4", "vat", "large")
	f6iSeedObligation(t, st, "ob-l4", "reg-l4", "2027-01-01", "2027-03-20", "filed")
	f6iSeedReturn(t, st, "ret-l4", "reg-l4", "ob-l4")
	at := time.Date(2027, 3, 25, 9, 0, 0, 0, time.UTC)
	f6iSeedVersion(t, st, f6iVersionSpec{returnRef: "ret-l4", version: 1,
		kind: "original", state: "replaced", channel: "api", filedAt: at, filedOn: "2027-03-25"})
	f6iSeedVersion(t, st, f6iVersionSpec{returnRef: "ret-l4", version: 2,
		kind: "auto_correction", state: "submitted", channel: "api", filedAt: at, filedOn: "2027-03-25"})
}

func f6iSeedDeemedCases(t *testing.T, st *store.Store) {
	t.Helper()
	// Unfiled obligation with a posted deemed version.
	f6iSeedView(t, st, "reg-l5", "vat", "large")
	f6iSeedObligation(t, st, "ob-l5", "reg-l5", "2027-01-01", "2027-02-20", "escalated")
	f6iSeedFiledReturn(t, st, f6iFiledReturnSpec{
		returnRef: "ret-l5", registration: "reg-l5", obligation: "ob-l5",
		kind: "deemed", state: "posted", channel: "api",
		filedAt: time.Date(2027, 3, 1, 9, 0, 0, 0, time.UTC), filedOn: "2027-03-01",
	})
	// Actual on-time return replacing a deemed version.
	f6iSeedView(t, st, "reg-l6", "vat", "large")
	f6iSeedObligation(t, st, "ob-l6", "reg-l6", "2027-01-01", "2027-02-20", "filed")
	f6iSeedReturn(t, st, "ret-l6", "reg-l6", "ob-l6")
	f6iSeedVersion(t, st, f6iVersionSpec{returnRef: "ret-l6", version: 1,
		kind: "deemed", state: "replaced", channel: "api",
		filedAt: time.Date(2027, 2, 5, 9, 0, 0, 0, time.UTC), filedOn: "2027-02-05"})
	f6iSeedVersion(t, st, f6iVersionSpec{returnRef: "ret-l6", version: 2,
		kind: "original", state: "submitted", channel: "api",
		filedAt: time.Date(2027, 2, 10, 9, 0, 0, 0, time.UTC), filedOn: "2027-02-10"})
	// Plain unfiled obligation.
	f6iSeedView(t, st, "reg-l7", "vat", "large")
	f6iSeedObligation(t, st, "ob-l7", "reg-l7", "2027-01-01", "2027-02-20", "overdue")
}

func f6iSeedAfterCutoff(t *testing.T, st *store.Store) {
	t.Helper()
	f6iSeedView(t, st, "reg-l8", "vat", "large")
	f6iSeedObligation(t, st, "ob-l8", "reg-l8", "2027-01-01", "2027-03-20", "filed")
	f6iSeedFiledReturn(t, st, f6iFiledReturnSpec{
		returnRef: "ret-l8", registration: "reg-l8", obligation: "ob-l8",
		kind: "original", state: "submitted", channel: "api",
		filedAt: time.Date(2027, 4, 20, 9, 0, 0, 0, time.UTC), filedOn: "2027-04-20",
	})
}

func f6iSeedExcludedAndOtherGroups(t *testing.T, st *store.Store) {
	t.Helper()
	f6iSeedView(t, st, "reg-lc", "vat", "large")
	f6iSeedObligation(t, st, "ob-lc", "reg-lc", "2027-01-01", "2027-02-20", "cancelled")
	f6iSeedView(t, st, "reg-lw", "vat", "large")
	f6iSeedObligation(t, st, "ob-lw", "reg-lw", "2027-01-01", "2027-02-20", "waived")
	f6iSeedView(t, st, "reg-s1", "vat", "small")
	f6iSeedObligation(t, st, "ob-s1", "reg-s1", "2027-01-01", "2027-01-20", "open")
	f6iSeedView(t, st, "reg-p1", "paye", "large")
	f6iSeedObligation(t, st, "ob-p1", "reg-p1", "2027-01-01", "2027-01-15", "filed")
	f6iSeedFiledReturn(t, st, f6iFiledReturnSpec{
		returnRef: "ret-p1", registration: "reg-p1", obligation: "ob-p1",
		kind: "original", state: "submitted", channel: "api",
		filedAt: time.Date(2027, 1, 10, 9, 0, 0, 0, time.UTC), filedOn: "2027-01-10",
	})
}

func TestF6iCountsRegistrationsWithChronicNilRun(t *testing.T) {
	t.Parallel()
	st, _ := f6iOpenStore(t)
	pack := f1dReferencePack(t)
	f6iSeedNilRegistration(t, st, "reg-chronic", []bool{true, true, true, true, true, true})
	f6iSeedNilRegistration(t, st, "reg-short", []bool{true, true, true, true, true, false})
	f6iSeedNilRegistration(t, st, "reg-broken", []bool{true, true, false, true, true, true})
	at := time.Date(2027, time.April, 15, 2, 0, 0, 0, time.UTC)
	if err := filing.NewDaily(st, pack, newDailyTestClock(at)).RunPerformanceSnapshot(t.Context()); err != nil {
		t.Fatalf("RunPerformanceSnapshot: %v", err)
	}
	_, rows := f6iLoadRows(t, st)
	want := map[string][2]int64{
		filing.PerformanceMeasureObligationsDue:          {3, 3},
		filing.PerformanceMeasureFiledOnTime:             {3, 3},
		filing.PerformanceMeasureFiledElectronically:     {3, 3},
		filing.PerformanceMeasureNil:                     {2, 3},
		filing.PerformanceMeasureChronicNilRegistrations: {1, 3},
	}
	f6iAssertMeasures(t, rows, "vat", "large", want)
}

func f6iSeedNilRegistration(t *testing.T, st *store.Store, ref string, nilFlags []bool) {
	t.Helper()
	f6iSeedView(t, st, ref, "vat", "large")
	start := time.Date(2026, time.July, 1, 0, 0, 0, 0, time.UTC)
	for i, nilReturn := range nilFlags {
		periodStart := start.AddDate(0, i, 0)
		due := start.AddDate(0, i+1, 0).AddDate(0, 0, 19)
		obligation := ref + "-ob-" + periodStart.Format("200601")
		returnRef := ref + "-ret-" + periodStart.Format("200601")
		f6iSeedObligation(t, st, obligation, ref, periodStart.Format(time.DateOnly),
			due.Format(time.DateOnly), "filed")
		filedOn := due.AddDate(0, 0, -10)
		f6iSeedFiledReturn(t, st, f6iFiledReturnSpec{
			returnRef: returnRef, registration: ref, obligation: obligation,
			kind: "original", state: "submitted", channel: "api", nilReturn: nilReturn,
			filedAt: filedOn.Add(9 * time.Hour), filedOn: filedOn.Format(time.DateOnly),
		})
	}
}

func TestF6iFailedBuildKeepsPreviousCompleteSnapshotAndResumes(t *testing.T) {
	t.Parallel()
	st, base := f6iOpenStore(t)
	pack := f1dReferencePack(t)
	at1 := time.Date(2027, time.April, 1, 2, 0, 0, 0, time.UTC)
	c := newDailyTestClock(at1)
	f6iSeedFirstSimplePeriod(t, st)
	daily := filing.NewDaily(st, pack, c)
	if err := daily.RunPerformanceSnapshot(t.Context()); err != nil {
		t.Fatalf("first RunPerformanceSnapshot: %v", err)
	}
	first, _ := f6iLoadRows(t, st)
	if !first.Cutoff.Equal(at1) {
		t.Fatalf("first cutoff = %s, want %s", first.Cutoff, at1)
	}
	f6iSeedSecondSimpleObligation(t, st)
	at2 := time.Date(2027, time.April, 2, 2, 0, 0, 0, time.UTC)
	c.Set(at2)
	f6iInstallRowFailure(t, base)
	if err := daily.RunPerformanceSnapshot(t.Context()); err == nil {
		t.Fatal("RunPerformanceSnapshot succeeded despite injected row failure")
	}
	f6iAssertPreviousSnapshot(t, st, at1)
	f6iRemoveRowFailure(t, base)
	f6iInstallSnapshotFailure(t, base)
	if err := daily.RunPerformanceSnapshot(t.Context()); err == nil {
		t.Fatal("RunPerformanceSnapshot succeeded despite injected complete failure")
	}
	f6iAssertPreviousSnapshot(t, st, at1)
	f6iRemoveSnapshotFailure(t, base)
	if err := daily.RunPerformanceSnapshot(t.Context()); err != nil {
		t.Fatalf("resume RunPerformanceSnapshot: %v", err)
	}
	resumed, rows := f6iLoadRows(t, st)
	if !resumed.Cutoff.Equal(at2) || !resumed.Complete {
		t.Fatalf("resumed snapshot = %+v, want complete cutoff %s", resumed, at2)
	}
	f6iAssertMeasures(t, rows, "vat", "large", map[string][2]int64{
		filing.PerformanceMeasureObligationsDue: {2, 2},
		filing.PerformanceMeasureFiledOnTime:    {2, 2},
	})
	f6iAssertSnapshotCounts(t, st, 2)
	f6iAssertJob(t, st, at2, 1)
	if err := daily.RunPerformanceSnapshot(t.Context()); err != nil {
		t.Fatalf("repeat RunPerformanceSnapshot: %v", err)
	}
	f6iAssertSnapshotCounts(t, st, 2)
}

func f6iAssertPreviousSnapshot(t *testing.T, st *store.Store, at time.Time) {
	t.Helper()
	previous, rows := f6iLoadRows(t, st)
	if !previous.Cutoff.Equal(at) {
		t.Fatalf("cutoff after failed build = %s, want previous complete cutoff %s", previous.Cutoff, at)
	}
	f6iAssertMeasures(t, rows, "vat", "large", map[string][2]int64{
		filing.PerformanceMeasureObligationsDue: {1, 1},
		filing.PerformanceMeasureFiledOnTime:    {1, 1},
	})
	f6iAssertSnapshotCounts(t, st, 1)
}

func f6iInstallRowFailure(t *testing.T, base string) {
	t.Helper()
	execAdmin(t, base, `CREATE FUNCTION filing.filing_test_fail_performance_row()
		RETURNS trigger LANGUAGE plpgsql AS $$
		BEGIN
			RAISE EXCEPTION 'injected performance row failure';
		END;
		$$`)
	execAdmin(t, base, `CREATE TRIGGER filing_test_fail_performance_row_trigger
		BEFORE INSERT ON filing.performance_snapshot_row
		FOR EACH ROW EXECUTE FUNCTION filing.filing_test_fail_performance_row()`)
}

func f6iRemoveRowFailure(t *testing.T, base string) {
	t.Helper()
	execAdmin(t, base,
		`DROP TRIGGER filing_test_fail_performance_row_trigger ON filing.performance_snapshot_row`)
	execAdmin(t, base, `DROP FUNCTION filing.filing_test_fail_performance_row()`)
}

func f6iSeedFirstSimplePeriod(t *testing.T, st *store.Store) {
	t.Helper()
	f6iSeedView(t, st, "reg-one", "vat", "large")
	f6iSeedObligation(t, st, "ob-one", "reg-one", "2026-12-01", "2027-01-20", "filed")
	f6iSeedFiledReturn(t, st, f6iFiledReturnSpec{
		returnRef: "ret-one", registration: "reg-one", obligation: "ob-one",
		kind: "original", state: "submitted", channel: "api",
		filedAt: time.Date(2027, 1, 15, 9, 0, 0, 0, time.UTC), filedOn: "2027-01-15",
	})
}

func f6iSeedSecondSimpleObligation(t *testing.T, st *store.Store) {
	t.Helper()
	f6iSeedView(t, st, "reg-two", "vat", "large")
	f6iSeedObligation(t, st, "ob-two", "reg-two", "2027-01-01", "2027-02-20", "filed")
	f6iSeedFiledReturn(t, st, f6iFiledReturnSpec{
		returnRef: "ret-two", registration: "reg-two", obligation: "ob-two",
		kind: "original", state: "submitted", channel: "api",
		filedAt: time.Date(2027, 2, 15, 9, 0, 0, 0, time.UTC), filedOn: "2027-02-15",
	})
}

func f6iInstallSnapshotFailure(t *testing.T, base string) {
	t.Helper()
	execAdmin(t, base, `CREATE FUNCTION filing.filing_test_fail_performance_complete()
		RETURNS trigger LANGUAGE plpgsql AS $$
		BEGIN
			IF NEW.period = '2027-Q1' AND NEW.complete AND NOT OLD.complete THEN
				RAISE EXCEPTION 'injected performance snapshot failure';
			END IF;
			RETURN NEW;
		END;
		$$`)
	execAdmin(t, base, `CREATE TRIGGER filing_test_fail_performance_complete_trigger
		BEFORE UPDATE ON filing.performance_snapshot
		FOR EACH ROW EXECUTE FUNCTION filing.filing_test_fail_performance_complete()`)
}

func f6iRemoveSnapshotFailure(t *testing.T, base string) {
	t.Helper()
	execAdmin(t, base,
		`DROP TRIGGER filing_test_fail_performance_complete_trigger ON filing.performance_snapshot`)
	execAdmin(t, base, `DROP FUNCTION filing.filing_test_fail_performance_complete()`)
}

func TestF6iReaderIgnoresIncompleteSnapshotAndTablesAreImmutable(t *testing.T) {
	t.Parallel()
	st, base := f6iOpenStore(t)
	pack := f1dReferencePack(t)
	at := time.Date(2027, time.April, 1, 2, 0, 0, 0, time.UTC)
	f6iSeedFirstSimplePeriod(t, st)
	if err := filing.NewDaily(st, pack, newDailyTestClock(at)).RunPerformanceSnapshot(t.Context()); err != nil {
		t.Fatalf("RunPerformanceSnapshot: %v", err)
	}
	completeID := f6iInsertIncompleteSnapshot(t, st, at.Add(time.Hour))
	previous, rows := f6iLoadRows(t, st)
	if !previous.Cutoff.Equal(at) {
		t.Fatalf("reader cutoff = %s, want previous complete snapshot cutoff %s", previous.Cutoff, at)
	}
	row := rows["vat|large|obligations_due"]
	if row.Numerator != 1 || row.Denominator != 1 {
		t.Fatalf("reader returned incomplete row = %+v, want complete 1/1", row)
	}
	_, found, err := filing.LoadLatestCompletePerformanceSnapshot(t.Context(), st, "2027-Q4")
	if err != nil || found {
		t.Fatalf("missing period load found=%v err=%v, want not found without error", found, err)
	}
	execAdmin(t, base, `REVOKE SELECT ON filing.performance_snapshot_row FROM civiclevy_filing_runtime`)
	if _, _, err := filing.LoadLatestCompletePerformanceSnapshot(t.Context(), st, f6iPeriod); err == nil {
		t.Fatal("reader succeeded without performance_snapshot_row SELECT")
	}
	execAdmin(t, base, `GRANT SELECT ON filing.performance_snapshot_row TO civiclevy_filing_runtime`)
	failing := f6iRowQueryFailer{Store: st}
	if _, _, err := filing.LoadLatestCompletePerformanceSnapshot(t.Context(), failing, f6iPeriod); err == nil {
		t.Fatal("reader succeeded when the row query failed")
	}
	f6iAssertImmutable(t, st, completeID)
}

func f6iInsertIncompleteSnapshot(t *testing.T, st *store.Store, at time.Time) int64 {
	t.Helper()
	var completeID int64
	if err := st.QueryRow(t.Context(),
		`SELECT id FROM performance_snapshot WHERE complete ORDER BY id DESC LIMIT 1`).
		Scan(&completeID); err != nil {
		t.Fatalf("read complete snapshot id: %v", err)
	}
	var incompleteID int64
	if err := st.QueryRow(t.Context(),
		`INSERT INTO performance_snapshot (period, cutoff, built_at, complete)
		 VALUES ('2027-Q1', $1, $1, false) RETURNING id`, at.UTC()).Scan(&incompleteID); err != nil {
		t.Fatalf("insert incomplete snapshot: %v", err)
	}
	if _, err := st.Exec(t.Context(),
		`INSERT INTO performance_snapshot_row
		 (snapshot, period, tax_type, segment, measure, numerator, denominator)
		 VALUES ($1, '2027-Q1', 'vat', 'large', 'obligations_due', 99, 99)`, incompleteID); err != nil {
		t.Fatalf("insert incomplete snapshot row: %v", err)
	}
	return completeID
}

type f6iRowQueryFailer struct {
	*store.Store
}

func (q f6iRowQueryFailer) Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error) {
	if strings.Contains(sql, "performance_snapshot_row") {
		return nil, errors.New("injected snapshot row query failure")
	}
	return q.Store.Query(ctx, sql, args...)
}

func f6iAssertImmutable(t *testing.T, st *store.Store, completeID int64) {
	t.Helper()
	statements := []struct{ name, sql string }{
		{"update complete snapshot", `UPDATE performance_snapshot SET complete = false WHERE id = $1`},
		{"delete complete snapshot", `DELETE FROM performance_snapshot WHERE id = $1`},
		{"update snapshot row", `UPDATE performance_snapshot_row SET numerator = 0 WHERE snapshot = $1`},
		{"delete snapshot row", `DELETE FROM performance_snapshot_row WHERE snapshot = $1`},
		{"insert complete snapshot row", `INSERT INTO performance_snapshot_row
			(snapshot, period, tax_type, segment, measure, numerator, denominator)
			VALUES ($1, '2027-Q1', 'vat', 'large', 'filed_on_time', 0, 1)`},
	}
	for _, tc := range statements {
		if _, err := st.Exec(t.Context(), tc.sql, completeID); err == nil {
			t.Fatalf("%s succeeded, want refusal", tc.name)
		}
	}
	if _, err := st.Exec(t.Context(),
		`UPDATE performance_snapshot SET built_at = built_at WHERE complete = true`); err == nil {
		t.Fatal("rewriting a complete snapshot built_at succeeded, want refusal")
	}
}

func TestF6iPeriodHelpersAndErrors(t *testing.T) {
	t.Parallel()
	f6iAssertPeriods(t)
	f6iAssertBounds(t)
	f6iAssertReaderErrors(t)
}

func f6iAssertPeriods(t *testing.T) {
	t.Helper()
	cases := []struct{ day, want string }{
		{"2027-01-01", "2027-Q1"}, {"2027-03-31", "2027-Q1"},
		{"2027-04-01", "2027-Q2"}, {"2027-09-30", "2027-Q3"},
		{"2027-12-31", "2027-Q4"},
	}
	for _, tc := range cases {
		got, err := filing.PerformancePeriod(tc.day)
		if err != nil || got != tc.want {
			t.Fatalf("PerformancePeriod(%s) = %q, %v; want %q", tc.day, got, err, tc.want)
		}
	}
	if _, err := filing.PerformancePeriod("not-a-day"); err == nil {
		t.Fatal("PerformancePeriod accepted an invalid day")
	}
}

func f6iAssertBounds(t *testing.T) {
	t.Helper()
	start, end, err := filing.PerformancePeriodBounds("2027-Q2")
	if err != nil || start != "2027-04-01" || end != "2027-07-01" {
		t.Fatalf("bounds 2027-Q2 = %s..%s, %v", start, end, err)
	}
	for _, bad := range []string{"2027Q1", "2027-Q5", "2027-Q0", "abcd-Q1", "2027-Qx"} {
		if _, _, err := filing.PerformancePeriodBounds(bad); err == nil {
			t.Fatalf("PerformancePeriodBounds accepted %q", bad)
		}
	}
}

func f6iAssertReaderErrors(t *testing.T) {
	t.Helper()
	var nilDaily *filing.Daily
	if err := nilDaily.RunPerformanceSnapshot(t.Context()); err == nil ||
		!strings.Contains(err.Error(), "store unavailable") {
		t.Fatalf("nil daily error = %v, want store unavailable", err)
	}
	pack := f1dReferencePack(t)
	c := newDailyTestClock(time.Date(2027, 4, 1, 2, 0, 0, 0, time.UTC))
	st, base := f6iOpenStore(t)
	if err := filing.NewDaily(st, nil, nil).RunPerformanceSnapshot(t.Context()); err == nil {
		t.Fatal("daily without pack succeeded")
	}
	badPack := f1dReferencePack(t)
	badPack.Timezone = "Not/AZone"
	if err := filing.NewDaily(st, badPack, c).RunPerformanceSnapshot(t.Context()); err == nil {
		t.Fatal("daily with invalid pack zone succeeded")
	}
	if _, found, err := filing.LoadLatestCompletePerformanceSnapshot(t.Context(), st, "2027-Q1"); err != nil || found {
		t.Fatalf("empty snapshot load found=%v err=%v, want not found", found, err)
	}
	if _, _, err := filing.LoadLatestCompletePerformanceSnapshot(t.Context(), nil, "2027-Q1"); err == nil {
		t.Fatal("reader without queryer succeeded")
	}
	if _, _, err := filing.LoadLatestCompletePerformanceSnapshot(t.Context(), st, "2027-Q5"); err == nil {
		t.Fatal("reader accepted invalid period")
	}
	execAdmin(t, base, `REVOKE SELECT ON filing.performance_snapshot FROM civiclevy_filing_runtime`)
	if _, _, err := filing.LoadLatestCompletePerformanceSnapshot(t.Context(), st, "2027-Q1"); err == nil {
		t.Fatal("reader succeeded without performance_snapshot SELECT")
	}
	execAdmin(t, base, `GRANT SELECT ON filing.performance_snapshot TO civiclevy_filing_runtime`)
	if _, err := st.Exec(t.Context(),
		`INSERT INTO obligation
		 (reference, registration_reference, return_type, period_start, period_end,
		  opens_on, statutory_due_date, effective_due_date, extended_due_date,
		  state, filed_return, revision)
		 VALUES ('ob-bad-date', 'reg-bad-date', 'vat_monthly', '2027-01-01',
		         '2027-02-01', '2027-01-01', '2027-01-20', '2027-01-bad', '', 'open', '', 1)`); err != nil {
		t.Fatalf("seed obligation with invalid due date: %v", err)
	}
	if err := filing.NewDaily(st, pack, c).RunPerformanceSnapshot(t.Context()); err == nil {
		t.Fatal("RunPerformanceSnapshot accepted an invalid due date")
	}
	execAdmin(t, base, `REVOKE SELECT ON filing.obligation FROM civiclevy_filing_runtime`)
	if err := filing.NewDaily(st, pack, c).RunPerformanceSnapshot(t.Context()); err == nil {
		t.Fatal("RunPerformanceSnapshot succeeded without obligation SELECT")
	}
}
