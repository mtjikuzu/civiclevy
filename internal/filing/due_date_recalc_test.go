package filing_test

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/mtjikuzu/civiclevy/internal/clock"
	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/filing"
	"github.com/mtjikuzu/civiclevy/internal/store"
)

func holidayPack(t *testing.T, holidays ...string) *countrypack.Pack {
	t.Helper()
	pack := f1dReferencePack(t)
	pack.Calendar.Holidays = append(pack.Calendar.Holidays, holidays...)
	return pack
}

func obligationByPeriod(t *testing.T, st *store.Store, periodStart string) (string, int) {
	t.Helper()
	var reference string
	var revision int
	if err := st.QueryRow(t.Context(),
		`SELECT reference, revision FROM obligation
		 WHERE registration_reference = 'typereg-1' AND period_start = $1`,
		periodStart).Scan(&reference, &revision); err != nil {
		t.Fatalf("read obligation %s: %v", periodStart, err)
	}
	return reference, revision
}

func setObligationState(t *testing.T, st *store.Store, periodStart, state string) int {
	t.Helper()
	reference, revision := obligationByPeriod(t, st, periodStart)
	if _, err := st.Exec(t.Context(),
		`UPDATE obligation SET state = $2, revision = revision + 1
		 WHERE reference = $1`, reference, state); err != nil {
		t.Fatalf("set obligation %s state: %v", periodStart, err)
	}
	return revision + 1
}

func setExtendedDueDate(t *testing.T, st *store.Store, periodStart, extended string) {
	t.Helper()
	if _, err := st.Exec(t.Context(),
		`UPDATE obligation SET extended_due_date = $2
		 WHERE registration_reference = 'typereg-1' AND period_start = $1`,
		periodStart, extended); err != nil {
		t.Fatalf("set extended due date for %s: %v", periodStart, err)
	}
}

type obligationDates struct {
	statutory, effective, extended, state string
	revision                              int
}

func readObligationDates(t *testing.T, st *store.Store, periodStart string) obligationDates {
	t.Helper()
	var out obligationDates
	if err := st.QueryRow(t.Context(),
		`SELECT statutory_due_date, effective_due_date, extended_due_date, state, revision
		 FROM obligation WHERE registration_reference = 'typereg-1' AND period_start = $1`,
		periodStart).Scan(&out.statutory, &out.effective, &out.extended,
		&out.state, &out.revision); err != nil {
		t.Fatalf("read obligation dates for %s: %v", periodStart, err)
	}
	return out
}

type recalcSnapshot struct {
	obligations string
	history     int
	events      int
}

func readRecalcSnapshot(t *testing.T, st *store.Store) recalcSnapshot {
	t.Helper()
	var snap recalcSnapshot
	if err := st.QueryRow(t.Context(),
		`SELECT COALESCE((SELECT string_agg(concat_ws(':', reference, effective_due_date,
		            extended_due_date, state, revision), ',' ORDER BY reference) FROM obligation), ''),
		        (SELECT count(*) FROM obligation_history),
		        (SELECT count(*) FROM outbox WHERE event_type = $1)`,
		filing.EventType(filing.ActionObligationDueDateChanged)).
		Scan(&snap.obligations, &snap.history, &snap.events); err != nil {
		t.Fatalf("read recalculation snapshot: %v", err)
	}
	return snap
}

type storedDueDateEvent struct {
	eventType, source, subject string
	revision, sequence         int
	payload                    filing.ObligationDueDateChangedPayload
	marker                     struct {
		SchemaID      string `json:"schema_id"`
		SchemaVersion int    `json:"schema_version"`
	}
}

func readDueDateEvents(t *testing.T, st *store.Store) []storedDueDateEvent {
	t.Helper()
	rows, err := st.Query(t.Context(),
		`SELECT event_type, source, subject, revision, sequence, data
		 FROM outbox WHERE event_type = $1 ORDER BY sequence`,
		filing.EventType(filing.ActionObligationDueDateChanged))
	if err != nil {
		t.Fatalf("query due date events: %v", err)
	}
	defer rows.Close()
	var events []storedDueDateEvent
	for rows.Next() {
		var event storedDueDateEvent
		var raw []byte
		if err := rows.Scan(&event.eventType, &event.source, &event.subject,
			&event.revision, &event.sequence, &raw); err != nil {
			t.Fatalf("scan due date event: %v", err)
		}
		if err := json.Unmarshal(raw, &event.payload); err != nil {
			t.Fatalf("decode due date payload: %v", err)
		}
		if err := json.Unmarshal(raw, &event.marker); err != nil {
			t.Fatalf("decode due date schema marker: %v", err)
		}
		events = append(events, event)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("iterate due date events: %v", err)
	}
	return events
}

