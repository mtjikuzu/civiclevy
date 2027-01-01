package filing_test

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"reflect"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/auth"
	"github.com/mtjikuzu/civiclevy/internal/clock"
	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/domain"
	"github.com/mtjikuzu/civiclevy/internal/filing"
	"github.com/mtjikuzu/civiclevy/internal/store"
)

const (
	f1xHandoffBase  = "/api/v1/liability-handoffs/"
	f1xReasonClosed = "account_closed"
	f1xReasonOther  = "closed_period"
	f1xJournal      = "JRN-000001"
)

func f1xRefusal(t *testing.T, handoffRef, reason string) filing.LiabilityHandoffRefused {
	t.Helper()
	payload, err := filing.BuildLiabilityHandoffRefused(handoffRef, reason)
	if err != nil {
		t.Fatalf("build refusal: %v", err)
	}
	return payload
}

func f1xRefusalEvent(t *testing.T, id string, payload filing.LiabilityHandoffRefused,
	at time.Time,
) filing.Event {
	t.Helper()
	return filing.Event{
		ID: id, Source: filing.AccountingSource,
		Type:    filing.EventTypeLiabilityHandoffRefused,
		Subject: payload.HandoffReference, Time: at, Data: mustJSON(t, payload),
	}
}

func f1xInbox(st *store.Store) *filing.Inbox {
	return filing.NewInbox(st, f1iClock(),
		filing.WithInboxApply(filing.NewHandoffRefusals().Apply))
}

func f1xReceiveRefusal(t *testing.T, inbox *filing.Inbox, id, handoffRef string) {
	t.Helper()
	event := f1xRefusalEvent(t, id, f1xRefusal(t, handoffRef, f1xReasonClosed), f1iInstant.Add(time.Second))
	if err := inbox.Receive(t.Context(), filing.Destination, event); err != nil {
		t.Fatalf("receive refusal %s: %v", id, err)
	}
}

func f1xHandler(st *store.Store, pack *countrypack.Pack, at time.Time) http.Handler {
	return filing.NewHandoffHandler(st, pack, clock.NewFixedClock(at))
}

func f1xCall(t *testing.T, handler http.Handler, actor auth.Principal,
	method, target string,
) *httptest.ResponseRecorder {
	t.Helper()
	return f1iRequest(t, handler, actor, method, target, "")
}

func f1xRetryPath(handoffRef string) string {
	return f1xHandoffBase + handoffRef + "/retry"
}

func f1xDecodeView(t *testing.T, rec *httptest.ResponseRecorder) filing.LiabilityHandoffView {
	t.Helper()
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want %d; body=%s", rec.Code, http.StatusOK, rec.Body.String())
	}
	if got := rec.Header().Get("Content-Type"); got != "application/json" {
		t.Fatalf("Content-Type = %q, want application/json", got)
	}
	var view filing.LiabilityHandoffView
	if err := json.Unmarshal(rec.Body.Bytes(), &view); err != nil {
		t.Fatalf("decode handoff view: %v; body=%s", err, rec.Body.String())
	}
	return view
}

type f1xHandoffRow struct {
	state       string
	reason      string
	journal     string
	attempts    int
	revision    int
	requestedAt time.Time
}

func f1xLoadHandoff(t *testing.T, st *store.Store, handoffRef string) f1xHandoffRow {
	t.Helper()
	var row f1xHandoffRow
	if err := st.QueryRow(t.Context(), `SELECT state, refusal_reason, journal_reference,
		attempts, revision, requested_at FROM liability_handoff WHERE reference = $1`,
		handoffRef).Scan(&row.state, &row.reason, &row.journal, &row.attempts,
		&row.revision, &row.requestedAt); err != nil {
		t.Fatalf("read handoff %s: %v", handoffRef, err)
	}
	row.requestedAt = row.requestedAt.UTC()
	return row
}

