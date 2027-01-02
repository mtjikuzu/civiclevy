package filing_test

import (
	"context"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/clock"
	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/filing"
	"github.com/mtjikuzu/civiclevy/internal/jobs"
	"github.com/mtjikuzu/civiclevy/internal/store"
)

type dailyTestClock struct {
	mu  sync.Mutex
	now time.Time
}

func newDailyTestClock(at time.Time) *dailyTestClock {
	return &dailyTestClock{now: at.UTC()}
}

func (c *dailyTestClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.now
}

func (c *dailyTestClock) Set(at time.Time) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.now = at.UTC()
}

func seedDailyRegistrations(t *testing.T, horizonMonths int, refs ...string) (*store.Store, *countrypack.Pack, string) {
	t.Helper()
	pack := f1dReferencePack(t)
	pack.Filing.ObligationHorizonMonths = horizonMonths
	responses := make(map[string]snapshotResponse, len(refs))
	for _, ref := range refs {
		responses[ref] = snapshotResponse{snapshot: monthlySnapshot(ref)}
	}
	reader := &fakeSnapshotReader{responses: responses}
	base, st := openFilingTestStoreWithURL(t)
	c := clock.NewFixedClock(inboxInstant)
	projector := filing.NewViewProjector(reader, c, pack)
	inbox := filing.NewInbox(st, c, filing.WithInboxApply(projector.Apply))
	receiver := filing.NewViewReceiver(inbox)
	for _, ref := range refs {
		if err := receiver.Receive(t.Context(), filing.Destination,
			viewStartEvent(t, "evt-start-"+ref, ref)); err != nil {
			t.Fatalf("seed registration %s: %v", ref, err)
		}
	}
	return st, pack, base
}

func TestF2aHorizonAddsOneObligationWhenMonthPasses(t *testing.T) {
	t.Parallel()
	st, pack, _ := seedDailyRegistrations(t, 13, "typereg-1")
	before := readRegistrationObligationFootprint(t, st, "typereg-1")
	beforeCounts := readDailyFootprint(t, st)

	c := newDailyTestClock(time.Date(2027, time.January, 15, 2, 0, 0, 0, time.UTC))
	daily := filing.NewDaily(st, pack, c)
	if err := daily.RunHorizon(t.Context()); err != nil {
		t.Fatalf("RunHorizon: %v", err)
	}

	if got := readRegistrationObligationFootprint(t, st, "typereg-1"); !strings.HasPrefix(got, before+",") {
		t.Fatalf("horizon changed existing obligations:\nbefore=%s\nafter=%s", before, got)
	}
	after := readDailyFootprint(t, st)
	if after.Obligations != 14 || after.History != 14 || after.Events != 14 {
		t.Fatalf("after horizon = %+v, want 14 obligations, history rows and events", after)
	}
	var periodStart, periodEnd, opensOn, state string
	var revision int
	if err := st.QueryRow(t.Context(),
		`SELECT period_start, period_end, opens_on, state, revision
		 FROM obligation WHERE registration_reference = 'typereg-1'
		 ORDER BY period_start DESC LIMIT 1`).
		Scan(&periodStart, &periodEnd, &opensOn, &state, &revision); err != nil {
		t.Fatalf("read new horizon obligation: %v", err)
	}
	if periodStart != "2028-01-01" || periodEnd != "2028-02-01" ||
		opensOn != "2028-02-01" || state != filing.ObligationScheduled || revision != 1 {
		t.Fatalf("new obligation = %s..%s opens %s %s rev %d",
			periodStart, periodEnd, opensOn, state, revision)
	}

	if err := daily.RunHorizon(t.Context()); err != nil {
		t.Fatalf("repeat RunHorizon: %v", err)
	}
	if got := readDailyFootprint(t, st); got != after ||
		!strings.HasPrefix(readRegistrationObligationFootprint(t, st, "typereg-1"), before+",") {
		t.Fatalf("repeat horizon changed state: got=%+v want=%+v", got, after)
	}
	c.Set(time.Date(2027, time.January, 16, 2, 0, 0, 0, time.UTC))
	if err := daily.RunHorizon(t.Context()); err != nil {
		t.Fatalf("next-day RunHorizon: %v", err)
	}
	if got := readDailyFootprint(t, st); got != after {
		t.Fatalf("next-day horizon before month passes changed state: got=%+v want=%+v", got, after)
	}
	if beforeCounts.Obligations != 13 {
		t.Fatalf("seed obligations = %d, want 13", beforeCounts.Obligations)
	}
}