func TestF2eHolidayEditionMovesFutureDueDateAndPublishesOneEvent(t *testing.T) {
	t.Parallel()
	st, oldPack, _ := seedDailyRegistrations(t, 12, "typereg-1")
	if filedRevision := setObligationState(t, st, "2026-12-15", "filed"); filedRevision != 2 {
		t.Fatalf("filed obligation revision = %d, want 2", filedRevision)
	}
	clockAt := newDailyTestClock(time.Date(2027, time.January, 5, 2, 0, 0, 0, time.UTC))
	if err := filing.NewDaily(st, oldPack, clockAt).RunDueDateRecalc(t.Context()); err != nil {
		t.Fatalf("RunDueDateRecalc on the original edition: %v", err)
	}
	if events := readDueDateEvents(t, st); len(events) != 0 {
		t.Fatalf("original edition events = %d, want none", len(events))
	}

	newPack := holidayPack(t, "2027-01-20", "2027-02-22")
	januaryRef, _ := obligationByPeriod(t, st, "2027-01-01")
	if err := filing.NewDaily(st, newPack, clockAt).RunDueDateRecalc(t.Context()); err != nil {
		t.Fatalf("RunDueDateRecalc on the holiday edition: %v", err)
	}
	filed := readObligationDates(t, st, "2026-12-15")
	if filed.statutory != "2027-01-20" || filed.effective != "2027-01-20" ||
		filed.state != "filed" || filed.revision != 2 {
		t.Fatalf("filed obligation changed: %+v", filed)
	}
	january := readObligationDates(t, st, "2027-01-01")
	if january.statutory != "2027-02-20" || january.effective != "2027-02-23" ||
		january.extended != "" || january.state != filing.ObligationScheduled ||
		january.revision != 2 {
		t.Fatalf("moved January obligation = %+v, want effective 2027-02-23 rev 2", january)
	}
	march := readObligationDates(t, st, "2027-02-01")
	if march.effective != "2027-03-22" || march.revision != 1 {
		t.Fatalf("unaffected March obligation = %+v", march)
	}
	events := readDueDateEvents(t, st)
	if len(events) != 1 {
		t.Fatalf("due date events = %d, want one", len(events))
	}
	event := events[0]
	if event.eventType != filing.EventType(filing.ActionObligationDueDateChanged) ||
		event.source != filing.Source || event.subject != "typereg-1" ||
		event.revision != 1 || event.sequence != 13 ||
		event.marker.SchemaID != "ObligationDueDateChanged" || event.marker.SchemaVersion != 1 {
		t.Fatalf("due date event envelope = %+v", event)
	}
	if event.payload.Obligation != januaryRef ||
		event.payload.PreviousDueDate != "2027-02-22" ||
		event.payload.NewDueDate != "2027-02-23" ||
		event.payload.Cause != filing.ObligationDueDateCauseCalendar {
		t.Fatalf("due date event payload = %+v", event.payload)
	}
	assertCalendarHistoryRow(t, st, januaryRef, 2)
	assertCompletedRecalcJob(t, st, newPack.Checksum(), 11)
}

func assertCalendarHistoryRow(t *testing.T, st *store.Store, obligationRef string, sequence int) {
	t.Helper()
	var fromState, toState, cause, actor string
	if err := st.QueryRow(t.Context(),
		`SELECT from_state, to_state, cause, actor FROM obligation_history
		 WHERE obligation = $1 AND sequence = $2`, obligationRef, sequence).
		Scan(&fromState, &toState, &cause, &actor); err != nil {
		t.Fatalf("read calendar history row for %s: %v", obligationRef, err)
	}
	if fromState != filing.ObligationScheduled || toState != filing.ObligationScheduled ||
		cause != "calendar" || actor != "filing_scheduler" {
		t.Fatalf("calendar history row = %s->%s %s by %s", fromState, toState, cause, actor)
	}
}

func assertCompletedRecalcJob(t *testing.T, st *store.Store, checksum string, wantProgress int) {
	t.Helper()
	var completed bool
	var progress int
	if err := st.QueryRow(t.Context(),
		`SELECT completed_at IS NOT NULL, progress FROM job_run
		 WHERE job = $1 AND scope = $2`, filing.JobDueDateRecalc, checksum).
		Scan(&completed, &progress); err != nil {
		t.Fatalf("read due date recalculation job for %s: %v", checksum, err)
	}
	if !completed || progress != wantProgress {
		t.Fatalf("due date recalculation job completed=%v progress=%d, want completed with progress %d",
			completed, progress, wantProgress)
	}
}