func f1xVersionRow(t *testing.T, st *store.Store, returnRef string) (string, int, int) {
	t.Helper()
	var state string
	var revision int
	if err := st.QueryRow(t.Context(),
		`SELECT state, revision FROM return_version WHERE "return" = $1 AND version_no = 1`,
		returnRef).Scan(&state, &revision); err != nil {
		t.Fatalf("read version state: %v", err)
	}
	history := int(f1sCount(t, st,
		`SELECT count(*) FROM return_version_history WHERE "return" = $1`, returnRef))
	return state, revision, history
}

func f1xNoticeSequence(t *testing.T, st *store.Store) string {
	t.Helper()
	var sequence string
	if err := st.QueryRow(t.Context(),
		`SELECT last_value::text || ':' || is_called::text FROM filing_notice_number_seq`).
		Scan(&sequence); err != nil {
		t.Fatalf("read notice sequence: %v", err)
	}
	return sequence
}

type f1xRequestedEvent struct {
	id       string
	subject  string
	revision int
	sequence int
	at       time.Time
	payload  filing.LiabilityHandoffRequested
}

func f1xRequestedEvents(t *testing.T, st *store.Store) []f1xRequestedEvent {
	t.Helper()
	rows, err := st.Query(t.Context(), `SELECT event_id, subject, revision, sequence,
		event_time, data FROM outbox WHERE event_type = $1 ORDER BY id`,
		filing.EventType(filing.ActionLiabilityHandoffRequested))
	if err != nil {
		t.Fatalf("list requested handoff events: %v", err)
	}
	defer rows.Close()
	var events []f1xRequestedEvent
	for rows.Next() {
		var event f1xRequestedEvent
		var data []byte
		if err := rows.Scan(&event.id, &event.subject, &event.revision, &event.sequence,
			&event.at, &data); err != nil {
			t.Fatalf("scan requested handoff event: %v", err)
		}
		event.at = event.at.UTC()
		event.payload, err = filing.ReadLiabilityHandoffRequested(data)
		if err != nil {
			t.Fatalf("decode requested handoff event %s: %v", event.id, err)
		}
		events = append(events, event)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("iterate requested handoff events: %v", err)
	}
	return events
}

func TestF1xRefusalMovesHandoffToRefusedAndReadShowsReasonAndAge(t *testing.T) {
	t.Parallel()
	st, opened, handoffRef, _ := f1uPrepareHandedOver(t)
	pack := f1iPack(t)
	inbox := f1xInbox(st)
	outboxBefore := f1sCount(t, st, `SELECT count(*) FROM outbox`)
	noticesBefore := f1xNoticeSequence(t, st)

	f1xReceiveRefusal(t, inbox, "refuse-f1x-1", handoffRef)
	row := f1xLoadHandoff(t, st, handoffRef)
	if row.state != filing.HandoffStateRefused || row.reason != f1xReasonClosed ||
		row.attempts != 0 || row.journal != "" || row.revision != 2 ||
		!row.requestedAt.Equal(f1iInstant) {
		t.Fatalf("refused handoff row = %+v", row)
	}
	versionState, versionRevision, history := f1xVersionRow(t, st, opened.Reference)
	if versionState != filing.ReturnStateHandedOver || versionRevision != 3 || history != 3 {
		t.Fatalf("version after refusal = %s revision %d history %d", versionState, versionRevision, history)
	}
	if got := f1sCount(t, st, `SELECT count(*) FROM outbox`); got != outboxBefore {
		t.Fatalf("outbox events after refusal = %d, want %d", got, outboxBefore)
	}
	if got := f1xNoticeSequence(t, st); got != noticesBefore {
		t.Fatalf("notice sequence after refusal = %s, want %s", got, noticesBefore)
	}
	if got := f1sCount(t, st,
		`SELECT count(*) FROM outbox WHERE event_type LIKE '%assessment_notice%'`); got != 0 {
		t.Fatalf("assessment notice events after refusal = %d, want 0", got)
	}

	f1xReceiveRefusal(t, inbox, "refuse-f1x-2", handoffRef)
	if got := f1xLoadHandoff(t, st, handoffRef); got != row {
		t.Fatalf("repeated refusal changed handoff: got=%+v want=%+v", got, row)
	}
	if got := f1sCount(t, st, `SELECT count(*) FROM outbox`); got != outboxBefore {
		t.Fatalf("outbox events after repeated refusal = %d, want %d", got, outboxBefore)
	}

	handler := f1xHandler(st, pack, f1iInstant.Add(48*time.Hour))
	view := f1xDecodeView(t, f1xCall(t, handler, f2gSupervisorA(), http.MethodGet,
		f1xHandoffBase+handoffRef))
	want := filing.LiabilityHandoffView{
		Reference: handoffRef, Return: opened.Reference,
		RegistrationReference: f1sRegistration,
		Cause:                 filing.HandoffCauseFirstPosting,
		State:                 filing.HandoffStateRefused,
		RefusalReason:         f1xReasonClosed,
		Attempts:              0, JournalReference: "", Revision: 2,
		RequestedAt: f1iInstant, AgeDays: 2, Stalled: false,
	}
	if view != want {
		t.Fatalf("refused handoff view = %+v, want %+v", view, want)
	}
	returnHandler := filing.NewReturnHandler(st, pack, f1iClock(), f1oTestOptions()...)
	version := f1lDecodeVersion(t, f1iRequest(t, returnHandler, f1eOwner1(), http.MethodGet,
		f1lVersionPath(opened.Reference, 1), ""), http.StatusOK)
	if version.State != filing.ReturnStateHandedOver {
		t.Fatalf("refused handoff version state = %s, want %s",
			version.State, filing.ReturnStateHandedOver)
	}
}

