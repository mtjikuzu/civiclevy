package filing_test

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/filing"
	"github.com/mtjikuzu/civiclevy/internal/store"
)

type f2bFootprint struct {
	Obligations int
	History     int
	Created     int
	Overdue     int
}

func readF2bFootprint(t *testing.T, st *store.Store) f2bFootprint {
	t.Helper()
	var out f2bFootprint
	if err := st.QueryRow(t.Context(),
		`SELECT (SELECT count(*) FROM obligation),
		        (SELECT count(*) FROM obligation_history),
		        (SELECT count(*) FROM outbox WHERE event_type = $1),
		        (SELECT count(*) FROM outbox WHERE event_type = $2)`,
		filing.EventType(filing.ActionObligationCreated),
		filing.EventType(filing.ActionObligationOverdue)).
		Scan(&out.Obligations, &out.History, &out.Created, &out.Overdue); err != nil {
		t.Fatalf("read overdue footprint: %v", err)
	}
	return out
}

func readF2bFirstObligation(t *testing.T, st *store.Store) filing.Obligation {
	t.Helper()
	var o filing.Obligation
	if err := st.QueryRow(t.Context(),
		`SELECT reference, registration_reference, return_type, period_start, period_end,
		        opens_on, statutory_due_date, effective_due_date, state, filed_return,
		        first_filed_on, revision
		 FROM obligation WHERE registration_reference = 'typereg-1'
		 ORDER BY period_start LIMIT 1`).
		Scan(&o.Reference, &o.RegistrationReference, &o.ReturnType, &o.PeriodStart,
			&o.PeriodEnd, &o.OpensOn, &o.StatutoryDueDate, &o.EffectiveDueDate,
			&o.State, &o.FiledReturn, &o.FirstFiledOn, &o.Revision); err != nil {
		t.Fatalf("read first obligation: %v", err)
	}
	return o
}

func TestF2bOverdueMarksOpenObligationWithHistoryAndEvent(t *testing.T) {
	t.Parallel()
	st, pack, _ := seedDailyRegistrations(t, 12, "typereg-1")
	c := newDailyTestClock(time.Date(2027, time.January, 15, 2, 0, 0, 0, time.UTC))
	daily := filing.NewDaily(st, pack, c)
	if err := daily.RunOpen(t.Context()); err != nil {
		t.Fatalf("RunOpen: %v", err)
	}
	opened := readF2bFirstObligation(t, st)
	if opened.State != filing.ObligationOpen || opened.Revision != 2 {
		t.Fatalf("opened obligation = %s rev %d, want open rev 2", opened.State, opened.Revision)
	}
	if got := filing.ObligationClockState(opened, "2027-01-21"); got != filing.ObligationOverdue {
		t.Fatalf("clock state before run = %s, want overdue", got)
	}
	before := readF2bFootprint(t, st)

	c.Set(time.Date(2027, time.January, 21, 2, 0, 0, 0, time.UTC))
	if err := daily.RunOverdue(t.Context()); err != nil {
		t.Fatalf("RunOverdue: %v", err)
	}
	after := readF2bFootprint(t, st)
	if after.Obligations != before.Obligations || after.Created != before.Created ||
		after.History != before.History+1 || after.Overdue != before.Overdue+1 {
		t.Fatalf("overdue footprint = %+v, before = %+v, want one history row and one overdue event", after, before)
	}
	assertF2bOverdueObligation(t, st, opened.Reference)
	if err := daily.RunOverdue(t.Context()); err != nil {
		t.Fatalf("repeat RunOverdue: %v", err)
	}
	if got := readF2bFootprint(t, st); got != after {
		t.Fatalf("repeat RunOverdue changed state: got=%+v want=%+v", got, after)
	}
	c.Set(time.Date(2027, time.January, 22, 2, 0, 0, 0, time.UTC))
	if err := daily.RunOverdue(t.Context()); err != nil {
		t.Fatalf("next-day RunOverdue: %v", err)
	}
	if got := readF2bFootprint(t, st); got != after {
		t.Fatalf("next-day RunOverdue changed state: got=%+v want=%+v", got, after)
	}
}

