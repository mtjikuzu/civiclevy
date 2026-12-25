package filing_test

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgconn"

	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/filing"
	"github.com/mtjikuzu/civiclevy/internal/store"
)

type f2cReminderRow struct {
	offsetDays int
	sentOn     string
}

type f2cStageSnapshot struct {
	Obligations int
	Rows        int
	Sent        int
	Skipped     int
	Events      int
	Sequence    string
}

func readF2cStageSnapshot(t *testing.T, st *store.Store) f2cStageSnapshot {
	t.Helper()
	var out f2cStageSnapshot
	if err := st.QueryRow(t.Context(),
		`SELECT (SELECT count(*) FROM obligation),
		        (SELECT count(*) FROM obligation_reminder),
		        (SELECT count(*) FROM obligation_reminder WHERE sent_on IS NOT NULL),
		        (SELECT count(*) FROM obligation_reminder WHERE sent_on IS NULL),
		        (SELECT count(*) FROM outbox WHERE event_type = $1),
		        COALESCE((SELECT last_value || ':' || is_called
		                  FROM filing_notice_number_seq), '')`,
		filing.EventType(filing.ActionFilingReminder)).
		Scan(&out.Obligations, &out.Rows, &out.Sent, &out.Skipped, &out.Events,
			&out.Sequence); err != nil {
		t.Fatalf("read reminder stage snapshot: %v", err)
	}
	return out
}

func f2cFirstObligationRef(t *testing.T, st *store.Store, registration string) string {
	t.Helper()
	var ref string
	if err := st.QueryRow(t.Context(),
		`SELECT reference FROM obligation WHERE registration_reference = $1
		 ORDER BY period_start, reference LIMIT 1`, registration).Scan(&ref); err != nil {
		t.Fatalf("read first obligation for %s: %v", registration, err)
	}
	return ref
}

func f2cReminderRows(t *testing.T, st *store.Store, obligation string) []f2cReminderRow {
	t.Helper()
	rows, err := st.Query(t.Context(),
		`SELECT offset_days, COALESCE(sent_on, '') FROM obligation_reminder
		 WHERE obligation = $1 ORDER BY offset_days`, obligation)
	if err != nil {
		t.Fatalf("read reminder rows for %s: %v", obligation, err)
	}
	defer rows.Close()
	var out []f2cReminderRow
	for rows.Next() {
		var row f2cReminderRow
		if err := rows.Scan(&row.offsetDays, &row.sentOn); err != nil {
			t.Fatalf("scan reminder row for %s: %v", obligation, err)
		}
		out = append(out, row)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("iterate reminder rows for %s: %v", obligation, err)
	}
	return out
}

func f2cReminderPayloads(t *testing.T, st *store.Store) []filing.ReminderPayload {
	t.Helper()
	rows, err := st.Query(t.Context(),
		`SELECT data FROM outbox WHERE event_type = $1 ORDER BY id`,
		filing.EventType(filing.ActionFilingReminder))
	if err != nil {
		t.Fatalf("read filing_reminder events: %v", err)
	}
	defer rows.Close()
	var out []filing.ReminderPayload
	for rows.Next() {
		var raw []byte
		if err := rows.Scan(&raw); err != nil {
			t.Fatalf("scan filing_reminder event: %v", err)
		}
		var payload filing.ReminderPayload
		if err := json.Unmarshal(raw, &payload); err != nil {
			t.Fatalf("decode filing_reminder payload: %v", err)
		}
		out = append(out, payload)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("iterate filing_reminder events: %v", err)
	}
	return out
}

func TestF2cReminderStepNames(t *testing.T) {
	t.Parallel()
	for offset, want := range map[int]string{
		-7: "before_7",
		-1: "before_1",
		0:  "due",
		1:  "after_1",
		30: "after_30",
	} {
		if got := filing.ReminderStep(offset); got != want {
			t.Errorf("ReminderStep(%d) = %q, want %q", offset, got, want)
		}
	}
}

