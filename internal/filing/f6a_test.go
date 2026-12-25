package filing_test

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/filing"
	"github.com/mtjikuzu/civiclevy/internal/store"
)

type f6aFootprint struct {
	Obligations      int
	History          int
	Events           int
	Escalated        int
	EscalatedHistory int
	EscalatedEvents  int
}

func readF6aFootprint(t *testing.T, st *store.Store) f6aFootprint {
	t.Helper()
	var out f6aFootprint
	if err := st.QueryRow(t.Context(),
		`SELECT (SELECT count(*) FROM obligation),
		        (SELECT count(*) FROM obligation_history),
		        (SELECT count(*) FROM outbox),
		        (SELECT count(*) FROM obligation WHERE state = $1),
		        (SELECT count(*) FROM obligation_history WHERE to_state = $1),
		        (SELECT count(*) FROM outbox WHERE event_type = $2)`,
		filing.ObligationEscalated,
		filing.EventType(filing.ActionObligationEscalated)).
		Scan(&out.Obligations, &out.History, &out.Events, &out.Escalated,
			&out.EscalatedHistory, &out.EscalatedEvents); err != nil {
		t.Fatalf("read escalation footprint: %v", err)
	}
	return out
}

type f6aObligation struct {
	Reference             string
	RegistrationReference string
	ReturnType            string
	EffectiveDueDate      string
	State                 string
	EscalatedOn           string
	Revision              int
}

func readF6aFirstObligation(t *testing.T, st *store.Store, ref string) f6aObligation {
	t.Helper()
	var o f6aObligation
	if err := st.QueryRow(t.Context(),
		`SELECT reference, registration_reference, return_type, effective_due_date,
		        state, escalated_on, revision
		 FROM obligation WHERE registration_reference = $1
		 ORDER BY period_start LIMIT 1`, ref).
		Scan(&o.Reference, &o.RegistrationReference, &o.ReturnType,
			&o.EffectiveDueDate, &o.State, &o.EscalatedOn, &o.Revision); err != nil {
		t.Fatalf("read first obligation for %s: %v", ref, err)
	}
	return o
}

func setF6aSegments(t *testing.T, st *store.Store, pack *countrypack.Pack,
	segments map[string]string,
) {
	t.Helper()
	c := newDailyTestClock(inboxInstant)
	reader := &fakeSnapshotReader{responses: map[string]snapshotResponse{}}
	projector := filing.NewViewProjector(reader, c, pack)
	inbox := filing.NewInbox(st, c, filing.WithInboxApply(projector.Apply))
	receiver := filing.NewViewReceiver(inbox)
	for ref, segment := range segments {
		event := assignmentEvent(t, "evt-f6a-segment-"+ref, filing.EventTypeOfficeAssigned,
			map[string]any{
				"target": ref, "taxpayer_reference": "", "office": "B",
				"segment": segment, "effective_date": "2026-12-15",
			})
		if err := receiver.Receive(t.Context(), filing.Destination, event); err != nil {
			t.Fatalf("receive segment %s for %s: %v", segment, ref, err)
		}
	}
}

func seedF6aOpenOverdue(t *testing.T, c *dailyTestClock, daily *filing.Daily) {
	t.Helper()
	c.Set(time.Date(2027, time.January, 15, 2, 0, 0, 0, time.UTC))
	if err := daily.RunOpen(t.Context()); err != nil {
		t.Fatalf("RunOpen: %v", err)
	}
	c.Set(time.Date(2027, time.January, 21, 2, 0, 0, 0, time.UTC))
	if err := daily.RunOverdue(t.Context()); err != nil {
		t.Fatalf("RunOverdue: %v", err)
	}
}