func TestF1xSupervisorRetriesRefusedHandoffWithSameBusinessReferencesAndPosts(t *testing.T) {
	t.Parallel()
	st, opened, handoffRef, businessRef := f1uPrepareHandedOver(t)
	pack := f1iPack(t)
	f1xReceiveRefusal(t, f1xInbox(st), "refuse-f1x-retry", handoffRef)
	original := f1xRequestedEvents(t, st)
	if len(original) != 1 {
		t.Fatalf("requested handoff events before retry = %d, want 1", len(original))
	}

	history := filing.NewHandoffService(st, pack, nil)
	if _, err := history.HandoffRequestForService(t.Context(), "missing"); !errors.Is(err, domain.ErrNotFound) {
		t.Fatalf("unknown handoff = %v", err)
	}
	assertHandoffHistory(t, history, original[0].payload)
	retryAt := f1iInstant.Add(48 * time.Hour)
	handler := f1xHandler(st, pack, retryAt)
	view := f1xDecodeView(t, f1xCall(t, handler, f2gSupervisorA(), http.MethodPost,
		f1xRetryPath(handoffRef)))
	f1xAssertRetriedView(t, view, opened.Reference, handoffRef, retryAt)
	f1xAssertRetryStoredState(t, st, opened.Reference, handoffRef, retryAt)
	events := f1xRequestedEvents(t, st)
	f1xAssertRetryEvents(t, original, events, businessRef, retryAt)
	assertHandoffHistory(t, history, events[1].payload)

	ackAt := retryAt.Add(time.Minute)
	f1xAcknowledgeRetry(t, st, pack, handoffRef, businessRef, ackAt)
	f1xAssertAcknowledgedState(t, st, opened.Reference, handoffRef)
	f1xAssertPostedView(t, st, pack, handoffRef, retryAt, ackAt)
}

func assertHandoffHistory(t *testing.T, history *filing.HandoffService, want filing.LiabilityHandoffRequested) {
	t.Helper()
	data, err := history.HandoffRequestForService(t.Context(), want.HandoffReference)
	if err != nil {
		t.Fatal(err)
	}
	if got, err := filing.ReadLiabilityHandoffRequested(data); err != nil || !reflect.DeepEqual(got, want) {
		t.Fatalf("handoff history = %+v, %v, want %+v", got, err, want)
	}
}

