package e2e

import (
	"net/http"
	"testing"
	"time"

	"github.com/mtjikuzu/civiclevy/internal/countrypack"
)

// filingClock moves an app's shared mutableClock through the pack's statutory
// time zone and runs the daily work through the production route.
type filingClock struct {
	t     *testing.T
	a     *app
	clock *mutableClock
	pack  *countrypack.Pack
}

func newFilingClock(t *testing.T, a *app) *filingClock {
	t.Helper()
	if a == nil || a.clock == nil || a.pack == nil {
		t.Fatal("filingClock requires a started app with a clock and pack")
	}
	return &filingClock{t: t, a: a, clock: a.clock, pack: a.pack}
}

// atLocal sets the shared clock to the given wall-clock time on day in the
// pack time zone. The day is checked against the pack's own LocalDay helper so
// a time that does not exist in the zone fails loudly.
func (c *filingClock) atLocal(day, wallClock string) time.Time {
	c.t.Helper()
	location, err := time.LoadLocation(c.pack.Timezone)
	if err != nil {
		c.t.Fatalf("load pack timezone %q: %v", c.pack.Timezone, err)
	}
	instant, err := time.ParseInLocation(time.DateOnly+" "+time.TimeOnly, day+" "+wallClock, location)
	if err != nil {
		c.t.Fatalf("parse local time %s %s in %s: %v", day, wallClock, c.pack.Timezone, err)
	}
	localDay, err := c.pack.LocalDay(instant)
	if err != nil || localDay != day {
		c.t.Fatalf("local time %s %s in %s resolves to day %q (err=%v), want %s",
			day, wallClock, c.pack.Timezone, localDay, err, day)
	}
	instant = instant.UTC()
	c.clock.Set(instant)
	return instant
}

// toDay sets 02:00 local on day and runs the production daily work once.
func (c *filingClock) toDay(day string) journeyDueWork {
	c.t.Helper()
	c.atLocal(day, "02:00:00")
	result := c.runDailyWork()
	if result.Date != day {
		c.t.Fatalf("daily work at 02:00 local on %s answered date %q", day, result.Date)
	}
	return result
}

// assertRunIsQuiet runs the production daily work again and fails when the
// comparable Filing snapshot changes.
func (c *filingClock) assertRunIsQuiet() {
	c.t.Helper()
	before := filingSnapshot(c.t, c.a)
	result := c.runDailyWork()
	after := filingSnapshot(c.t, c.a)
	if before != after {
		c.t.Fatalf("daily work on %s changed Filing state: before=%+v after=%+v", result.Date, before, after)
	}
}

func (c *filingClock) runDailyWork() journeyDueWork {
	c.t.Helper()
	resp := journeyCall(c.t, c.a, "daily work", http.MethodPost, "/api/v1/due-work", testTokenService, "{}")
	journeyStatus(c.t, "daily work", resp, http.StatusOK)
	var result journeyDueWork
	journeyDecode(c.t, "daily work", resp, &result)
	return result
}

// filingSnapshotState is one comparable view of Filing's observable state on
// the current app: what its own routes expose plus the few SQL counts on
// existing Filing tables and neighbours.
type filingSnapshotState struct {
	Routes          string
	InboxEvents     string
	OutboxEvents    string
	Deliveries      string
	DeadLetters     int64
	NoticesByFamily string
	HistoryRows     int64
	Receipts        int64
	Accounting      string
}

// filingSnapshot reads Filing's state through its routes first and then the
// existing tables no Filing route exposes yet. A refused command must leave
// this value unchanged.
func filingSnapshot(t *testing.T, a *app) filingSnapshotState {
	t.Helper()
	return filingSnapshotState{
		Routes: filingRouteSnapshot(t, a),
		InboxEvents: readJSONString(t, a.filingStore,
			`SELECT COALESCE(string_agg(type || '=' || total, ',' ORDER BY type), '')
			 FROM (SELECT type, count(*)::text AS total FROM filing.inbox_event GROUP BY type) s`),
		OutboxEvents: readJSONString(t, a.filingStore,
			`SELECT COALESCE(string_agg(event_type || '=' || total, ',' ORDER BY event_type), '')
			 FROM (SELECT event_type, count(*)::text AS total FROM filing.outbox GROUP BY event_type) s`),
		Deliveries: readJSONString(t, a.filingStore,
			`SELECT COALESCE(string_agg(destination || '/' || state || '=' || total, ',' ORDER BY destination, state), '')
			 FROM (SELECT destination, state, count(*)::text AS total
			       FROM filing.event_delivery GROUP BY destination, state) s`),
		DeadLetters: readJSONCount(t, a.filingStore, `SELECT count(*) FROM filing.event_dead_letter`),
		NoticesByFamily: readJSONString(t, a.store,
			`SELECT COALESCE(string_agg(family || '=' || total, ',' ORDER BY family), '')
			 FROM (SELECT family, count(*)::text AS total FROM owner_notice GROUP BY family) s`),
		HistoryRows: readJSONCount(t, a.store, `SELECT count(*) FROM history_record`),
		Receipts:    readJSONCount(t, a.filingStore, `SELECT count(*) FROM filing.filing_receipt`),
		Accounting:  filingAccountingSnapshot(t, a),
	}
}