func assertF6aEscalatedHistoryAndEvent(t *testing.T, st *store.Store,
	o f6aObligation, wantDays int, wantTime time.Time,
) {
	t.Helper()
	var fromState, toState, cause, actor, sourceEvent string
	var sequence int
	var recordedAt time.Time
	if err := st.QueryRow(t.Context(),
		`SELECT sequence, from_state, to_state, cause, actor, source_event, recorded_at
		 FROM obligation_history WHERE obligation = $1 AND to_state = $2`,
		o.Reference, filing.ObligationEscalated).
		Scan(&sequence, &fromState, &toState, &cause, &actor, &sourceEvent, &recordedAt); err != nil {
		t.Fatalf("read escalation history row: %v", err)
	}
	if sequence != 4 || fromState != filing.ObligationOverdue || toState != filing.ObligationEscalated ||
		cause != "escalated" || actor != "filing_scheduler" || sourceEvent != "" ||
		!recordedAt.Equal(wantTime) {
		t.Fatalf("escalation history = seq %d %s->%s %s/%s/%q at %s",
			sequence, fromState, toState, cause, actor, sourceEvent, recordedAt)
	}
	var viewRevision int
	if err := st.QueryRow(t.Context(),
		`SELECT revision FROM registration_view WHERE registration_reference = $1`,
		o.RegistrationReference).Scan(&viewRevision); err != nil {
		t.Fatalf("read registration revision: %v", err)
	}
	var id, source, subject, eventType string
	var revision, eventSequence int
	var eventTime time.Time
	var raw []byte
	if err := st.QueryRow(t.Context(),
		`SELECT event_id, event_type, source, subject, revision, sequence, event_time, data
		 FROM outbox WHERE event_type = $1`,
		filing.EventType(filing.ActionObligationEscalated)).
		Scan(&id, &eventType, &source, &subject, &revision, &eventSequence, &eventTime, &raw); err != nil {
		t.Fatalf("read escalation event: %v", err)
	}
	var eventCount int
	if err := st.QueryRow(t.Context(),
		`SELECT count(*) FROM outbox WHERE subject = $1 AND revision = $2`,
		o.RegistrationReference, revision).Scan(&eventCount); err != nil {
		t.Fatalf("count escalation revision events: %v", err)
	}
	if id != "obligation-escalated:"+o.Reference+":2027-01-20" ||
		source != filing.Source || subject != o.RegistrationReference ||
		revision != viewRevision || eventSequence < 1 || eventSequence != eventCount ||
		!eventTime.Equal(wantTime) {
		t.Fatalf("escalation event envelope = %s %s/%s rev=%d seq=%d at %s (view rev %d, %d events)",
			id, eventType, subject, revision, eventSequence, eventTime, viewRevision, eventCount)
	}
	var payload filing.ObligationEscalatedPayload
	if err := json.Unmarshal(raw, &payload); err != nil {
		t.Fatalf("decode escalation payload: %v", err)
	}
	var marker struct {
		SchemaID      string `json:"schema_id"`
		SchemaVersion int    `json:"schema_version"`
	}
	if err := json.Unmarshal(raw, &marker); err != nil {
		t.Fatalf("decode escalation schema marker: %v", err)
	}
	if payload.Obligation != o.Reference ||
		payload.RegistrationReference != o.RegistrationReference ||
		payload.DueDate != "2027-01-20" || payload.DaysOverdue != wantDays ||
		marker.SchemaID != "ObligationEscalated" || marker.SchemaVersion != 1 {
		t.Fatalf("escalation payload = %+v marker=%+v", payload, marker)
	}
}