func f1xAssertRetriedView(t *testing.T, view filing.LiabilityHandoffView,
	returnRef, handoffRef string, retryAt time.Time,
) {
	t.Helper()
	want := filing.LiabilityHandoffView{
		Reference: handoffRef, Return: returnRef,
		RegistrationReference: f1sRegistration,
		Cause:                 filing.HandoffCauseFirstPosting,
		State:                 filing.HandoffStateRequested,
		Attempts:              1, JournalReference: "", Revision: 3,
		RequestedAt: retryAt, AgeDays: 0, Stalled: false,
	}
	if view != want {
		t.Fatalf("retried handoff view = %+v, want %+v", view, want)
	}
}

func f1xAssertRetryStoredState(t *testing.T, st *store.Store, returnRef, handoffRef string,
	retryAt time.Time,
) {
	t.Helper()
	row := f1xLoadHandoff(t, st, handoffRef)
	if row.state != filing.HandoffStateRequested || row.reason != "" ||
		row.attempts != 1 || row.revision != 3 || !row.requestedAt.Equal(retryAt) {
		t.Fatalf("retried handoff row = %+v", row)
	}
	versionState, versionRevision, history := f1xVersionRow(t, st, returnRef)
	if versionState != filing.ReturnStateHandedOver || versionRevision != 3 || history != 3 {
		t.Fatalf("version after retry = %s revision %d history %d",
			versionState, versionRevision, history)
	}
}

func f1xAssertRetryEvents(t *testing.T, original, events []f1xRequestedEvent,
	businessRef string, retryAt time.Time,
) {
	t.Helper()
	if len(events) != 2 {
		t.Fatalf("requested handoff events after retry = %d, want 2", len(events))
	}
	if !reflect.DeepEqual(events[0], original[0]) {
		t.Fatalf("original handoff event changed: got=%+v want=%+v", events[0], original[0])
	}
	retried := events[1]
	if retried.id == events[0].id || retried.subject != f1sRegistration ||
		retried.revision != 1 || !retried.at.Equal(retryAt) {
		t.Fatalf("retried handoff envelope = %+v", retried)
	}
	if !reflect.DeepEqual(retried.payload, events[0].payload) {
		t.Fatalf("retried handoff payload changed: got=%+v want=%+v",
			retried.payload, events[0].payload)
	}
	if len(retried.payload.Entries) != 1 ||
		retried.payload.Entries[0].BusinessReference != businessRef {
		t.Fatalf("retried business references = %+v, want %s",
			retried.payload.Entries, businessRef)
	}
}

func f1xAcknowledgeRetry(t *testing.T, st *store.Store, pack *countrypack.Pack,
	handoffRef, businessRef string, ackAt time.Time,
) {
	t.Helper()
	ack := f1uAcknowledgement(t, handoffRef, []string{businessRef}, f1xJournal, ackAt)
	ackInbox := filing.NewInbox(st, clock.NewFixedClock(ackAt),
		filing.WithInboxApply(filing.NewHandoffAcknowledgements(pack).Apply))
	if err := ackInbox.Receive(t.Context(), filing.Destination,
		f1uAcknowledgementEvent(t, "f1x-ack-1", ack, ackAt)); err != nil {
		t.Fatalf("receive acknowledgement after retry: %v", err)
	}
}

func f1xAssertAcknowledgedState(t *testing.T, st *store.Store, returnRef, handoffRef string) {
	t.Helper()
	row := f1xLoadHandoff(t, st, handoffRef)
	if row.state != filing.HandoffStateAcknowledged || row.reason != "" ||
		row.journal != f1xJournal || row.attempts != 1 || row.revision != 4 {
		t.Fatalf("acknowledged handoff row = %+v", row)
	}
	versionState, versionRevision, history := f1xVersionRow(t, st, returnRef)
	if versionState != filing.ReturnStatePosted || versionRevision != 4 || history != 4 {
		t.Fatalf("version after acknowledgement = %s revision %d history %d",
			versionState, versionRevision, history)
	}
}

func f1xAssertPostedView(t *testing.T, st *store.Store, pack *countrypack.Pack,
	handoffRef string, retryAt, ackAt time.Time,
) {
	t.Helper()
	posted := f1xDecodeView(t, f1xCall(t, f1xHandler(st, pack, ackAt.Add(time.Minute)),
		f2gSupervisorA(), http.MethodGet, f1xHandoffBase+handoffRef))
	if posted.State != filing.HandoffStateAcknowledged ||
		posted.JournalReference != f1xJournal || posted.Attempts != 1 ||
		posted.AgeDays != 0 || posted.Stalled || posted.RequestedAt != retryAt {
		t.Fatalf("posted handoff view = %+v", posted)
	}
}