func assertF2bOverdueObligation(t *testing.T, st *store.Store, reference string) {
	t.Helper()
	o := readF2bFirstObligation(t, st)
	if o.Reference != reference || o.State != filing.ObligationOverdue || o.Revision != 3 {
		t.Fatalf("overdue obligation = %s %s rev %d, want overdue rev 3", o.Reference, o.State, o.Revision)
	}
	var fromState, toState, cause, actor, sourceEvent string
	var sequence int
	var recordedAt time.Time
	if err := st.QueryRow(t.Context(),
		`SELECT sequence, from_state, to_state, cause, actor, source_event, recorded_at
		 FROM obligation_history WHERE obligation = $1 AND to_state = $2`,
		o.Reference, filing.ObligationOverdue).
		Scan(&sequence, &fromState, &toState, &cause, &actor, &sourceEvent, &recordedAt); err != nil {
		t.Fatalf("read overdue history row: %v", err)
	}
	wantTime := time.Date(2027, time.January, 21, 2, 0, 0, 0, time.UTC)
	if sequence != 3 || fromState != filing.ObligationOpen || toState != filing.ObligationOverdue ||
		cause != "overdue" || actor != "filing_scheduler" || sourceEvent != "" ||
		!recordedAt.Equal(wantTime) {
		t.Fatalf("overdue history = seq %d %s->%s %s/%s/%q at %s",
			sequence, fromState, toState, cause, actor, sourceEvent, recordedAt)
	}
	assertF2bOverdueEvent(t, st, o, wantTime)
}

func assertF2bOverdueEvent(t *testing.T, st *store.Store, o filing.Obligation, wantTime time.Time) {
	t.Helper()
	var id, source, subject, eventType string
	var revision, sequence int
	var eventTime time.Time
	var raw []byte
	if err := st.QueryRow(t.Context(),
		`SELECT event_id, event_type, source, subject, revision, sequence, event_time, data
		 FROM outbox WHERE event_type = $1`,
		filing.EventType(filing.ActionObligationOverdue)).
		Scan(&id, &eventType, &source, &subject, &revision, &sequence, &eventTime, &raw); err != nil {
		t.Fatalf("read overdue event: %v", err)
	}
	if id != "obligation-overdue:"+o.Reference+":2027-01-20" || source != filing.Source ||
		subject != o.RegistrationReference || revision != 1 || sequence != 13 ||
		!eventTime.Equal(wantTime) {
		t.Fatalf("overdue event envelope = %s %s/%s rev=%d seq=%d at %s",
			id, eventType, subject, revision, sequence, eventTime)
	}
	var payload filing.ObligationOverduePayload
	if err := json.Unmarshal(raw, &payload); err != nil {
		t.Fatalf("decode overdue payload: %v", err)
	}
	var marker struct {
		SchemaID      string `json:"schema_id"`
		SchemaVersion int    `json:"schema_version"`
	}
	if err := json.Unmarshal(raw, &marker); err != nil {
		t.Fatalf("decode overdue schema marker: %v", err)
	}
	if payload.Obligation != o.Reference || payload.RegistrationReference != o.RegistrationReference ||
		payload.DueDate != "2027-01-20" || payload.DaysOverdue != 1 ||
		marker.SchemaID != "ObligationOverdue" || marker.SchemaVersion != 1 {
		t.Fatalf("overdue payload = %+v marker=%+v", payload, marker)
	}
}