func TestF6aEscalatesObligationOnDay91WithOneHistoryRowAndEvent(t *testing.T) {
	t.Parallel()
	st, pack, _ := seedDailyRegistrations(t, 12, "typereg-1")
	setF6aSegments(t, st, pack, map[string]string{"typereg-1": "small"})
	c := newDailyTestClock(time.Date(2027, time.January, 15, 2, 0, 0, 0, time.UTC))
	daily := filing.NewDaily(st, pack, c)
	seedF6aOpenOverdue(t, c, daily)
	overdue := readF6aFirstObligation(t, st, "typereg-1")
	if overdue.State != filing.ObligationOverdue || overdue.Revision != 3 {
		t.Fatalf("overdue obligation = %s rev %d, want overdue rev 3", overdue.State, overdue.Revision)
	}

	c.Set(time.Date(2027, time.April, 20, 2, 0, 0, 0, time.UTC))
	before := readF6aFootprint(t, st)
	if err := daily.RunEscalation(t.Context()); err != nil {
		t.Fatalf("RunEscalation on day 90: %v", err)
	}
	if got := readF6aFootprint(t, st); got != before {
		t.Fatalf("day 90 RunEscalation changed state: got=%+v want=%+v", got, before)
	}
	if got := readF6aFirstObligation(t, st, "typereg-1"); got.State != filing.ObligationOverdue ||
		got.EscalatedOn != "" || got.Revision != 3 {
		t.Fatalf("obligation on day 90 = %+v, want overdue rev 3", got)
	}

	wantTime := time.Date(2027, time.April, 21, 2, 0, 0, 0, time.UTC)
	c.Set(wantTime)
	if err := daily.RunEscalation(t.Context()); err != nil {
		t.Fatalf("RunEscalation on day 91: %v", err)
	}
	after := readF6aFootprint(t, st)
	want := before
	want.History++
	want.Events++
	want.Escalated = 1
	want.EscalatedHistory = 1
	want.EscalatedEvents = 1
	if after != want {
		t.Fatalf("day 91 escalation footprint = %+v, want %+v", after, want)
	}
	escalated := readF6aFirstObligation(t, st, "typereg-1")
	if escalated.State != filing.ObligationEscalated || escalated.EscalatedOn != "2027-04-21" ||
		escalated.Revision != 4 {
		t.Fatalf("escalated obligation = %+v, want escalated on 2027-04-21 rev 4", escalated)
	}
	assertF6aEscalatedHistoryAndEvent(t, st, escalated, 91, wantTime)

	if err := daily.RunEscalation(t.Context()); err != nil {
		t.Fatalf("repeat RunEscalation: %v", err)
	}
	if got := readF6aFootprint(t, st); got != after {
		t.Fatalf("repeat RunEscalation changed state: got=%+v want=%+v", got, after)
	}
	c.Set(wantTime.AddDate(0, 0, 1))
	if err := daily.RunEscalation(t.Context()); err != nil {
		t.Fatalf("next-day RunEscalation: %v", err)
	}
	if got := readF6aFootprint(t, st); got != after {
		t.Fatalf("next-day RunEscalation changed state: got=%+v want=%+v", got, after)
	}
}

func TestF6aEscalatesLargeSegmentAtThirtyOneDaysButNotSmall(t *testing.T) {
	t.Parallel()
	st, pack, _ := seedDailyRegistrations(t, 12, "typereg-large", "typereg-small")
	pack.Filing.NonFilers.EscalationDays.BySegment = map[string]int{countrypack.SizeLarge: 30}
	setF6aSegments(t, st, pack, map[string]string{"typereg-small": "small"})
	c := newDailyTestClock(time.Date(2027, time.January, 15, 2, 0, 0, 0, time.UTC))
	daily := filing.NewDaily(st, pack, c)
	seedF6aOpenOverdue(t, c, daily)
	before := readF6aFootprint(t, st)
	wantTime := time.Date(2027, time.February, 20, 2, 0, 0, 0, time.UTC)
	c.Set(wantTime)
	if err := daily.RunEscalation(t.Context()); err != nil {
		t.Fatalf("RunEscalation on day 31: %v", err)
	}
	after := readF6aFootprint(t, st)
	want := before
	want.History++
	want.Events++
	want.Escalated = 1
	want.EscalatedHistory = 1
	want.EscalatedEvents = 1
	if after != want {
		t.Fatalf("large-segment escalation footprint = %+v, want %+v", after, want)
	}
	large := readF6aFirstObligation(t, st, "typereg-large")
	if large.State != filing.ObligationEscalated || large.EscalatedOn != "2027-02-20" ||
		large.Revision != 4 {
		t.Fatalf("large obligation = %+v, want escalated on 2027-02-20 rev 4", large)
	}
	assertF6aEscalatedHistoryAndEvent(t, st, large, 31, wantTime)
	small := readF6aFirstObligation(t, st, "typereg-small")
	if small.State != filing.ObligationOverdue || small.EscalatedOn != "" || small.Revision != 3 {
		t.Fatalf("small obligation = %+v, want overdue rev 3", small)
	}
}