func TestF2cReminderOffsetsEachSentOncePerObligation(t *testing.T) {
	t.Parallel()
	st, pack, _ := seedDailyRegistrations(t, 12, "typereg-1")
	pack.Filing.Reminders.Offsets = []int{-7, 1}
	obligation := f2cFirstObligationRef(t, st, "typereg-1")
	c := newDailyTestClock(time.Date(2027, time.January, 13, 2, 0, 0, 0, time.UTC))
	daily := filing.NewDaily(st, pack, c)

	first := f2cRunReminderAt(t, st, daily, c, "2027-01-13")
	f2cAssertStageMoves(t, first, 1, 1, 1)
	f2cAssertStageSequence(t, first, "1:true")
	f2cAssertRows(t, f2cReminderRows(t, st, obligation),
		[]f2cReminderRow{{-7, "2027-01-13"}})
	f2cAssertPayloads(t, f2cReminderPayloads(t, st), []filing.ReminderPayload{
		f2cPayload(obligation, "notice-000001", -7, "before_7"),
	})

	quiet := f2cRunReminderAt(t, st, daily, c, "2027-01-14")
	f2cAssertStage(t, quiet, first)

	second := f2cRunReminderAt(t, st, daily, c, "2027-01-21")
	f2cAssertStageMoves(t, second, 2, 2, 2)
	f2cAssertStageSequence(t, second, "2:true")
	f2cAssertRows(t, f2cReminderRows(t, st, obligation),
		[]f2cReminderRow{{-7, "2027-01-13"}, {1, "2027-01-21"}})
	f2cAssertPayloads(t, f2cReminderPayloads(t, st), []filing.ReminderPayload{
		f2cPayload(obligation, "notice-000001", -7, "before_7"),
		f2cPayload(obligation, "notice-000002", 1, "after_1"),
	})

	later := f2cRunReminderAt(t, st, daily, c, "2027-01-22")
	f2cAssertStage(t, later, second)
	f2cAssertReminderGuard(t, st, obligation)
}

func f2cRunReminderAt(t *testing.T, st *store.Store, daily *filing.Daily,
	c *dailyTestClock, day string,
) f2cStageSnapshot {
	t.Helper()
	c.Set(f2cDay(t, day))
	if err := daily.RunReminders(t.Context()); err != nil {
		t.Fatalf("RunReminders on %s: %v", day, err)
	}
	return readF2cStageSnapshot(t, st)
}

func f2cAssertStage(t *testing.T, got, want f2cStageSnapshot) {
	t.Helper()
	if got != want {
		t.Fatalf("stage snapshot = %+v, want %+v", got, want)
	}
}

func f2cAssertStageMoves(t *testing.T, got f2cStageSnapshot, rows, sent, events int) {
	t.Helper()
	if got.Rows != rows || got.Sent != sent || got.Events != events {
		t.Fatalf("stage snapshot = %+v, want rows=%d sent=%d events=%d",
			got, rows, sent, events)
	}
}

func f2cAssertStageSequence(t *testing.T, got f2cStageSnapshot, want string) {
	t.Helper()
	if got.Sequence != want {
		t.Fatalf("notice sequence = %q, want %q", got.Sequence, want)
	}
}

func f2cAssertRows(t *testing.T, got, want []f2cReminderRow) {
	t.Helper()
	if !slices.Equal(got, want) {
		t.Fatalf("reminder rows = %+v, want %+v", got, want)
	}
}

func f2cAssertPayloads(t *testing.T, got, want []filing.ReminderPayload) {
	t.Helper()
	if !slices.Equal(got, want) {
		t.Fatalf("reminder payloads = %+v, want %+v", got, want)
	}
}

func f2cPayload(obligation, notice string, offset int, step string) filing.ReminderPayload {
	return filing.ReminderPayload{
		NoticeNumber: notice, TaxpayerReference: "taxpayer-1",
		RegistrationReference: "typereg-1", Obligation: obligation,
		ReturnType: "vat_monthly", PeriodStart: "2026-12-15",
		PeriodEnd: "2027-01-01", DueDate: "2027-01-20",
		OffsetDays: offset, Step: step,
	}
}