func TestF2bOverdueLeavesFiledObligationAlone(t *testing.T) {
	t.Parallel()
	st, pack, _ := seedDailyRegistrations(t, 12, "typereg-1")
	c := newDailyTestClock(time.Date(2027, time.January, 15, 2, 0, 0, 0, time.UTC))
	daily := filing.NewDaily(st, pack, c)
	if err := daily.RunOpen(t.Context()); err != nil {
		t.Fatalf("RunOpen: %v", err)
	}
	returns := filing.NewReturnHandler(st, pack, c, f1oTestOptions()...)
	openedReturn := readF2bFirstObligation(t, st)
	returnView := f1iOpenReturn(t, returns, openedReturn.Reference)
	f1iDecodeReturn(t, f1iRequest(t, returns, f1eOwner1(), http.MethodPut,
		f1iDraftPath(returnView.Reference), `{"revision":1,"fields":`+f1jCleanDraft+`}`),
		http.StatusOK)
	submitted := f1lDecodeVersion(t, f1lSubmit(t, returns, f1eOwner1(),
		returnView.Reference, `{}`, "f2b-filed-return"), http.StatusCreated)
	if submitted.State != filing.ReturnStateSubmitted || submitted.Version != 1 {
		t.Fatalf("submitted return version = %+v", submitted)
	}
	filed := readF2bFirstObligation(t, st)
	if filed.State != "filed" || filing.ObligationClockState(filed, "2027-01-21") != "filed" ||
		filed.Revision != 3 {
		t.Fatalf("filed obligation = %s rev %d, clock state must stay filed", filed.State, filed.Revision)
	}
	var filedReturn, firstFiledOn string
	if err := st.QueryRow(t.Context(),
		`SELECT filed_return, first_filed_on FROM obligation WHERE reference = $1`,
		filed.Reference).Scan(&filedReturn, &firstFiledOn); err != nil {
		t.Fatalf("read filed obligation return: %v", err)
	}
	if filedReturn != returnView.Reference || firstFiledOn != "2027-01-15" {
		t.Fatalf("filed obligation return = %s on %s, want %s on 2027-01-15",
			filedReturn, firstFiledOn, returnView.Reference)
	}
	before := readF2bFootprint(t, st)

	c.Set(time.Date(2027, time.January, 21, 2, 0, 0, 0, time.UTC))
	if err := daily.RunOverdue(t.Context()); err != nil {
		t.Fatalf("RunOverdue: %v", err)
	}
	if after := readF2bFootprint(t, st); after != before {
		t.Fatalf("overdue changed filed obligation: before=%+v after=%+v", before, after)
	}
	if got := readF2bFirstObligation(t, st); got.State != "filed" || got.Revision != 3 ||
		got.FiledReturn != returnView.Reference || got.FirstFiledOn != "2027-01-15" {
		t.Fatalf("filed obligation after run = %+v, want filed return %s on 2027-01-15",
			got, returnView.Reference)
	}
}

func TestF2bOverdueUsesStatutoryLocalDayAheadOfUTC(t *testing.T) {
	t.Parallel()
	st, pack, _ := seedDailyRegistrations(t, 12, "typereg-1")
	pack.Timezone = "Etc/GMT-2"
	c := newDailyTestClock(time.Date(2026, time.December, 31, 22, 30, 0, 0, time.UTC))
	daily := filing.NewDaily(st, pack, c)
	if err := daily.RunOpen(t.Context()); err != nil {
		t.Fatalf("RunOpen: %v", err)
	}
	before := readF2bFootprint(t, st)

	c.Set(time.Date(2027, time.January, 20, 21, 59, 0, 0, time.UTC))
	if err := daily.RunOverdue(t.Context()); err != nil {
		t.Fatalf("RunOverdue before local midnight: %v", err)
	}
	if got := readF2bFootprint(t, st); got != before {
		t.Fatalf("overdue before local day 21 changed state: before=%+v after=%+v", before, got)
	}

	c.Set(time.Date(2027, time.January, 20, 22, 0, 0, 0, time.UTC))
	if err := daily.RunOverdue(t.Context()); err != nil {
		t.Fatalf("RunOverdue on local day 21: %v", err)
	}
	after := readF2bFootprint(t, st)
	if after.History != before.History+1 || after.Overdue != before.Overdue+1 {
		t.Fatalf("local day 21 footprint = %+v, before = %+v, want one overdue move and event", after, before)
	}
	if got := readF2bFirstObligation(t, st); got.State != filing.ObligationOverdue {
		t.Fatalf("first obligation = %s, want overdue while UTC is still the 20th", got.State)
	}
}