func f1xSupervisorB() auth.Principal {
	return auth.Principal{
		ID: "principal-supervisor-b", Roles: []auth.Role{auth.RoleSupervisor},
		Office: "B", Offices: []auth.Office{"B"}, Segments: []string{"small"},
	}
}

func f1xUnassignedSupervisor() auth.Principal {
	return auth.Principal{
		ID: "principal-supervisor-c", Roles: []auth.Role{auth.RoleSupervisor},
		Office: "C", Offices: []auth.Office{"A"}, Segments: []string{"small"},
	}
}

func TestF1xRetryRequestedHandoffRefused409AndAccessRefusalsChangeNothing(t *testing.T) {
	t.Parallel()
	st, _, handoffRef, _ := f1uPrepareHandedOver(t)
	handler := f1xHandler(st, f1iPack(t), f1iInstant.Add(time.Hour))
	before := f1uSnapshot(t, st)
	requestedPath := f1xHandoffBase + handoffRef
	retryPath := f1xRetryPath(handoffRef)
	cases := []struct {
		name    string
		actor   auth.Principal
		method  string
		target  string
		status  int
		pointer string
		reason  string
	}{
		{"supervisor retry requested", f2gSupervisorA(), http.MethodPost, retryPath,
			http.StatusConflict, "/state", "handoff_not_refused"},
		{"maker retry", f2gMakerA(), http.MethodPost, retryPath,
			http.StatusForbidden, "/roles", string(domain.ReasonRoleMissing)},
		{"checker retry", f1eCheckerA(), http.MethodPost, retryPath,
			http.StatusForbidden, "/roles", string(domain.ReasonRoleMissing)},
		{"applicant retry", f1eOwner1(), http.MethodPost, retryPath,
			http.StatusForbidden, "/roles", string(domain.ReasonRoleMissing)},
		{"other office supervisor retry", f1xSupervisorB(), http.MethodPost, retryPath,
			http.StatusNotFound, "", ""},
		{"missing handoff retry", f2gSupervisorA(), http.MethodPost,
			f1xRetryPath("handoff-missing"), http.StatusNotFound, "", ""},
		{"applicant read", f1eOwner1(), http.MethodGet, requestedPath,
			http.StatusForbidden, "/roles", string(domain.ReasonRoleMissing)},
		{"other office read", f1iCheckerB(), http.MethodGet, requestedPath,
			http.StatusNotFound, "", ""},
		{"missing handoff read", f2gSupervisorA(), http.MethodGet,
			f1xHandoffBase + "handoff-missing", http.StatusNotFound, "", ""},
		{"unassigned office read", f1xUnassignedSupervisor(), http.MethodGet, requestedPath,
			http.StatusForbidden, "/office", string(domain.ReasonOfficeScope)},
		{"unassigned office retry", f1xUnassignedSupervisor(), http.MethodPost, retryPath,
			http.StatusForbidden, "/office", string(domain.ReasonOfficeScope)},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rec := f1xCall(t, handler, tc.actor, tc.method, tc.target)
			f1iAssertProblem(t, rec, tc.status, tc.pointer, tc.reason)
		})
	}
	if after := f1uSnapshot(t, st); after != before {
		t.Fatalf("refused handoff calls changed state: before=%s after=%s", before, after)
	}

	for _, actor := range []auth.Principal{
		f2gSupervisorA(), f1eCheckerA(), f2gMakerA(), f1qAuditorA(),
	} {
		view := f1xDecodeView(t, f1xCall(t, handler, actor, http.MethodGet,
			requestedPath))
		if view.State != filing.HandoffStateRequested || view.Reference != handoffRef {
			t.Fatalf("officer %s read handoff = %+v", actor.ID, view)
		}
	}

	unauthorized := f1iRequestNoPrincipal(t, handler, http.MethodGet, requestedPath, "")
	f1iAssertProblem(t, unauthorized, http.StatusUnauthorized, "", "")
	unauthorizedRetry := f1iRequestNoPrincipal(t, handler, http.MethodPost, retryPath, "")
	f1iAssertProblem(t, unauthorizedRetry, http.StatusUnauthorized, "", "")

	wrongMethod := f1iRequestNoPrincipal(t, handler, http.MethodGet, retryPath, "")
	f1iAssertProblem(t, wrongMethod, http.StatusMethodNotAllowed, "", "")
	if got := wrongMethod.Header().Get("Allow"); got != http.MethodPost {
		t.Fatalf("retry GET Allow = %q, want POST", got)
	}
	wrongGet := f1iRequestNoPrincipal(t, handler, http.MethodPost, requestedPath, "")
	f1iAssertProblem(t, wrongGet, http.StatusMethodNotAllowed, "", "")
	if got := wrongGet.Header().Get("Allow"); got != http.MethodGet {
		t.Fatalf("handoff POST Allow = %q, want GET", got)
	}
	notFound := f1iRequestNoPrincipal(t, handler, http.MethodGet, "/api/v1/unknown", "")
	f1iAssertProblem(t, notFound, http.StatusNotFound, "", "")
}