func TestF6aFiledReturnOnDay90StopsEscalation(t *testing.T) {
	t.Parallel()
	st, pack, _ := seedDailyRegistrations(t, 12, "typereg-1")
	setF6aSegments(t, st, pack, map[string]string{"typereg-1": "small"})
	c := newDailyTestClock(time.Date(2027, time.January, 15, 2, 0, 0, 0, time.UTC))
	daily := filing.NewDaily(st, pack, c)
	seedF6aOpenOverdue(t, c, daily)

	c.Set(time.Date(2027, time.April, 20, 2, 0, 0, 0, time.UTC))
	returns := filing.NewReturnHandler(st, pack, c, f1oTestOptions()...)
	openedReturn := readF2bFirstObligation(t, st)
	returnView := f1iOpenReturn(t, returns, openedReturn.Reference)
	f1iDecodeReturn(t, f1iRequest(t, returns, f1eOwner1(), http.MethodPut,
		f1iDraftPath(returnView.Reference), `{"revision":1,"fields":`+f1jCleanDraft+`}`),
		http.StatusOK)
	submitted := f1lDecodeVersion(t, f1lSubmit(t, returns, f1eOwner1(),
		returnView.Reference, `{}`, "f6a-filed-return"), http.StatusCreated)
	if submitted.State != filing.ReturnStateSubmitted || submitted.Version != 1 {
		t.Fatalf("submitted return version = %+v", submitted)
	}
	filed := readF6aFirstObligation(t, st, "typereg-1")
	if filed.State != "filed" || filed.Revision != 4 {
		t.Fatalf("filed obligation = %+v, want filed rev 4", filed)
	}
	before := readF6aFootprint(t, st)
	c.Set(time.Date(2027, time.April, 21, 2, 0, 0, 0, time.UTC))
	if err := daily.RunEscalation(t.Context()); err != nil {
		t.Fatalf("RunEscalation after filing: %v", err)
	}
	if got := readF6aFootprint(t, st); got != before {
		t.Fatalf("escalation changed filed obligation: before=%+v after=%+v", before, got)
	}
	if got := readF6aFirstObligation(t, st, "typereg-1"); got.State != "filed" ||
		got.EscalatedOn != "" || got.Revision != 4 {
		t.Fatalf("filed obligation after escalation run = %+v, want filed rev 4", got)
	}
}

func TestF6aApprovedExtensionStopsEscalation(t *testing.T) {
	t.Parallel()
	f := newF2gFixture(t)
	f.seedObligation(f2fOpenObligation())
	created := f.propose()
	decodeF2fView(t, f.decide(f1eCheckerA(), created.Reference, `{"decision":"approve","revision":1}`),
		http.StatusOK)
	f.clock.Set(time.Date(2027, time.February, 20, 2, 0, 0, 0, time.UTC))
	daily := filing.NewDaily(f.st, f.pack, f.clock)
	if err := daily.RunOverdue(t.Context()); err != nil {
		t.Fatalf("RunOverdue after extension: %v", err)
	}
	overdue := readF6aFirstObligation(t, f.st, "typereg-a")
	if overdue.EffectiveDueDate != "2027-02-19" ||
		overdue.State != filing.ObligationOverdue || overdue.Revision != 3 {
		t.Fatalf("extended obligation overdue = %+v, want due 2027-02-19 overdue rev 3", overdue)
	}
	before := readF6aFootprint(t, f.st)
	f.clock.Set(time.Date(2027, time.April, 21, 2, 0, 0, 0, time.UTC))
	if err := daily.RunEscalation(t.Context()); err != nil {
		t.Fatalf("RunEscalation after extension: %v", err)
	}
	if got := readF6aFootprint(t, f.st); got != before {
		t.Fatalf("extension did not stop escalation: before=%+v after=%+v", before, got)
	}
	if got := readF6aFirstObligation(t, f.st, "typereg-a"); got.State != filing.ObligationOverdue ||
		got.Revision != 3 {
		t.Fatalf("extended obligation after escalation run = %+v, want overdue rev 3", got)
	}
}