func f2cAssertReminderGuard(t *testing.T, st *store.Store, obligation string) {
	t.Helper()
	_, err := st.Exec(t.Context(),
		`INSERT INTO obligation_reminder (obligation, offset_days, sent_on)
		 VALUES ($1, -7, '2027-01-14')`, obligation)
	var pgErr *pgconn.PgError
	if !errors.As(err, &pgErr) || pgErr.Code != "23505" ||
		pgErr.ConstraintName != "obligation_reminder_obligation_offset_key" {
		t.Fatalf("direct duplicate reminder error = %v, want unique violation 23505", err)
	}
}

func TestF2cFiledCancelledAndWaivedObligationsGetNoReminder(t *testing.T) {
	t.Parallel()
	st, pack, _ := seedDailyRegistrations(t, 12, "typereg-filed", "typereg-cancelled", "typereg-waived")
	pack.Filing.Reminders.Offsets = []int{-7, 1}
	c := newDailyTestClock(time.Date(2027, time.January, 15, 2, 0, 0, 0, time.UTC))
	daily := filing.NewDaily(st, pack, c)
	if err := daily.RunOpen(t.Context()); err != nil {
		t.Fatalf("RunOpen: %v", err)
	}

	filedObligation := f2cFirstObligationRef(t, st, "typereg-filed")
	returns := filing.NewReturnHandler(st, pack, c, f1oTestOptions()...)
	opened := f1iOpenReturn(t, returns, filedObligation)
	f1iDecodeReturn(t, f1iRequest(t, returns, f1eOwner1(), http.MethodPut,
		f1iDraftPath(opened.Reference), `{"revision":1,"fields":`+f1jCleanDraft+`}`),
		http.StatusOK)
	submitted := f1lDecodeVersion(t, f1lSubmit(t, returns, f1eOwner1(),
		opened.Reference, `{}`, "f2c-filed-before-plus-1"), http.StatusCreated)
	if submitted.State != filing.ReturnStateSubmitted {
		t.Fatalf("submitted version state = %s, want submitted", submitted.State)
	}
	markObligationState(t, st, "typereg-cancelled", "2026-12-15", filing.ObligationCancelled)
	markObligationState(t, st, "typereg-waived", "2026-12-15", filing.ObligationWaived)

	c.Set(time.Date(2027, time.January, 21, 2, 0, 0, 0, time.UTC))
	if err := daily.RunReminders(t.Context()); err != nil {
		t.Fatalf("RunReminders after terminal states: %v", err)
	}
	if got := readF2cStageSnapshot(t, st); got.Rows != 0 || got.Events != 0 {
		t.Fatalf("terminal obligations got reminders: %+v", got)
	}
	if got := f2cReminderRows(t, st, filedObligation); len(got) != 0 {
		t.Fatalf("filed obligation reminder rows = %+v, want none", got)
	}
}

func TestF2cDowntimeCatchUpSendsLatestOffsetAndRecordsEarlierSkipped(t *testing.T) {
	t.Parallel()
	st, pack, _ := seedDailyRegistrations(t, 12, "typereg-1")
	pack.Filing.Reminders.Offsets = []int{-7, -1, 1}
	obligation := f2cFirstObligationRef(t, st, "typereg-1")
	c := newDailyTestClock(time.Date(2027, time.January, 21, 2, 0, 0, 0, time.UTC))
	daily := filing.NewDaily(st, pack, c)
	if err := daily.RunReminders(t.Context()); err != nil {
		t.Fatalf("RunReminders after downtime: %v", err)
	}
	after := readF2cStageSnapshot(t, st)
	if after.Rows != 3 || after.Sent != 1 || after.Skipped != 2 || after.Events != 1 ||
		after.Sequence != "1:true" {
		t.Fatalf("downtime catch-up = %+v, want one sent, two skipped and one event", after)
	}
	rows := f2cReminderRows(t, st, obligation)
	want := []f2cReminderRow{{-7, ""}, {-1, ""}, {1, "2027-01-21"}}
	if len(rows) != len(want) {
		t.Fatalf("catch-up rows = %+v, want %+v", rows, want)
	}
	for i := range want {
		if rows[i] != want[i] {
			t.Fatalf("catch-up rows = %+v, want %+v", rows, want)
		}
	}
	payloads := f2cReminderPayloads(t, st)
	if len(payloads) != 1 || payloads[0].OffsetDays != 1 || payloads[0].Step != "after_1" ||
		payloads[0].NoticeNumber != "notice-000001" {
		t.Fatalf("catch-up payloads = %+v, want only after_1", payloads)
	}
	c.Set(time.Date(2027, time.January, 22, 2, 0, 0, 0, time.UTC))
	if err := daily.RunReminders(t.Context()); err != nil {
		t.Fatalf("RunReminders after catch-up: %v", err)
	}
	if got := readF2cStageSnapshot(t, st); got != after {
		t.Fatalf("run after catch-up changed state: before=%+v after=%+v", after, got)
	}
}