func TestF1xStalledHandoffUsesPackThresholdAndRefusedIsNotStalled(t *testing.T) {
	t.Parallel()
	st, _, handoffRef, _ := f1uPrepareHandedOver(t)
	pack := f1iPack(t)
	atThreshold := f1xDecodeView(t, f1xCall(t,
		f1xHandler(st, pack, f1iInstant.Add(72*time.Hour)),
		f2gSupervisorA(), http.MethodGet, f1xHandoffBase+handoffRef))
	if atThreshold.AgeDays != 3 || atThreshold.Stalled {
		t.Fatalf("handoff at threshold = age %d stalled %v, want age 3 not stalled",
			atThreshold.AgeDays, atThreshold.Stalled)
	}
	overThreshold := f1xDecodeView(t, f1xCall(t,
		f1xHandler(st, pack, f1iInstant.Add(96*time.Hour)),
		f2gSupervisorA(), http.MethodGet, f1xHandoffBase+handoffRef))
	if overThreshold.AgeDays != 4 || !overThreshold.Stalled {
		t.Fatalf("handoff over threshold = age %d stalled %v, want age 4 stalled",
			overThreshold.AgeDays, overThreshold.Stalled)
	}

	f1xReceiveRefusal(t, f1xInbox(st), "refuse-f1x-stalled", handoffRef)
	refused := f1xDecodeView(t, f1xCall(t,
		f1xHandler(st, pack, f1iInstant.Add(96*time.Hour)),
		f2gSupervisorA(), http.MethodGet, f1xHandoffBase+handoffRef))
	if refused.AgeDays != 4 || refused.Stalled {
		t.Fatalf("refused handoff = age %d stalled %v, want age 4 not stalled",
			refused.AgeDays, refused.Stalled)
	}
}