func TestF2aOpenUsesTheStatutoryLocalDayWindow(t *testing.T) {
	t.Parallel()
	st, pack, _ := seedDailyRegistrations(t, 12, "typereg-1")
	pack.Timezone = "Etc/GMT-2"
	c := newDailyTestClock(time.Date(2026, time.December, 31, 21, 0, 0, 0, time.UTC))
	daily := filing.NewDaily(st, pack, c)

	if err := daily.RunOpen(t.Context()); err != nil {
		t.Fatalf("RunOpen before local opening day: %v", err)
	}
	before := readDailyFootprint(t, st)
	if got := readObligationStates(t, st); got != strings.TrimSuffix(strings.Repeat("scheduled,", 12), ",") {
		t.Fatalf("states before opening = %s, want all scheduled", got)
	}

	c.Set(time.Date(2026, time.December, 31, 22, 30, 0, 0, time.UTC))
	if err := daily.RunOpen(t.Context()); err != nil {
		t.Fatalf("RunOpen on local opening day: %v", err)
	}
	after := readDailyFootprint(t, st)
	if after.Obligations != before.Obligations || after.Events != before.Events ||
		after.History != before.History+1 {
		t.Fatalf("after open footprint = %+v, before = %+v, want one more history row and nothing else", after, before)
	}
	assertOpenedObligation(t, st)

	c.Set(time.Date(2027, time.January, 1, 21, 59, 0, 0, time.UTC))
	if err := daily.RunOpen(t.Context()); err != nil {
		t.Fatalf("Repeat RunOpen same local day: %v", err)
	}
	if got := readDailyFootprint(t, st); got != after {
		t.Fatalf("Repeat RunOpen same local day changed state: got=%+v want=%+v", got, after)
	}
	c.Set(time.Date(2027, time.January, 1, 22, 1, 0, 0, time.UTC))
	if err := daily.RunOpen(t.Context()); err != nil {
		t.Fatalf("RunOpen next local day: %v", err)
	}
	if got := readDailyFootprint(t, st); got != after {
		t.Fatalf("RunOpen next local day opened an early period: got=%+v want=%+v", got, after)
	}
}

func assertOpenedObligation(t *testing.T, st *store.Store) {
	t.Helper()
	var state, cause, actor, sourceEvent string
	var revision, historyRows int
	if err := st.QueryRow(t.Context(),
		`SELECT o.state, o.revision,
		        (SELECT count(*) FROM obligation_history h WHERE h.obligation = o.reference)
		 FROM obligation o WHERE o.period_start = '2026-12-15'`).
		Scan(&state, &revision, &historyRows); err != nil {
		t.Fatalf("read opened obligation: %v", err)
	}
	if state != filing.ObligationOpen || revision != 2 || historyRows != 2 {
		t.Fatalf("opened obligation = %s rev %d history %d, want open rev 2 with 2 rows",
			state, revision, historyRows)
	}
	if err := st.QueryRow(t.Context(),
		`SELECT cause, actor, source_event FROM obligation_history h
		 JOIN obligation o ON o.reference = h.obligation
		 WHERE o.period_start = '2026-12-15' AND h.sequence = 2`).
		Scan(&cause, &actor, &sourceEvent); err != nil {
		t.Fatalf("read open history transition: %v", err)
	}
	if cause != "opened" || actor != "filing_scheduler" || sourceEvent != "" {
		t.Fatalf("open history transition = %s/%s/%q", cause, actor, sourceEvent)
	}
}

func TestF2aRunResumesAfterStoppingHalfwayThroughRegistrations(t *testing.T) {
	t.Parallel()
	st, pack, base := seedDailyRegistrations(t, 12, "typereg-1", "typereg-2", "typereg-3", "typereg-4")
	beforeFootprints := make(map[string]string)
	for _, ref := range readRegistrationRefs(t, st) {
		beforeFootprints[ref] = readRegistrationObligationFootprint(t, st, ref)
	}
	installHorizonFailure(t, base)
	c := newDailyTestClock(time.Date(2027, time.January, 15, 2, 0, 0, 0, time.UTC))
	daily := filing.NewDaily(st, pack, c)
	if err := daily.RunHorizon(t.Context()); err == nil {
		t.Fatal("RunHorizon succeeded despite injected failure")
	}
	assertHalfProcessed(t, st, beforeFootprints)
	removeHorizonFailure(t, base)

	if err := daily.RunHorizon(t.Context()); err != nil {
		t.Fatalf("resume RunHorizon: %v", err)
	}
	for _, ref := range readRegistrationRefs(t, st) {
		assertRegistrationProcessedOnce(t, st, ref, beforeFootprints[ref])
	}
	var progress int64
	var completed bool
	if err := st.QueryRow(t.Context(),
		`SELECT progress, completed_at IS NOT NULL FROM job_run
		 WHERE job = $1 AND scope = 'all'`, filing.JobHorizon).
		Scan(&progress, &completed); err != nil {
		t.Fatalf("read horizon job run: %v", err)
	}
	if progress != 4 || !completed {
		t.Fatalf("horizon job run progress=%d completed=%v, want 4 and completed", progress, completed)
	}
}