func TestF2eRunsTwiceForSameEditionDoingNothing(t *testing.T) {
	t.Parallel()
	st, _, _ := seedDailyRegistrations(t, 12, "typereg-1")
	setObligationState(t, st, "2026-12-15", "filed")
	newPack := holidayPack(t, "2027-01-20", "2027-02-22")
	clockAt := newDailyTestClock(time.Date(2027, time.January, 5, 2, 0, 0, 0, time.UTC))
	daily := filing.NewDaily(st, newPack, clockAt)
	if err := daily.RunDueDateRecalc(t.Context()); err != nil {
		t.Fatalf("first RunDueDateRecalc: %v", err)
	}
	before := readRecalcSnapshot(t, st)
	if before.events != 1 {
		t.Fatalf("events after first run = %d, want 1", before.events)
	}
	clockAt.Set(time.Date(2027, time.January, 6, 2, 0, 0, 0, time.UTC))
	if err := daily.RunDueDateRecalc(t.Context()); err != nil {
		t.Fatalf("second RunDueDateRecalc: %v", err)
	}
	if after := readRecalcSnapshot(t, st); after != before {
		t.Fatalf("second run changed state: before=%+v after=%+v", before, after)
	}
	assertCompletedRecalcJob(t, st, newPack.Checksum(), 11)
}

func TestF2ePastDueAndFiledObligationsNeverMove(t *testing.T) {
	t.Parallel()
	st, _, _ := seedDailyRegistrations(t, 12, "typereg-1")
	setObligationState(t, st, "2027-01-01", "filed")
	newPack := holidayPack(t, "2027-01-20", "2027-02-22")
	clockAt := newDailyTestClock(time.Date(2027, time.February, 5, 2, 0, 0, 0, time.UTC))
	before := readRecalcSnapshot(t, st)
	if err := filing.NewDaily(st, newPack, clockAt).RunDueDateRecalc(t.Context()); err != nil {
		t.Fatalf("RunDueDateRecalc: %v", err)
	}
	if after := readRecalcSnapshot(t, st); after != before {
		t.Fatalf("past due or filed obligation moved: before=%+v after=%+v", before, after)
	}
	pastDue := readObligationDates(t, st, "2026-12-15")
	if pastDue.effective != "2027-01-20" || pastDue.revision != 1 {
		t.Fatalf("past due obligation changed: %+v", pastDue)
	}
	filed := readObligationDates(t, st, "2027-01-01")
	if filed.effective != "2027-02-22" || filed.state != "filed" || filed.revision != 2 {
		t.Fatalf("filed obligation changed: %+v", filed)
	}
	if events := readDueDateEvents(t, st); len(events) != 0 {
		t.Fatalf("due date events = %d, want none", len(events))
	}
}

func TestF2eExtendedDueDateIsRecomputedFromItsExtensionLength(t *testing.T) {
	t.Parallel()
	st, _, _ := seedDailyRegistrations(t, 12, "typereg-1")
	setObligationState(t, st, "2026-12-15", "filed")
	setExtendedDueDate(t, st, "2027-01-01", "2027-03-24")
	newPack := holidayPack(t, "2027-02-22")
	clockAt := newDailyTestClock(time.Date(2027, time.January, 5, 2, 0, 0, 0, time.UTC))
	if err := filing.NewDaily(st, newPack, clockAt).RunDueDateRecalc(t.Context()); err != nil {
		t.Fatalf("RunDueDateRecalc: %v", err)
	}
	january := readObligationDates(t, st, "2027-01-01")
	if january.statutory != "2027-02-20" || january.effective != "2027-02-23" ||
		january.extended != "2027-03-25" || january.revision != 2 {
		t.Fatalf("extended obligation = %+v, want base 2027-02-23 and extended 2027-03-25", january)
	}
	events := readDueDateEvents(t, st)
	if len(events) != 1 {
		t.Fatalf("due date events = %d, want one", len(events))
	}
	if events[0].payload.PreviousDueDate != "2027-03-24" ||
		events[0].payload.NewDueDate != "2027-03-25" {
		t.Fatalf("extended event payload = %+v", events[0].payload)
	}
}