func TestF1xRetryFailuresRollbackAndServiceGuards(t *testing.T) {
	t.Parallel()
	st, _, handoffRef, _ := f1uPrepareHandedOver(t)
	pack := f1iPack(t)
	f1xReceiveRefusal(t, f1xInbox(st), "refuse-f1x-failures", handoffRef)
	before := f1uSnapshot(t, st)
	broken := *pack
	broken.FractionalDigits = 10
	brokenRec := f1xCall(t, f1xHandler(st, &broken, f1iInstant.Add(time.Hour)),
		f2gSupervisorA(), http.MethodPost, f1xRetryPath(handoffRef))
	f1iAssertProblem(t, brokenRec, http.StatusInternalServerError, "", "")
	if after := f1uSnapshot(t, st); after != before {
		t.Fatalf("failed retry changed state: before=%s after=%s", before, after)
	}

	missing := f1xCall(t, f1xHandler(st, pack, f1iInstant.Add(time.Hour)),
		f2gSupervisorA(), http.MethodPost, f1xRetryPath("handoff-missing"))
	f1iAssertProblem(t, missing, http.StatusNotFound, "", "")
	if after := f1uSnapshot(t, st); after != before {
		t.Fatalf("missing handoff retry changed state: before=%s after=%s", before, after)
	}

	var nilService *filing.HandoffService
	if _, err := nilService.Get(t.Context(), f2gSupervisorA(), handoffRef); err == nil {
		t.Fatal("nil handoff service read succeeded")
	}
	if _, err := nilService.Retry(t.Context(), f2gSupervisorA(), handoffRef); err == nil {
		t.Fatal("nil handoff service retry succeeded")
	}
	if _, err := filing.NewHandoffService(nil, pack, nil).Get(t.Context(),
		f2gSupervisorA(), handoffRef); err == nil {
		t.Fatal("handoff service without store succeeded")
	}
	if _, err := filing.NewHandoffService(st, nil, nil).Retry(t.Context(),
		f2gSupervisorA(), handoffRef); err == nil {
		t.Fatal("handoff service without pack succeeded")
	}
}

func TestF1xRefusalErrorsAndConflictingReasonsChangeNothing(t *testing.T) {
	t.Parallel()
	st, _, handoffRef, _ := f1uPrepareHandedOver(t)
	inbox := f1xInbox(st)
	before := f1uSnapshot(t, st)
	valid := f1xRefusal(t, handoffRef, f1xReasonClosed)
	cases := []struct {
		name  string
		event filing.Event
		want  error
	}{
		{
			name: "unknown handoff",
			event: f1xRefusalEvent(t, "refuse-unknown",
				f1xRefusal(t, "handoff-missing", f1xReasonClosed), f1iInstant),
		},
		{
			name: "malformed payload",
			event: filing.Event{
				ID: "refuse-malformed", Source: filing.AccountingSource,
				Type:    filing.EventTypeLiabilityHandoffRefused,
				Subject: handoffRef, Time: f1iInstant,
				Data: json.RawMessage(`{"schema_id":"LiabilityHandoffRefused",` +
					`"schema_version":1,"handoff_reference":"` + handoffRef + `"}`),
			},
			want: domain.ErrMalformedPayload,
		},
		{
			name: "unknown version",
			event: filing.Event{
				ID: "refuse-version-99", Source: filing.AccountingSource,
				Type:    filing.EventTypeLiabilityHandoffRefused,
				Subject: handoffRef, Time: f1iInstant,
				Data: json.RawMessage(`{"schema_id":"LiabilityHandoffRefused",` +
					`"schema_version":99,"handoff_reference":"` + handoffRef +
					`","reason":"` + f1xReasonClosed + `"}`),
			},
			want: domain.ErrUnknownVersion,
		},
		{
			name: "wrong source",
			event: func() filing.Event {
				event := f1xRefusalEvent(t, "refuse-wrong-source", valid, f1iInstant)
				event.Source = "urn:civiclevy:registry"
				return event
			}(),
			want: domain.ErrMalformedPayload,
		},
	}
	for _, tc := range cases {
		err := inbox.Receive(t.Context(), filing.Destination, tc.event)
		if err == nil {
			t.Fatalf("%s refusal succeeded, want error", tc.name)
		}
		if tc.want != nil && !errors.Is(err, tc.want) {
			t.Fatalf("%s refusal error = %v, want %v", tc.name, err, tc.want)
		}
		if after := f1uSnapshot(t, st); after != before {
			t.Fatalf("%s refusal changed state: before=%s after=%s", tc.name, before, after)
		}
	}

	if err := filing.NewHandoffRefusals().Apply(t.Context(), nil, filing.Event{}); err == nil {
		t.Fatal("refusal apply without transaction succeeded")
	}
	if err := st.WithTx(t.Context(), func(ctx context.Context, tx pgx.Tx) error {
		if err := (*filing.HandoffRefusals)(nil).Apply(ctx, tx,
			f1xRefusalEvent(t, "refuse-nil", valid, f1iInstant)); err == nil {
			t.Fatal("nil refusal applier succeeded")
		}
		unsupported := filing.Event{
			Source: filing.AccountingSource,
			Type:   filing.EventTypeLiabilityHandoffAcknowledged,
			Data:   mustJSON(t, valid),
		}
		if err := filing.NewHandoffRefusals().Apply(ctx, tx, unsupported); err == nil {
			t.Fatal("refusal applier accepted acknowledgement event")
		}
		return nil
	}); err != nil {
		t.Fatalf("direct refusal guards: %v", err)
	}
	if after := f1uSnapshot(t, st); after != before {
		t.Fatalf("direct refusal guards changed state: before=%s after=%s", before, after)
	}

	f1xReceiveRefusal(t, inbox, "refuse-f1x-accepted", handoffRef)
	conflict := f1xRefusalEvent(t, "refuse-f1x-other",
		f1xRefusal(t, handoffRef, f1xReasonOther), f1iInstant.Add(2*time.Second))
	if err := inbox.Receive(t.Context(), filing.Destination, conflict); err == nil {
		t.Fatal("conflicting refusal reason succeeded")
	}
	row := f1xLoadHandoff(t, st, handoffRef)
	if row.state != filing.HandoffStateRefused || row.reason != f1xReasonClosed ||
		row.revision != 2 {
		t.Fatalf("handoff after conflicting refusal = %+v", row)
	}
	f1xReceiveRefusal(t, inbox, "refuse-f1x-repeat", handoffRef)
	if got := f1xLoadHandoff(t, st, handoffRef); got != row {
		t.Fatalf("repeated refusal after acceptance = %+v, want %+v", got, row)
	}
}