// filingRouteSnapshot is the extension point for Filing's stateful read routes.
// On main the only Filing route is GET /api/v1/return-definitions, whose
// response is read here. When the obligations, returns, versions, standing
// version and handoffs routes land, read them through those routes here and
// append a stable comparable summary; never query their tables directly.
func filingRouteSnapshot(t *testing.T, a *app) string {
	t.Helper()
	resp := journeyCall(t, a, "filing snapshot return definitions", http.MethodGet,
		"/api/v1/return-definitions", testTokenApplicant1, "")
	journeyStatus(t, "filing snapshot return definitions", resp, http.StatusOK)
	return snapshotBody(resp)
}

const filingPostCount = `SELECT count(*) FROM accounting.ledger_entry WHERE kind='assessment'`

func assertFilingAssessmentEntry(t *testing.T, a *app, ref string, version int, minor int64) {
	t.Helper()
	var matches bool
	err := a.accountingStore.QueryRow(t.Context(), `SELECT count(*)=1 AND bool_and(
		e.kind='assessment' AND e.currency=$2 AND a.version_no=$3 AND a.amount_minor=$4)
		FROM accounting.ledger_entry e
		JOIN accounting.assessment a ON a.entry_id=coalesce(e.reverses_entry_id,e.id)
		WHERE a.return_reference=$1`, ref, a.pack.Currency, version, minor).Scan(&matches)
	if err != nil || !matches {
		t.Fatalf("want one assessment for %s version %d with %d minor units: %v", ref, version, minor, err)
	}
}

// filingAccountingSnapshot counts the real and simulated journals'
// rows by kind so a refused step is shown to leave the journal unchanged.
func filingAccountingSnapshot(t *testing.T, a *app) string {
	t.Helper()
	if a == nil || a.accountingStore == nil {
		return ""
	}
	return readJSONString(t, a.accountingStore,
		`SELECT COALESCE(string_agg(kind || '=' || total, ',' ORDER BY kind), '')
		 FROM (SELECT kind, count(*)::text AS total FROM (
		     SELECT kind FROM accounting.journal UNION ALL SELECT kind FROM accounting.ledger_entry
		 ) entries GROUP BY kind) s`)
}

// restartSettings is the configuration carried across a restart. Options
// override only the fields they name; the rest keep the stopped app's values.
type restartSettings struct {
	packAdjust  func(*countrypack.Pack)
	delivery    deliveryMode
	environment map[string]string
}

// restartOption changes one part of the restarted app's configuration.
type restartOption func(*restartSettings)

// withRestartPack applies adjust to a freshly loaded default pack on restart,
// as startAppWithPack does. Without it the stopped app's pack adjustment is
// reapplied.
func withRestartPack(adjust func(*countrypack.Pack)) restartOption {
	return func(settings *restartSettings) {
		settings.packAdjust = adjust
	}
}

// withRestartDelivery changes how event delivery runs after restart.
func withRestartDelivery(mode deliveryMode) restartOption {
	return func(settings *restartSettings) {
		settings.delivery = mode
	}
}

// restartApp stops old and starts a fresh production build on the same test
// database, preserving the clock instant reached so far. It follows the pattern
// of TestR14bRestartTearsDownRebuildsAndPreservesState.
func restartApp(t *testing.T, old *app, opts ...restartOption) *app {
	t.Helper()
	settings := restartSettings{
		packAdjust:  old.packAdjust,
		delivery:    old.delivery,
		environment: old.environment,
	}
	for _, opt := range opts {
		opt(&settings)
	}
	old.stopForRestart(t)
	if err := old.store.Ready(t.Context()); err == nil {
		t.Fatal("stopped application store is still ready")
	}
	return startAppWithClock(t, old.dbURL, settings.packAdjust, settings.delivery,
		settings.environment, newMutableClock(old.clock.Now()))
}