func TestF2eHolidayRemovalMovesFutureDateEarlierAndLeavesOverdueAlone(t *testing.T) {
	t.Parallel()
	st, _, _ := seedDailyRegistrations(t, 12, "typereg-1")
	setObligationState(t, st, "2026-12-15", "overdue")
	if _, err := st.Exec(t.Context(),
		`UPDATE obligation SET effective_due_date = '2027-02-23'
		 WHERE registration_reference = 'typereg-1' AND period_start = '2027-01-01'`); err != nil {
		t.Fatalf("seed shifted January due date: %v", err)
	}
	plainPack := f1dReferencePack(t)
	clockAt := newDailyTestClock(time.Date(2027, time.January, 25, 2, 0, 0, 0, time.UTC))
	if err := filing.NewDaily(st, plainPack, clockAt).RunDueDateRecalc(t.Context()); err != nil {
		t.Fatalf("RunDueDateRecalc: %v", err)
	}
	january := readObligationDates(t, st, "2027-01-01")
	if january.effective != "2027-02-22" || january.revision != 2 {
		t.Fatalf("January obligation after holiday removal = %+v, want 2027-02-22", january)
	}
	overdue := readObligationDates(t, st, "2026-12-15")
	if overdue.effective != "2027-01-20" || overdue.state != "overdue" || overdue.revision != 2 {
		t.Fatalf("overdue obligation changed: %+v", overdue)
	}
	events := readDueDateEvents(t, st)
	if len(events) != 1 || events[0].payload.PreviousDueDate != "2027-02-23" ||
		events[0].payload.NewDueDate != "2027-02-22" {
		t.Fatalf("due date events = %+v, want one move from 2027-02-23 to 2027-02-22", events)
	}
}

func TestF2eHolidayRemovalDoesNotMoveDateIntoThePast(t *testing.T) {
	t.Parallel()
	st, _, _ := seedDailyRegistrations(t, 12, "typereg-1")
	if _, err := st.Exec(t.Context(),
		`UPDATE obligation SET effective_due_date = '2027-02-23'
		 WHERE registration_reference = 'typereg-1' AND period_start = '2027-01-01'`); err != nil {
		t.Fatalf("seed shifted January due date: %v", err)
	}
	plainPack := f1dReferencePack(t)
	clockAt := newDailyTestClock(time.Date(2027, time.February, 23, 2, 0, 0, 0, time.UTC))
	if err := filing.NewDaily(st, plainPack, clockAt).RunDueDateRecalc(t.Context()); err != nil {
		t.Fatalf("RunDueDateRecalc: %v", err)
	}
	if january := readObligationDates(t, st, "2027-01-01"); january.effective != "2027-02-23" {
		t.Fatalf("due date moved into the past: %+v", january)
	}
	if events := readDueDateEvents(t, st); len(events) != 0 {
		t.Fatalf("due date events = %d, want none", len(events))
	}
}

func TestF2eRecalcJobHandlesErrorsAndResumes(t *testing.T) {
	t.Parallel()
	st, pack, base := seedDailyRegistrations(t, 12, "typereg-1")
	c := clock.NewFixedClock(time.Date(2027, time.January, 5, 2, 0, 0, 0, time.UTC))
	var nilDaily *filing.Daily
	if err := nilDaily.RunDueDateRecalc(t.Context()); err == nil ||
		!strings.Contains(err.Error(), "store unavailable") {
		t.Fatalf("nil daily error = %v, want store unavailable", err)
	}
	if err := filing.NewDaily(st, nil, c).RunDueDateRecalc(t.Context()); err == nil {
		t.Fatal("recalculation without pack succeeded")
	}
	badPack := holidayPack(t, "2027-02-22")
	badPack.Timezone = "Not/AZone"
	if err := filing.NewDaily(st, badPack, c).RunDueDateRecalc(t.Context()); err == nil {
		t.Fatal("recalculation with invalid timezone succeeded")
	}

	execAdmin(t, base, `REVOKE SELECT ON filing.obligation FROM civiclevy_filing_runtime`)
	if err := filing.NewDaily(st, pack, c).RunDueDateRecalc(t.Context()); err == nil {
		t.Fatal("recalculation succeeded without obligation read access")
	}
	execAdmin(t, base, `GRANT SELECT ON filing.obligation TO civiclevy_filing_runtime`)

	newPack := holidayPack(t, "2027-02-22")
	if _, err := st.Exec(t.Context(),
		`UPDATE obligation SET statutory_due_date = 'not-a-day'
		 WHERE registration_reference = 'typereg-1' AND period_start = '2027-01-01'`); err != nil {
		t.Fatalf("break stored statutory due date: %v", err)
	}
	if err := filing.NewDaily(st, newPack, c).RunDueDateRecalc(t.Context()); err == nil {
		t.Fatal("recalculation succeeded on a malformed stored date")
	}
	if _, err := st.Exec(t.Context(),
		`UPDATE obligation SET statutory_due_date = '2027-02-20'
		 WHERE registration_reference = 'typereg-1' AND period_start = '2027-01-01'`); err != nil {
		t.Fatalf("repair stored statutory due date: %v", err)
	}
	if err := filing.NewDaily(st, newPack, c).RunDueDateRecalc(t.Context()); err != nil {
		t.Fatalf("resume recalculation: %v", err)
	}
	if january := readObligationDates(t, st, "2027-01-01"); january.effective != "2027-02-23" {
		t.Fatalf("resumed recalculation left January at %+v, want 2027-02-23", january)
	}
}