func TestF2bObligationClockStateAppliesPendingTimeMoves(t *testing.T) {
	t.Parallel()
	base := filing.Obligation{OpensOn: "2027-01-01", EffectiveDueDate: "2027-01-20"}
	cases := []struct {
		name  string
		state string
		due   string
		day   string
		want  string
	}{
		{"scheduled before opening", filing.ObligationScheduled, "2027-01-20", "2026-12-31", filing.ObligationScheduled},
		{"scheduled on opening", filing.ObligationScheduled, "2027-01-20", "2027-01-01", filing.ObligationOpen},
		{"scheduled pending overdue", filing.ObligationScheduled, "2027-01-20", "2027-01-21", filing.ObligationOverdue},
		{"open on due date", filing.ObligationOpen, "2027-01-20", "2027-01-20", filing.ObligationOpen},
		{"open after due date", filing.ObligationOpen, "2027-01-20", "2027-01-21", filing.ObligationOverdue},
		{"overdue stays overdue", filing.ObligationOverdue, "2027-01-20", "2027-01-22", filing.ObligationOverdue},
		{"extension returns overdue to open", filing.ObligationOverdue, "2027-02-20", "2027-01-22", filing.ObligationOpen},
		{"filed stays filed", "filed", "2027-01-20", "2027-01-21", "filed"},
		{"cancelled stays cancelled", "cancelled", "2027-01-20", "2027-01-21", "cancelled"},
		{"waived stays waived", "waived", "2027-01-20", "2027-01-21", "waived"},
		{"escalated stays escalated", "escalated", "2027-01-20", "2027-01-21", "escalated"},
		{"escalated extension returns open", "escalated", "2027-02-20", "2027-01-21", filing.ObligationOpen},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			o := base
			o.State = tc.state
			o.EffectiveDueDate = tc.due
			if got := filing.ObligationClockState(o, tc.day); got != tc.want {
				t.Fatalf("clock state on %s = %s, want %s", tc.day, got, tc.want)
			}
		})
	}
}

func TestF2bConcurrentOverdueRunsMarkOnce(t *testing.T) {
	t.Parallel()
	st, pack, _ := seedDailyRegistrations(t, 12, "typereg-1")
	c := newDailyTestClock(time.Date(2027, time.January, 15, 2, 0, 0, 0, time.UTC))
	daily := filing.NewDaily(st, pack, c)
	if err := daily.RunOpen(t.Context()); err != nil {
		t.Fatalf("RunOpen: %v", err)
	}
	before := readF2bFootprint(t, st)
	c.Set(time.Date(2027, time.January, 21, 2, 0, 0, 0, time.UTC))

	start := make(chan struct{})
	errs := make(chan error, 2)
	var wait sync.WaitGroup
	for range 2 {
		wait.Add(1)
		go func() {
			defer wait.Done()
			<-start
			errs <- daily.RunOverdue(context.Background())
		}()
	}
	close(start)
	wait.Wait()
	close(errs)
	for err := range errs {
		if err != nil {
			t.Fatalf("concurrent RunOverdue: %v", err)
		}
	}
	after := readF2bFootprint(t, st)
	if after.History != before.History+1 || after.Overdue != before.Overdue+1 {
		t.Fatalf("concurrent run footprint = %+v, before = %+v, want one move and one event", after, before)
	}
}

func TestF2bOverdueResumesAfterStoppingHalfwayThroughRegistrations(t *testing.T) {
	t.Parallel()
	st, pack, base := seedDailyRegistrations(t, 12, "typereg-1", "typereg-2", "typereg-3", "typereg-4")
	c := newDailyTestClock(time.Date(2027, time.January, 15, 2, 0, 0, 0, time.UTC))
	daily := filing.NewDaily(st, pack, c)
	if err := daily.RunOpen(t.Context()); err != nil {
		t.Fatalf("RunOpen: %v", err)
	}
	installF2bOverdueFailure(t, base)
	c.Set(time.Date(2027, time.January, 21, 2, 0, 0, 0, time.UTC))
	if err := daily.RunOverdue(t.Context()); err == nil {
		t.Fatal("RunOverdue succeeded despite injected failure")
	}
	assertF2bPartialOverdue(t, st)
	removeF2bOverdueFailure(t, base)

	if err := daily.RunOverdue(t.Context()); err != nil {
		t.Fatalf("resume RunOverdue: %v", err)
	}
	assertF2bAllOverdueOnce(t, st)
}