func TestF6aEscalationRollsBackFailuresWithoutChangingState(t *testing.T) {
	t.Parallel()
	st, pack, base := seedDailyRegistrations(t, 12, "typereg-1")
	setF6aSegments(t, st, pack, map[string]string{"typereg-1": "small"})
	c := newDailyTestClock(time.Date(2027, time.January, 15, 2, 0, 0, 0, time.UTC))
	daily := filing.NewDaily(st, pack, c)
	seedF6aOpenOverdue(t, c, daily)
	c.Set(time.Date(2027, time.April, 21, 2, 0, 0, 0, time.UTC))
	before := readF6aFootprint(t, st)

	execAdmin(t, base, `UPDATE filing.obligation SET effective_due_date = '2020-02-30' WHERE state = 'overdue'`)
	assertF6aEscalationError(t, st, before, daily, "invalid due date", "due date")
	execAdmin(t, base, `UPDATE filing.obligation SET effective_due_date = '2027-01-20' WHERE state = 'overdue'`)

	pack.Filing.NonFilers.EscalationDays.Default = 0
	assertF6aEscalationError(t, st, before, daily, "invalid escalation days", "escalation days")
	pack.Filing.NonFilers.EscalationDays.Default = 90

	assertF6aPermissionRefusals(t, st, base, daily, before)
	assertF6aInjectedFailureRefusal(t, st, base, daily, before)
	execAdmin(t, base,
		`UPDATE filing.registration_view SET tax_type = '' WHERE registration_reference = 'typereg-1'`)

	if err := daily.RunEscalation(t.Context()); err != nil {
		t.Fatalf("resume RunEscalation: %v", err)
	}
	assertF6aResumedEscalation(t, st, before)
}

func assertF6aUnchangedOverdue(t *testing.T, st *store.Store, before f6aFootprint, label string) {
	t.Helper()
	if got := readF6aFootprint(t, st); got != before {
		t.Fatalf("%s changed state: before=%+v after=%+v", label, before, got)
	}
	got := readF6aFirstObligation(t, st, "typereg-1")
	if got.State != filing.ObligationOverdue || got.EscalatedOn != "" || got.Revision != 3 {
		t.Fatalf("%s changed obligation to %+v", label, got)
	}
}

func assertF6aEscalationError(t *testing.T, st *store.Store, before f6aFootprint,
	daily *filing.Daily, label, want string,
) {
	t.Helper()
	requireF6aEscalationError(t, daily, label, want)
	assertF6aUnchangedOverdue(t, st, before, label+" run")
}

func requireF6aEscalationError(t *testing.T, daily *filing.Daily, label, want string) {
	t.Helper()
	err := daily.RunEscalation(t.Context())
	if err == nil || !strings.Contains(err.Error(), want) {
		t.Fatalf("RunEscalation with %s = %v, want %q", label, err, want)
	}
}

func assertF6aPermissionRefusals(t *testing.T, st *store.Store, base string,
	daily *filing.Daily, before f6aFootprint,
) {
	t.Helper()
	for _, tc := range []struct {
		name    string
		revoke  string
		restore string
		want    string
	}{
		{"page read",
			`REVOKE SELECT ON filing.obligation FROM civiclevy_filing_runtime`,
			`GRANT SELECT ON filing.obligation TO civiclevy_filing_runtime`,
			"iterate registration references"},
		{"registration view read",
			`REVOKE SELECT ON filing.registration_view FROM civiclevy_filing_runtime`,
			`GRANT SELECT ON filing.registration_view TO civiclevy_filing_runtime`,
			"permission denied"},
		{"history insert",
			`REVOKE INSERT ON filing.obligation_history FROM civiclevy_filing_runtime`,
			`GRANT INSERT ON filing.obligation_history TO civiclevy_filing_runtime`,
			"append obligation history"},
		{"outbox sequence read",
			`REVOKE SELECT ON filing.outbox FROM civiclevy_filing_runtime`,
			`GRANT SELECT ON filing.outbox TO civiclevy_filing_runtime`,
			"next obligation event sequence"},
		{"outbox append",
			`REVOKE INSERT ON filing.outbox FROM civiclevy_filing_runtime`,
			`GRANT INSERT ON filing.outbox TO civiclevy_filing_runtime`,
			"append obligation_escalated"},
	} {
		execAdmin(t, base, tc.revoke)
		requireF6aEscalationError(t, daily, tc.name+" revoked", tc.want)
		execAdmin(t, base, tc.restore)
		assertF6aUnchangedOverdue(t, st, before, tc.name+" refusal")
	}
}