func readRegistrationRefs(t *testing.T, st *store.Store) []string {
	t.Helper()
	rows, err := st.Query(t.Context(),
		`SELECT registration_reference FROM registration_view ORDER BY registration_reference`)
	if err != nil {
		t.Fatalf("list registration views: %v", err)
	}
	defer rows.Close()
	var refs []string
	for rows.Next() {
		var ref string
		if err := rows.Scan(&ref); err != nil {
			t.Fatalf("scan registration view reference: %v", err)
		}
		refs = append(refs, ref)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("iterate registration views: %v", err)
	}
	return refs
}

func readRegistrationObligationFootprint(t *testing.T, st *store.Store, ref string) string {
	t.Helper()
	var footprint string
	if err := st.QueryRow(t.Context(),
		`SELECT COALESCE(string_agg(concat_ws(':', reference, period_start, period_end,
		            opens_on, statutory_due_date, effective_due_date, state, revision), ','
		            ORDER BY period_start), '')
		 FROM obligation WHERE registration_reference = $1`, ref).Scan(&footprint); err != nil {
		t.Fatalf("read obligation footprint for %s: %v", ref, err)
	}
	return footprint
}

func installHorizonFailure(t *testing.T, baseURL string) {
	t.Helper()
	conn, err := pgx.Connect(t.Context(), baseURL)
	if err != nil {
		t.Fatalf("connect admin for failure trigger: %v", err)
	}
	t.Cleanup(func() { _ = conn.Close(context.Background()) })
	_, err = conn.Exec(t.Context(),
		`CREATE FUNCTION filing.filing_test_fail_horizon() RETURNS trigger LANGUAGE plpgsql AS $$
		 BEGIN
		     IF NEW.registration_reference = 'typereg-3' THEN
		         RAISE EXCEPTION 'injected horizon failure';
		     END IF;
		     RETURN NEW;
		 END
		 $$`)
	if err != nil {
		t.Fatalf("create failure function: %v", err)
	}
	if _, err := conn.Exec(t.Context(),
		`CREATE TRIGGER filing_test_fail_horizon_trigger
		 BEFORE INSERT ON filing.obligation FOR EACH ROW EXECUTE FUNCTION filing.filing_test_fail_horizon()`); err != nil {
		t.Fatalf("create failure trigger: %v", err)
	}
}

func removeHorizonFailure(t *testing.T, baseURL string) {
	t.Helper()
	conn, err := pgx.Connect(t.Context(), baseURL)
	if err != nil {
		t.Fatalf("connect admin to drop failure trigger: %v", err)
	}
	defer func() { _ = conn.Close(context.Background()) }()
	if _, err := conn.Exec(t.Context(),
		`DROP TRIGGER filing_test_fail_horizon_trigger ON filing.obligation`); err != nil {
		t.Fatalf("drop failure trigger: %v", err)
	}
	if _, err := conn.Exec(t.Context(),
		`DROP FUNCTION filing.filing_test_fail_horizon()`); err != nil {
		t.Fatalf("drop failure function: %v", err)
	}
}

func assertHalfProcessed(t *testing.T, st *store.Store, before map[string]string) {
	t.Helper()
	for _, ref := range readRegistrationRefs(t, st) {
		var count int
		if err := st.QueryRow(t.Context(),
			`SELECT count(*) FROM obligation WHERE registration_reference = $1`, ref).Scan(&count); err != nil {
			t.Fatalf("count obligations for %s: %v", ref, err)
		}
		want := 12
		if ref == "typereg-1" || ref == "typereg-2" {
			want = 13
		}
		if count != want {
			t.Fatalf("%s obligations after crash = %d, want %d", ref, count, want)
		}
		if !strings.HasPrefix(readRegistrationObligationFootprint(t, st, ref), before[ref]) {
			t.Fatalf("%s existing obligations changed after crash", ref)
		}
	}
	var progress int64
	if err := st.QueryRow(t.Context(),
		`SELECT progress FROM job_run WHERE job = $1`, filing.JobHorizon).Scan(&progress); err != nil {
		t.Fatalf("read crash progress: %v", err)
	}
	if progress != 2 {
		t.Fatalf("progress after crash = %d, want 2", progress)
	}
}