func installF2bOverdueFailure(t *testing.T, baseURL string) {
	t.Helper()
	conn, err := pgx.Connect(t.Context(), baseURL)
	if err != nil {
		t.Fatalf("connect admin for overdue failure trigger: %v", err)
	}
	t.Cleanup(func() { _ = conn.Close(context.Background()) })
	if _, err := conn.Exec(t.Context(),
		`CREATE FUNCTION filing.filing_test_fail_overdue() RETURNS trigger LANGUAGE plpgsql AS $$
		 BEGIN
		     IF NEW.registration_reference = 'typereg-3' AND NEW.state = 'overdue' THEN
		         RAISE EXCEPTION 'injected overdue failure';
		     END IF;
		     RETURN NEW;
		 END
		 $$`); err != nil {
		t.Fatalf("create overdue failure function: %v", err)
	}
	if _, err := conn.Exec(t.Context(),
		`CREATE TRIGGER filing_test_fail_overdue_trigger
		 BEFORE UPDATE ON filing.obligation FOR EACH ROW
		 EXECUTE FUNCTION filing.filing_test_fail_overdue()`); err != nil {
		t.Fatalf("create overdue failure trigger: %v", err)
	}
}

func removeF2bOverdueFailure(t *testing.T, baseURL string) {
	t.Helper()
	conn, err := pgx.Connect(t.Context(), baseURL)
	if err != nil {
		t.Fatalf("connect admin to drop overdue failure trigger: %v", err)
	}
	defer func() { _ = conn.Close(context.Background()) }()
	if _, err := conn.Exec(t.Context(),
		`DROP TRIGGER filing_test_fail_overdue_trigger ON filing.obligation`); err != nil {
		t.Fatalf("drop overdue failure trigger: %v", err)
	}
	if _, err := conn.Exec(t.Context(),
		`DROP FUNCTION filing.filing_test_fail_overdue()`); err != nil {
		t.Fatalf("drop overdue failure function: %v", err)
	}
}

func assertF2bPartialOverdue(t *testing.T, st *store.Store) {
	t.Helper()
	want := map[string]string{
		"typereg-1": filing.ObligationOverdue,
		"typereg-2": filing.ObligationOverdue,
		"typereg-3": filing.ObligationOpen,
		"typereg-4": filing.ObligationOpen,
	}
	for ref, state := range want {
		if got := f2bFirstState(t, st, ref); got != state {
			t.Fatalf("%s first obligation state after crash = %s, want %s", ref, got, state)
		}
	}
}

func f2bFirstState(t *testing.T, st *store.Store, ref string) string {
	t.Helper()
	var state string
	if err := st.QueryRow(t.Context(),
		`SELECT state FROM obligation WHERE registration_reference = $1
		 ORDER BY period_start LIMIT 1`, ref).Scan(&state); err != nil {
		t.Fatalf("read first obligation state for %s: %v", ref, err)
	}
	return state
}

func assertF2bAllOverdueOnce(t *testing.T, st *store.Store) {
	t.Helper()
	var overdue, history, events int
	if err := st.QueryRow(t.Context(),
		`SELECT (SELECT count(*) FROM obligation WHERE state = $1),
		        (SELECT count(*) FROM obligation_history h
		         JOIN obligation o ON o.reference = h.obligation
		         WHERE h.to_state = $1),
		        (SELECT count(*) FROM outbox WHERE event_type = $2)`,
		filing.ObligationOverdue,
		filing.EventType(filing.ActionObligationOverdue)).
		Scan(&overdue, &history, &events); err != nil {
		t.Fatalf("count overdue rows: %v", err)
	}
	if overdue != 4 || history != 4 || events != 4 {
		t.Fatalf("after resume overdue=%d history=%d events=%d, want 4 each", overdue, history, events)
	}
	var progress int64
	var completed bool
	if err := st.QueryRow(t.Context(),
		`SELECT progress, completed_at IS NOT NULL FROM job_run
		 WHERE job = $1 AND scope = 'all'`, filing.JobOverdue).
		Scan(&progress, &completed); err != nil {
		t.Fatalf("read overdue job run: %v", err)
	}
	if progress != 4 || !completed {
		t.Fatalf("overdue job run progress=%d completed=%v, want 4 and completed", progress, completed)
	}
}