func TestF2eOverdueObligationReturnsToItsClockStateWhenNewDateIsFuture(t *testing.T) {
	t.Parallel()
	st, _, _ := seedDailyRegistrations(t, 12, "typereg-1")
	setObligationState(t, st, "2026-12-15", "overdue")
	setObligationState(t, st, "2027-02-01", "overdue")
	newPack := holidayPack(t, "2027-01-20", "2027-03-22")
	clockAt := newDailyTestClock(time.Date(2027, time.January, 5, 2, 0, 0, 0, time.UTC))
	if err := filing.NewDaily(st, newPack, clockAt).RunDueDateRecalc(t.Context()); err != nil {
		t.Fatalf("RunDueDateRecalc: %v", err)
	}
	december := readObligationDates(t, st, "2026-12-15")
	if december.effective != "2027-01-21" || december.state != filing.ObligationOpen ||
		december.revision != 3 {
		t.Fatalf("overdue December obligation = %+v, want open with effective 2027-01-21", december)
	}
	march := readObligationDates(t, st, "2027-02-01")
	if march.effective != "2027-03-23" || march.state != filing.ObligationScheduled ||
		march.revision != 3 {
		t.Fatalf("overdue March obligation = %+v, want scheduled with effective 2027-03-23", march)
	}
	decRef, _ := obligationByPeriod(t, st, "2026-12-15")
	var fromState, toState, cause string
	if err := st.QueryRow(t.Context(),
		`SELECT from_state, to_state, cause FROM obligation_history
		 WHERE obligation = $1 ORDER BY sequence DESC LIMIT 1`, decRef).
		Scan(&fromState, &toState, &cause); err != nil {
		t.Fatalf("read overdue return history: %v", err)
	}
	if fromState != "overdue" || toState != filing.ObligationOpen || cause != "calendar" {
		t.Fatalf("overdue return history = %s->%s %s", fromState, toState, cause)
	}
	if events := readDueDateEvents(t, st); len(events) != 2 {
		t.Fatalf("due date events = %d, want two", len(events))
	}
}

func TestF2eOutboxRefusalRollsBackAndResumesTheJob(t *testing.T) {
	t.Parallel()
	st, _, base := seedDailyRegistrations(t, 12, "typereg-1")
	setObligationState(t, st, "2026-12-15", "filed")
	newPack := holidayPack(t, "2027-02-22")
	c := clock.NewFixedClock(time.Date(2027, time.January, 5, 2, 0, 0, 0, time.UTC))
	execAdmin(t, base, `REVOKE INSERT ON filing.outbox FROM civiclevy_filing_runtime`)
	if err := filing.NewDaily(st, newPack, c).RunDueDateRecalc(t.Context()); err == nil {
		t.Fatal("recalculation succeeded without outbox insert access")
	}
	if january := readObligationDates(t, st, "2027-01-01"); january.effective != "2027-02-22" {
		t.Fatalf("failed outbox write left January changed: %+v", january)
	}
	execAdmin(t, base, `GRANT INSERT ON filing.outbox TO civiclevy_filing_runtime`)
	if err := filing.NewDaily(st, newPack, c).RunDueDateRecalc(t.Context()); err != nil {
		t.Fatalf("resume recalculation after granting outbox insert: %v", err)
	}
	if january := readObligationDates(t, st, "2027-01-01"); january.effective != "2027-02-23" {
		t.Fatalf("resumed recalculation left January at %+v, want 2027-02-23", january)
	}
	if events := readDueDateEvents(t, st); len(events) != 1 {
		t.Fatalf("due date events after resume = %d, want one", len(events))
	}
}