// TestHarnessFilingClockConvertsThroughPackZoneAndRunsDailyWork proves local
// times convert through the pack zone, toDay runs the daily work once, and a
// second run on the same day leaves the Filing snapshot unchanged.
func TestHarnessFilingClockConvertsThroughPackZoneAndRunsDailyWork(t *testing.T) {
	t.Parallel()
	a := startAppWithPack(t, newTestDatabase(t, "filingclock").url, func(pack *countrypack.Pack) {
		pack.Timezone = "Etc/GMT-2"
	})
	c := newFilingClock(t, a)

	late := c.atLocal("2027-01-20", "23:59:58")
	if want := time.Date(2027, 1, 20, 21, 59, 58, 0, time.UTC); !late.Equal(want) {
		t.Fatalf("atLocal due date 23:59:58 = %s, want %s", late.Format(time.RFC3339), want.Format(time.RFC3339))
	}
	if got := a.clock.Now(); !got.Equal(late) {
		t.Fatalf("clock after atLocal = %s, want %s", got.Format(time.RFC3339), late.Format(time.RFC3339))
	}
	const nextDay = "2027-01-21"
	early := c.atLocal(nextDay, "00:00:01")
	if want := time.Date(2027, 1, 20, 22, 0, 1, 0, time.UTC); !early.Equal(want) {
		t.Fatalf("atLocal next local day 00:00:01 = %s, want %s", early.Format(time.RFC3339), want.Format(time.RFC3339))
	}

	due := c.toDay(nextDay)
	if want := time.Date(2027, 1, 21, 0, 0, 0, 0, time.UTC); !a.clock.Now().Equal(want) {
		t.Fatalf("clock after toDay = %s, want 02:00 local = %s",
			a.clock.Now().Format(time.RFC3339), want.Format(time.RFC3339))
	}
	if due.Date != nextDay {
		t.Fatalf("toDay daily work date = %q, want %s", due.Date, nextDay)
	}
	c.assertRunIsQuiet()
}

// TestHarnessFilingSnapshotReadsRoutesAndNeighbourCounts proves the snapshot
// combines Filing's existing route with Filing and neighbour table counts, and
// that a refused command leaves it unchanged.
func TestHarnessFilingSnapshotReadsRoutesAndNeighbourCounts(t *testing.T) {
	t.Parallel()
	a := startAppWithSteppedDelivery(t, newTestDatabase(t, "filingsnapshot").url)
	before := filingSnapshot(t, a)
	if before.Routes == "" || before.InboxEvents != "" || before.NoticesByFamily != "" ||
		before.HistoryRows != 3 || before.OutboxEvents != "" || before.Deliveries != "" ||
		before.DeadLetters != 0 || before.Accounting != "" {
		t.Fatalf("initial snapshot = %+v, want only route definitions and import history", before)
	}

	if states := readJSONString(t, a.store, `SELECT string_agg(next_state, ',' ORDER BY id)
		FROM history_record WHERE target_kind='accounting_job' AND action='job_state'`); states != "claimed,running,finished" {
		t.Fatalf("startup import history = %q", states)
	}

	registerTaxpayerWithVAT(t, a, registrationSetup{})
	a.dispatchPass(t)
	after := filingSnapshot(t, a)
	if after.Routes != before.Routes {
		t.Fatalf("return definitions route changed: before=%s after=%s", before.Routes, after.Routes)
	}
	if after.InboxEvents == "" || after.InboxEvents == before.InboxEvents {
		t.Fatalf("Filing inbox events after delivery = %q, want new events", after.InboxEvents)
	}
	if after.NoticesByFamily == "" || after.HistoryRows <= before.HistoryRows {
		t.Fatalf("neighbour counts after registration = notices %q history %d, want notices and more history",
			after.NoticesByFamily, after.HistoryRows)
	}
	if after.Accounting != "" {
		t.Fatalf("Accounting journal snapshot = %q, want empty before any handoff", after.Accounting)
	}

	refused := journeyCall(t, a, "refused malformed draft", http.MethodPost, "/api/v1/parties/drafts",
		testTokenApplicant1, "{")
	journeyStatus(t, "refused malformed draft", refused, http.StatusBadRequest)
	if got := filingSnapshot(t, a); got != after {
		t.Fatalf("refusal changed Filing snapshot: got=%+v want=%+v", got, after)
	}
	a.finishDelivery(t)
}