func assertRegistrationProcessedOnce(t *testing.T, st *store.Store, ref, before string) {
	t.Helper()
	footprint := readRegistrationObligationFootprint(t, st, ref)
	if !strings.HasPrefix(footprint, before+",") {
		t.Fatalf("%s existing obligations changed on resume:\nbefore=%s\nafter=%s", ref, before, footprint)
	}
	var obligations, history, events int
	if err := st.QueryRow(t.Context(),
		`SELECT (SELECT count(*) FROM obligation WHERE registration_reference = $1),
		        (SELECT count(*) FROM obligation_history h JOIN obligation o ON o.reference = h.obligation
		         WHERE o.registration_reference = $1 AND h.cause = 'derived'),
		        (SELECT count(*) FROM outbox WHERE subject = $1 AND event_type = $2)`,
		ref, filing.EventType(filing.ActionObligationCreated)).
		Scan(&obligations, &history, &events); err != nil {
		t.Fatalf("count processed rows for %s: %v", ref, err)
	}
	if obligations != 13 || history != 13 || events != 13 {
		t.Fatalf("%s after resume obligations=%d history=%d events=%d, want 13 each",
			ref, obligations, history, events)
	}
}

type dailyFootprint struct {
	Obligations int
	History     int
	Events      int
}

func readDailyFootprint(t *testing.T, st *store.Store) dailyFootprint {
	t.Helper()
	var out dailyFootprint
	if err := st.QueryRow(t.Context(),
		`SELECT (SELECT count(*) FROM obligation),
		        (SELECT count(*) FROM obligation_history),
		        (SELECT count(*) FROM outbox WHERE event_type = $1)`,
		filing.EventType(filing.ActionObligationCreated)).
		Scan(&out.Obligations, &out.History, &out.Events); err != nil {
		t.Fatalf("read daily footprint: %v", err)
	}
	return out
}

func readObligationStates(t *testing.T, st *store.Store) string {
	t.Helper()
	var states string
	if err := st.QueryRow(t.Context(),
		`SELECT COALESCE(string_agg(state, ',' ORDER BY period_start), '') FROM obligation`).
		Scan(&states); err != nil {
		t.Fatalf("read obligation states: %v", err)
	}
	return states
}

func TestF2aRunScheduledDailyRunsHorizonThenOpenOncePerDay(t *testing.T) {
	t.Parallel()
	st, pack, _ := seedDailyRegistrations(t, 12, "typereg-1")
	c := newDailyTestClock(time.Date(2027, time.January, 15, 2, 0, 0, 0, time.UTC))
	daily := filing.NewDaily(st, pack, c)
	if err := daily.RunScheduledDaily(t.Context(), "daily-1"); err != nil {
		t.Fatalf("RunScheduledDaily: %v", err)
	}
	after := readDailyFootprint(t, st)
	if after.Obligations != 13 || after.History != 14 || after.Events != 13 {
		t.Fatalf("combined daily footprint = %+v, want 13 obligations, 14 history rows and 13 events", after)
	}
	if got := readObligationStates(t, st); !strings.HasPrefix(got, "open,") {
		t.Fatalf("obligation states = %s, want first period open", got)
	}
	if err := daily.RunScheduledDaily(t.Context(), "daily-2"); err != nil {
		t.Fatalf("repeat RunScheduledDaily: %v", err)
	}
	if got := readDailyFootprint(t, st); got != after {
		t.Fatalf("repeat combined daily changed state: got=%+v want=%+v", got, after)
	}
}