func TestF2cExtensionMovesRemainingOffsetsToNewDueDate(t *testing.T) {
	t.Parallel()
	st, pack, _ := seedDailyRegistrations(t, 12, "typereg-1")
	pack.Filing.Reminders.Offsets = []int{-7, -1, 1}
	obligation := f2cFirstObligationRef(t, st, "typereg-1")
	f2cCancelOtherObligations(t, st, obligation)
	c := newDailyTestClock(time.Date(2027, time.January, 13, 2, 0, 0, 0, time.UTC))
	daily := filing.NewDaily(st, pack, c)

	before := f2cRunReminderAt(t, st, daily, c, "2027-01-13")
	f2cAssertStageMoves(t, before, 1, 1, 1)
	f2cMoveObligationDue(t, st, obligation, "2027-02-19")
	for _, tc := range []struct {
		day        string
		rows, sent int
		events     int
	}{
		{"2027-01-19", 1, 1, 1},
		{"2027-01-21", 1, 1, 1},
		{"2027-02-18", 2, 2, 2},
	} {
		got := f2cRunReminderAt(t, st, daily, c, tc.day)
		f2cAssertStageMoves(t, got, tc.rows, tc.sent, tc.events)
	}
	due := f2cRunReminderAt(t, st, daily, c, "2027-02-19")
	f2cAssertStageMoves(t, due, 2, 2, 2)
	after := f2cRunReminderAt(t, st, daily, c, "2027-02-20")
	f2cAssertStageMoves(t, after, 3, 3, 3)
	f2cAssertRows(t, f2cReminderRows(t, st, obligation), []f2cReminderRow{
		{-7, "2027-01-13"}, {-1, "2027-02-18"}, {1, "2027-02-20"},
	})
}

func f2cCancelOtherObligations(t *testing.T, st *store.Store, obligation string) {
	t.Helper()
	if _, err := st.Exec(t.Context(),
		`UPDATE obligation SET state = $2 WHERE reference <> $1`,
		obligation, filing.ObligationCancelled); err != nil {
		t.Fatalf("cancel other obligations: %v", err)
	}
}

func f2cMoveObligationDue(t *testing.T, st *store.Store, obligation, due string) {
	t.Helper()
	if _, err := st.Exec(t.Context(),
		`UPDATE obligation SET effective_due_date = $2,
		        extended_due_date = $2, revision = revision + 1
		 WHERE reference = $1`, obligation, due); err != nil {
		t.Fatalf("move obligation due date: %v", err)
	}
}

func f2cDay(t *testing.T, day string) time.Time {
	t.Helper()
	parsed, err := time.Parse(time.DateOnly, day)
	if err != nil {
		t.Fatalf("parse test day %q: %v", day, err)
	}
	return parsed.Add(2 * time.Hour)
}

func TestF2cConcurrentReminderRunsSendOncePerOffset(t *testing.T) {
	t.Parallel()
	st, pack, _ := seedDailyRegistrations(t, 12, "typereg-1")
	pack.Filing.Reminders.Offsets = []int{-7, 1}
	c := newDailyTestClock(time.Date(2027, time.January, 13, 2, 0, 0, 0, time.UTC))
	daily := filing.NewDaily(st, pack, c)
	start := make(chan struct{})
	errs := make(chan error, 2)
	var wait sync.WaitGroup
	for range 2 {
		wait.Add(1)
		go func() {
			defer wait.Done()
			<-start
			errs <- daily.RunReminders(context.Background())
		}()
	}
	close(start)
	wait.Wait()
	close(errs)
	for err := range errs {
		if err != nil {
			t.Fatalf("concurrent RunReminders: %v", err)
		}
	}
	after := readF2cStageSnapshot(t, st)
	if after.Rows != 1 || after.Sent != 1 || after.Events != 1 {
		t.Fatalf("concurrent reminders = %+v, want one row and event", after)
	}
}