// TestHarnessRestartPreservesStateClockAndChangesPack proves a restart on the
// same database keeps stored state and the current clock instant, while an
// optional pack adjustment reaches the restarted app.
func TestHarnessRestartPreservesStateClockAndChangesPack(t *testing.T) {
	t.Parallel()
	db := newTestDatabase(t, "filingrestart")
	a := startApp(t, db.url)
	body, err := draftBody("organisation", "full", validOrganisationProfile())
	if err != nil {
		t.Fatalf("encode draft: %v", err)
	}
	created := journeyCall(t, a, "create draft", http.MethodPost, "/api/v1/parties/drafts",
		testTokenApplicant1, body)
	journeyStatus(t, "create draft", created, http.StatusCreated)
	var draft draftResponse
	journeyDecode(t, "create draft", created, &draft)
	submitted := journeyCall(t, a, "submit draft", http.MethodPost,
		"/api/v1/registrations/"+draft.Reference+"/submit", testTokenApplicant1,
		journeyBody(t, "submit draft", map[string]any{"revision": 1}))
	journeyStatus(t, "submit draft", submitted, http.StatusOK)

	moved := time.Date(2027, 1, 5, 9, 0, 0, 0, time.UTC)
	a.clock.Set(moved)
	restarted := restartApp(t, a, withRestartPack(func(pack *countrypack.Pack) {
		pack.Timezone = "Etc/GMT-2"
	}))
	if restarted.pack.Timezone != "Etc/GMT-2" {
		t.Fatalf("restarted pack timezone = %q, want Etc/GMT-2", restarted.pack.Timezone)
	}
	if got := restarted.clock.Now(); !got.Equal(moved) {
		t.Fatalf("restarted clock = %s, want %s", got.Format(time.RFC3339), moved.Format(time.RFC3339))
	}
	health := journeyCall(t, restarted, "healthz after restart", http.MethodGet, "/healthz", "", "")
	journeyStatus(t, "healthz after restart", health, http.StatusOK)
	var healthBody struct {
		Time string `json:"time"`
	}
	journeyDecode(t, "healthz after restart", health, &healthBody)
	if healthBody.Time != moved.Format(time.RFC3339) {
		t.Fatalf("healthz after restart = %q, want %s", healthBody.Time, moved.Format(time.RFC3339))
	}
	read := journeyCall(t, restarted, "read after restart", http.MethodGet,
		"/api/v1/registrations/"+draft.Reference, testTokenApplicant1, "")
	journeyStatus(t, "read after restart", read, http.StatusOK)
	var restored applicationResponse
	journeyDecode(t, "read after restart", read, &restored)
	if restored.Reference != draft.Reference || restored.State != "submitted" || restored.Revision != 1 {
		t.Fatalf("restored application = %+v, want submitted %s at revision 1", restored, draft.Reference)
	}
}

// TestHarnessRestartCanChangeDeliveryMode proves the restart helper can start
// an app without delivery loop and bring it back on the same database with the
// production background delivery loop, which drains the queued registry events.
func TestHarnessRestartCanChangeDeliveryMode(t *testing.T) {
	t.Parallel()
	db := newTestDatabase(t, "filingrestartdelivery")
	a := startApp(t, db.url)
	fx := registerTaxpayerWithVAT(t, a, registrationSetup{})
	if got := readJSONCount(t, a.store, `SELECT count(*) FROM domain_events_outbox WHERE subject = $1`, fx.VAT.Reference); got == 0 {
		t.Fatalf("queued VAT events = %d, want at least 1", got)
	}
	if got := readJSONCount(t, a.filingStore, `SELECT count(*) FROM filing.inbox_event`); got != 0 {
		t.Fatalf("Filing inbox rows with delivery off = %d, want 0", got)
	}

	restarted := restartApp(t, a, withRestartDelivery(deliveryBackground))
	journeyWait(t, "restarted app delivers queued registry events to Filing", func() (bool, error) {
		var rows int64
		err := restarted.filingStore.QueryRow(t.Context(), `SELECT count(*) FROM filing.inbox_event`).Scan(&rows)
		return rows > 0, err
	})
}