func TestF2aDailyPropagatesClaimReconcileAndQueryErrors(t *testing.T) {
	t.Parallel()
	st, pack, base := seedDailyRegistrations(t, 12, "typereg-1")
	c := newDailyTestClock(time.Date(2027, time.January, 15, 2, 0, 0, 0, time.UTC))
	daily := filing.NewDaily(st, pack, c)

	execAdmin(t, base, `REVOKE SELECT ON filing.registration_view FROM civiclevy_filing_runtime`)
	if err := daily.RunHorizon(t.Context()); err == nil {
		t.Fatal("RunHorizon succeeded without registration_view read access")
	}
	execAdmin(t, base, `GRANT SELECT ON filing.registration_view TO civiclevy_filing_runtime`)

	execAdmin(t, base, `REVOKE SELECT ON filing.obligation FROM civiclevy_filing_runtime`)
	if err := daily.RunOpen(t.Context()); err == nil {
		t.Fatal("RunOpen succeeded without obligation read access")
	}
	execAdmin(t, base, `GRANT SELECT ON filing.obligation TO civiclevy_filing_runtime`)

	c.Set(time.Date(2027, time.January, 16, 2, 0, 0, 0, time.UTC))
	pack.Filing.ObligationHorizonMonths = 0
	if err := daily.RunHorizon(t.Context()); err == nil {
		t.Fatal("RunHorizon succeeded with an invalid horizon")
	}
	pack.Filing.ObligationHorizonMonths = 12
	st.Close()
	if err := daily.RunHorizon(t.Context()); err == nil {
		t.Fatal("RunHorizon succeeded on a closed store")
	}
}

func execAdmin(t *testing.T, baseURL, statement string) {
	t.Helper()
	conn, err := pgx.Connect(t.Context(), baseURL)
	if err != nil {
		t.Fatalf("connect admin: %v", err)
	}
	defer func() { _ = conn.Close(context.Background()) }()
	if _, err := conn.Exec(t.Context(), statement); err != nil {
		t.Fatalf("admin statement %q: %v", statement, err)
	}
}

func TestF2aDailyRejectsMissingDependenciesAndInvalidPack(t *testing.T) {
	t.Parallel()
	var nilDaily *filing.Daily
	if err := nilDaily.RunScheduledDaily(t.Context(), ""); err == nil || !strings.Contains(err.Error(), "store unavailable") {
		t.Fatalf("nil daily error = %v, want store unavailable", err)
	}
	if err := nilDaily.RunHorizon(t.Context()); err == nil {
		t.Fatal("nil daily RunHorizon succeeded")
	}
	if err := nilDaily.RunOpen(t.Context()); err == nil {
		t.Fatal("nil daily RunOpen succeeded")
	}
	if err := filing.NewDaily(nil, f1dReferencePack(t), nil).RunScheduledDaily(t.Context(), ""); err == nil {
		t.Fatal("daily without store succeeded")
	}
	st, _, _ := seedDailyRegistrations(t, 12)
	if err := filing.NewDaily(st, nil, nil).RunScheduledDaily(t.Context(), ""); err == nil {
		t.Fatal("daily without pack succeeded")
	}
	badPack := f1dReferencePack(t)
	badPack.Timezone = "Not/AZone"
	if err := filing.NewDaily(st, badPack, newDailyTestClock(inboxInstant)).RunScheduledDaily(t.Context(), ""); err == nil {
		t.Fatal("daily with invalid pack zone succeeded")
	}
}

func TestStartupResumesOpenAfterCrashInsideLease(t *testing.T) {
	t.Parallel()
	st, pack, _ := seedDailyRegistrations(t, 12, "typereg-1")
	at := time.Date(2027, time.January, 15, 2, 0, 0, 0, time.UTC)
	c := newDailyTestClock(at)
	window, _, err := pack.LocalDayBounds("2027-01-15")
	if err != nil {
		t.Fatal(err)
	}
	key := jobs.Key{Job: filing.JobOpen, Scope: "all", Window: window}
	lease, err := jobs.Claim(t.Context(), st, c, key, at)
	if err != nil || lease == nil {
		t.Fatalf("claim = %v, %v", lease, err)
	}
	// The first process never committed its opening transaction or released
	// its lease. Restart while it is still live and let the clock cross expiry.
	c.Set(at.Add(59 * time.Second))
	timer := time.AfterFunc(100*time.Millisecond, func() { c.Set(at.Add(time.Minute)) })
	defer timer.Stop()
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	if err := filing.NewDaily(st, pack, c).RunScheduledDaily(ctx, "startup-catch-up"); err != nil {
		t.Fatal(err)
	}
	assertOpenedObligation(t, st)
	var token int
	var cutoff time.Time
	err = st.QueryRow(ctx, `SELECT token, cutoff FROM core.job_run WHERE job=$1 AND completed_at IS NOT NULL`, key.Job).Scan(&token, &cutoff)
	if err != nil || token != 2 || !cutoff.Equal(at) {
		t.Fatalf("resumed token=%d cutoff=%v error=%v", token, cutoff, err)
	}
}