func TestF2bOverdueRollsBackFailuresWithoutChangingState(t *testing.T) {
	t.Parallel()
	st, pack, base := seedDailyRegistrations(t, 12, "typereg-1")
	c := newDailyTestClock(time.Date(2027, time.January, 15, 2, 0, 0, 0, time.UTC))
	daily := filing.NewDaily(st, pack, c)
	if err := daily.RunOpen(t.Context()); err != nil {
		t.Fatalf("RunOpen: %v", err)
	}
	execAdmin(t, base,
		`UPDATE filing.obligation SET effective_due_date = '2020-02-30'
		 WHERE period_start = '2026-12-15'`)
	before := readF2bFootprint(t, st)
	c.Set(time.Date(2027, time.January, 21, 2, 0, 0, 0, time.UTC))
	err := daily.RunOverdue(t.Context())
	if err == nil || !strings.Contains(err.Error(), "overdue due date") {
		t.Fatalf("RunOverdue with invalid due date = %v, want parse error", err)
	}
	assertF2bUnchangedOpen(t, st, before)
	execAdmin(t, base,
		`UPDATE filing.obligation SET effective_due_date = '2027-01-20'
		 WHERE period_start = '2026-12-15'`)

	for _, tc := range []struct {
		name    string
		revoke  string
		restore string
	}{
		{"registration view read",
			`REVOKE SELECT ON filing.registration_view FROM civiclevy_filing_runtime`,
			`GRANT SELECT ON filing.registration_view TO civiclevy_filing_runtime`},
		{"history read",
			`REVOKE SELECT ON filing.obligation_history FROM civiclevy_filing_runtime`,
			`GRANT SELECT ON filing.obligation_history TO civiclevy_filing_runtime`},
	} {
		before = readF2bFootprint(t, st)
		execAdmin(t, base, tc.revoke)
		if err := daily.RunOverdue(t.Context()); err == nil {
			t.Fatalf("RunOverdue succeeded without %s access", tc.name)
		}
		execAdmin(t, base, tc.restore)
		assertF2bUnchangedOpen(t, st, before)
	}
}

func assertF2bUnchangedOpen(t *testing.T, st *store.Store, before f2bFootprint) {
	t.Helper()
	o := readF2bFirstObligation(t, st)
	if o.State != filing.ObligationOpen || o.Revision != 2 {
		t.Fatalf("failed run changed obligation to %s rev %d, want open rev 2", o.State, o.Revision)
	}
	if after := readF2bFootprint(t, st); after != before {
		t.Fatalf("failed run changed state: before=%+v after=%+v", before, after)
	}
}

func TestF2bDailyRejectsMissingDependenciesAndInvalidPack(t *testing.T) {
	t.Parallel()
	var nilDaily *filing.Daily
	if err := nilDaily.RunOverdue(t.Context()); err == nil || !strings.Contains(err.Error(), "store unavailable") {
		t.Fatalf("nil daily RunOverdue error = %v, want store unavailable", err)
	}
	st, pack, base := seedDailyRegistrations(t, 12, "typereg-1")
	execAdmin(t, base, `REVOKE SELECT ON filing.obligation FROM civiclevy_filing_runtime`)
	if err := filing.NewDaily(st, pack,
		newDailyTestClock(time.Date(2027, time.January, 21, 2, 0, 0, 0, time.UTC))).RunOverdue(t.Context()); err == nil {
		t.Fatal("RunOverdue succeeded without obligation read access")
	}
	execAdmin(t, base, `GRANT SELECT ON filing.obligation TO civiclevy_filing_runtime`)
	badPack := f1dReferencePack(t)
	badPack.Timezone = "Not/AZone"
	if err := filing.NewDaily(st, badPack, newDailyTestClock(inboxInstant)).RunOverdue(t.Context()); err == nil {
		t.Fatal("RunOverdue with invalid pack zone succeeded")
	}
}