func assertF6aInjectedFailureRefusal(t *testing.T, st *store.Store, base string,
	daily *filing.Daily, before f6aFootprint,
) {
	t.Helper()
	execAdmin(t, base, `CREATE FUNCTION filing.filing_test_fail_escalation() RETURNS trigger
		LANGUAGE plpgsql AS $$
		BEGIN
			IF NEW.state = 'escalated' THEN
				RAISE EXCEPTION 'injected escalation failure';
			END IF;
			RETURN NEW;
		END
		$$`)
	execAdmin(t, base, `CREATE TRIGGER filing_test_fail_escalation_trigger
		BEFORE UPDATE ON filing.obligation FOR EACH ROW
		EXECUTE FUNCTION filing.filing_test_fail_escalation()`)
	assertF6aEscalationError(t, st, before, daily, "injected failure",
		"injected escalation failure")
	execAdmin(t, base, `DROP TRIGGER filing_test_fail_escalation_trigger ON filing.obligation`)
	execAdmin(t, base, `DROP FUNCTION filing.filing_test_fail_escalation()`)
}

func assertF6aResumedEscalation(t *testing.T, st *store.Store, before f6aFootprint) {
	t.Helper()
	after := readF6aFootprint(t, st)
	want := before
	want.History++
	want.Events++
	want.Escalated = 1
	want.EscalatedHistory = 1
	want.EscalatedEvents = 1
	if after != want {
		t.Fatalf("resumed escalation footprint = %+v, want %+v", after, want)
	}
	if got := readF6aFirstObligation(t, st, "typereg-1"); got.State != filing.ObligationEscalated {
		t.Fatalf("resumed obligation = %+v, want escalated", got)
	}
	var progress int64
	var completed bool
	if err := st.QueryRow(t.Context(),
		`SELECT progress, completed_at IS NOT NULL FROM job_run
		 WHERE job = $1 AND scope = 'all'`, filing.JobEscalation).
		Scan(&progress, &completed); err != nil {
		t.Fatalf("read escalation job run: %v", err)
	}
	if progress != 1 || !completed {
		t.Fatalf("escalation job run progress=%d completed=%v, want 1 and completed",
			progress, completed)
	}
}

func TestF6aClockMovesOverdueToEscalatedByPolicy(t *testing.T) {
	t.Parallel()
	base := filing.Obligation{
		OpensOn: "2027-01-01", EffectiveDueDate: "2027-01-20",
		State: filing.ObligationOverdue,
	}
	cases := []struct {
		name      string
		day       string
		threshold int
		want      string
	}{
		{"day 90 stays overdue", "2027-04-20", 90, filing.ObligationOverdue},
		{"day 91 escalates", "2027-04-21", 90, filing.ObligationEscalated},
		{"day 31 at 30 escalates", "2027-02-20", 30, filing.ObligationEscalated},
		{"day 30 at 30 stays overdue", "2027-02-19", 30, filing.ObligationOverdue},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if got := filing.ObligationClockState(base, tc.day, tc.threshold); got != tc.want {
				t.Fatalf("ObligationClockState(%s, %d) = %s, want %s",
					tc.day, tc.threshold, got, tc.want)
			}
			clock, err := filing.ClockObligation(base, tc.day, tc.threshold)
			if err != nil {
				t.Fatalf("ClockObligation: %v", err)
			}
			if clock.State != tc.want || clock.DaysOverdue == nil {
				t.Fatalf("ClockObligation(%s, %d) = %+v, want %s", tc.day, tc.threshold, clock, tc.want)
			}
		})
	}
}