func TestF2cReminderRunResumesAfterCrashWithoutDuplicate(t *testing.T) {
	t.Parallel()
	st, pack, base := seedDailyRegistrations(t, 12,
		"typereg-1", "typereg-2", "typereg-3", "typereg-4")
	pack.Filing.Reminders.Offsets = []int{-7}
	c := newDailyTestClock(time.Date(2027, time.January, 13, 2, 0, 0, 0, time.UTC))
	daily := filing.NewDaily(st, pack, c)
	execAdmin(t, base, `CREATE FUNCTION filing.filing_test_fail_reminder() RETURNS trigger LANGUAGE plpgsql AS $$
		BEGIN
		    IF NEW.obligation IN (SELECT reference FROM filing.obligation
		                         WHERE registration_reference = 'typereg-3') THEN
		        RAISE EXCEPTION 'injected reminder failure';
		    END IF;
		    RETURN NEW;
		END
		$$`)
	execAdmin(t, base, `CREATE TRIGGER filing_test_fail_reminder_trigger
		BEFORE INSERT ON filing.obligation_reminder FOR EACH ROW
		EXECUTE FUNCTION filing.filing_test_fail_reminder()`)
	if err := daily.RunReminders(t.Context()); err == nil {
		t.Fatal("RunReminders succeeded despite injected failure")
	}
	var partialRows, partialEvents int
	if err := st.QueryRow(t.Context(),
		`SELECT (SELECT count(*) FROM obligation_reminder),
		        (SELECT count(*) FROM outbox WHERE event_type = $1)`,
		filing.EventType(filing.ActionFilingReminder)).Scan(&partialRows, &partialEvents); err != nil {
		t.Fatalf("read partial reminder state: %v", err)
	}
	if partialRows != 2 || partialEvents != 2 {
		t.Fatalf("partial reminder rows=%d events=%d, want 2 each before typereg-3", partialRows, partialEvents)
	}
	var progress int64
	var completed bool
	if err := st.QueryRow(t.Context(),
		`SELECT progress, completed_at IS NOT NULL FROM job_run
		 WHERE job = $1 AND scope = 'all'`, filing.JobReminders).
		Scan(&progress, &completed); err != nil {
		t.Fatalf("read reminder job run: %v", err)
	}
	if progress != 2 || completed {
		t.Fatalf("partial reminder job progress=%d completed=%v, want 2 and false", progress, completed)
	}

	execAdmin(t, base, `DROP TRIGGER filing_test_fail_reminder_trigger ON filing.obligation_reminder`)
	execAdmin(t, base, `DROP FUNCTION filing.filing_test_fail_reminder()`)
	if err := daily.RunReminders(t.Context()); err != nil {
		t.Fatalf("resume RunReminders: %v", err)
	}
	after := readF2cStageSnapshot(t, st)
	if after.Rows != 4 || after.Sent != 4 || after.Events != 4 || after.Sequence != "4:true" {
		t.Fatalf("resumed reminders = %+v, want four rows and events", after)
	}
	if err := st.QueryRow(t.Context(),
		`SELECT progress, completed_at IS NOT NULL FROM job_run
		 WHERE job = $1 AND scope = 'all'`, filing.JobReminders).
		Scan(&progress, &completed); err != nil {
		t.Fatalf("read resumed reminder job run: %v", err)
	}
	if progress != 4 || !completed {
		t.Fatalf("resumed reminder job progress=%d completed=%v, want 4 and true", progress, completed)
	}
}