func TestF1xRefusalAfterAcknowledgementChangesNothing(t *testing.T) {
	t.Parallel()
	st, _, handoffRef, businessRef := f1uPrepareHandedOver(t)
	pack := f1iPack(t)
	ackAt := f1iInstant.Add(5 * time.Second)
	ack := f1uAcknowledgement(t, handoffRef, []string{businessRef}, f1xJournal, ackAt)
	inbox := filing.NewInbox(st, f1iClock(),
		filing.WithInboxApply(filing.NewHandoffAcknowledgements(pack).Apply))
	if err := inbox.Receive(t.Context(), filing.Destination,
		f1uAcknowledgementEvent(t, "f1x-ack-before-refusal", ack, ackAt)); err != nil {
		t.Fatalf("receive acknowledgement: %v", err)
	}
	before := f1uSnapshot(t, st)
	refusal := f1xRefusalEvent(t, "refuse-after-ack",
		f1xRefusal(t, handoffRef, f1xReasonClosed), ackAt)
	if err := f1xInbox(st).Receive(t.Context(), filing.Destination, refusal); err == nil {
		t.Fatal("refusal after acknowledgement succeeded")
	}
	if after := f1uSnapshot(t, st); after != before {
		t.Fatalf("refusal after acknowledgement changed state: before=%s after=%s",
			before, after)
	}
}

func TestDeliveryHandoffAndRequestHaveSameRegistration(t *testing.T) {
	t.Parallel()
	st, _, ref, _ := f1uPrepareHandedOver(t)
	event := f1xRequestedEvents(t, st)[0]
	requests, err := filing.DeliverySubjects(t.Context(), st, event.subject, event.id)
	if err != nil || len(requests) != 1 || requests[0].Registration != event.payload.RegistrationReference {
		t.Fatalf("request assignment = %+v, %v", requests, err)
	}
	replies, err := filing.HandoffSubjects(t.Context(), st, map[string]string{"reply": ref, "unknown": "unknown"})
	want := requests[0]
	want.Reference = "reply"
	if err != nil || len(replies) != 1 || replies[0] != want {
		t.Fatalf("reply assignment = %+v, %v", replies, err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := filing.DeliverySubjects(ctx, st, event.subject, event.id); err == nil {
		t.Fatal("unavailable filing lookup succeeded")
	}
	if _, err := filing.HandoffSubjects(ctx, st, map[string]string{"reply": ref}); err == nil {
		t.Fatal("unavailable reply lookup succeeded")
	}
}