func TestF2cReminderFailuresRollBackAndRejectInvalidInputs(t *testing.T) {
	t.Parallel()
	f2cAssertNilDailyReminderError(t)
	st, pack, base := seedDailyRegistrations(t, 12, "typereg-1")
	pack.Filing.Reminders.Offsets = []int{-7}
	c := newDailyTestClock(time.Date(2027, time.January, 13, 2, 0, 0, 0, time.UTC))
	obligation := f2cFirstObligationRef(t, st, "typereg-1")
	daily := filing.NewDaily(st, pack, c)
	f2cAssertInvalidDueDateRollback(t, st, daily, base, obligation)
	f2cAssertRevokedAccessRollback(t, st, daily, base)
	f2cAssertReminderRecovery(t, st, daily, pack, c)
	f2cAssertInvalidReminderPack(t, st, c)
}

func f2cAssertNilDailyReminderError(t *testing.T) {
	t.Helper()
	var nilDaily *filing.Daily
	if err := nilDaily.RunReminders(t.Context()); err == nil ||
		!strings.Contains(err.Error(), "store unavailable") {
		t.Fatalf("nil daily RunReminders error = %v, want store unavailable", err)
	}
}

func f2cAssertInvalidDueDateRollback(t *testing.T, st *store.Store,
	daily *filing.Daily, base, obligation string,
) {
	t.Helper()
	execAdmin(t, base, `UPDATE filing.obligation SET effective_due_date = '2020-02-30'
		WHERE reference = '`+obligation+`'`)
	if err := daily.RunReminders(t.Context()); err == nil || !strings.Contains(err.Error(), "reminder day") {
		t.Fatalf("RunReminders with invalid due date = %v, want reminder day error", err)
	}
	if got := readF2cStageSnapshot(t, st); got.Rows != 0 || got.Events != 0 {
		t.Fatalf("failed invalid-date run changed state: %+v", got)
	}
	execAdmin(t, base, `UPDATE filing.obligation SET effective_due_date = '2027-01-20'
		WHERE reference = '`+obligation+`'`)
}

func f2cAssertRevokedAccessRollback(t *testing.T, st *store.Store,
	daily *filing.Daily, base string,
) {
	t.Helper()
	execAdmin(t, base, `REVOKE SELECT ON filing.obligation_reminder FROM civiclevy_filing_runtime`)
	if err := daily.RunReminders(t.Context()); err == nil {
		t.Fatal("RunReminders succeeded without reminder table access")
	}
	execAdmin(t, base, `GRANT SELECT, INSERT, UPDATE, DELETE ON filing.obligation_reminder
		TO civiclevy_filing_runtime`)
	if got := readF2cStageSnapshot(t, st); got.Rows != 0 || got.Events != 0 {
		t.Fatalf("failed revoked-access run changed state: %+v", got)
	}
}

func f2cAssertReminderRecovery(t *testing.T, st *store.Store,
	daily *filing.Daily, pack *countrypack.Pack, c *dailyTestClock,
) {
	t.Helper()
	if err := daily.RunReminders(t.Context()); err != nil {
		t.Fatalf("resume RunReminders after restoring access: %v", err)
	}
	if got := readF2cStageSnapshot(t, st); got.Rows != 1 || got.Events != 1 {
		t.Fatalf("restored reminder run = %+v, want one row and event", got)
	}
	pack.Filing.Reminders.Offsets = nil
	c.Set(time.Date(2027, time.January, 14, 2, 0, 0, 0, time.UTC))
	if err := daily.RunReminders(t.Context()); err != nil {
		t.Fatalf("RunReminders without configured offsets: %v", err)
	}
	if got := readF2cStageSnapshot(t, st); got.Rows != 1 || got.Events != 1 {
		t.Fatalf("run without offsets changed state: %+v", got)
	}
}

func f2cAssertInvalidReminderPack(t *testing.T, st *store.Store, c *dailyTestClock) {
	t.Helper()
	badPack := f1dReferencePack(t)
	badPack.Timezone = "Not/AZone"
	if err := filing.NewDaily(st, badPack, c).RunReminders(t.Context()); err == nil {
		t.Fatal("RunReminders with invalid pack zone succeeded")
	}
	if err := filing.NewDaily(st, nil, c).RunReminders(t.Context()); err == nil ||
		!strings.Contains(err.Error(), "pack unavailable") {
		t.Fatalf("RunReminders without pack error = %v, want pack unavailable", err)
	}
}
