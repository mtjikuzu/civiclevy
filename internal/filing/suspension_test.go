package filing_test

import (
	"encoding/json"
	"errors"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/mtjikuzu/civiclevy/internal/clock"
	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/domain"
	"github.com/mtjikuzu/civiclevy/internal/filing"
	"github.com/mtjikuzu/civiclevy/internal/store"
)

type lifecycledObligation struct {
	reference    string
	periodStart  string
	periodEnd    string
	state        string
	cancelReason string
	effectiveDue string
	revision     int
}

func newSuspensionReceiver(t *testing.T, pack *countrypack.Pack, reader filing.SnapshotReader,
	at time.Time,
) (*store.Store, *filing.ViewReceiver) {
	t.Helper()
	st := openFilingTestStore(t)
	c := clock.NewFixedClock(at)
	projector := filing.NewViewProjector(reader, c, pack)
	inbox := filing.NewInbox(st, c, filing.WithInboxApply(projector.Apply))
	return st, filing.NewViewReceiver(inbox)
}

func lifecycleStartEvent(t *testing.T, id, registration, effectiveDate string) filing.Event {
	t.Helper()
	payload := validInboxPayload(filing.EventTypeFilingRegistrationStart, map[string]any{
		"registration_reference": registration,
		"taxpayer_reference":     "taxpayer-1",
		"tax_type":               "vat",
		"effective_date":         effectiveDate,
	})
	return filing.Event{
		ID: id, Source: "urn:civiclevy:registry", Type: filing.EventTypeFilingRegistrationStart,
		Subject: "filing-registration:" + registration, Time: inboxInstant,
		Data: inboxPayload(t, payload),
	}
}

func lifecycleEvent(t *testing.T, id, eventType, action, registration, day string) filing.Event {
	t.Helper()
	const taxpayer = "taxpayer-1"
	target, targetKind, subject := registration, "type-registration", registration
	if registration == "" {
		target, targetKind, subject = taxpayer, "taxpayer", taxpayer
	}
	payload := map[string]any{
		"schema_id":      "TransitionData",
		"schema_version": 1,
		"action":         action,
		"target":         target,
		"target_kind":    targetKind,
		"revision":       2,
		"previous_state": "active",
		"next_state":     "suspended",
		"changed_fields": []string{"state"},
		"effective_date": day,
	}
	if registration != "" {
		payload["registration_reference"] = registration
	}
	payload["taxpayer_reference"] = taxpayer
	return filing.Event{
		ID: id, Source: "urn:civiclevy:registry", Type: eventType, Subject: subject,
		Time: inboxInstant, Data: inboxPayload(t, payload),
	}
}

func monthlySnapshotFrom(ref, effectiveStart string, at time.Time) filing.Snapshot {
	snap := monthlySnapshot(ref)
	snap.Date = at.Format(time.DateOnly)
	snap.Cutoff = at
	snap.Facts.EffectiveStart = effectiveStart
	return snap
}

func startLifecycleRegistration(t *testing.T, receiver *filing.ViewReceiver,
	registration, effectiveStart string,
) {
	t.Helper()
	if err := receiver.Receive(t.Context(), filing.Destination,
		lifecycleStartEvent(t, "evt-start-"+registration, registration, effectiveStart)); err != nil {
		t.Fatalf("receive start for %s: %v", registration, err)
	}
}

func readLifecycleObligations(t *testing.T, st *store.Store, registration string) map[string]lifecycledObligation {
	t.Helper()
	rows, err := st.Query(t.Context(),
		`SELECT reference, period_start, period_end, state, cancel_reason,
		        effective_due_date, revision
		 FROM obligation WHERE registration_reference = $1 ORDER BY period_start`, registration)
	if err != nil {
		t.Fatalf("query obligations for %s: %v", registration, err)
	}
	defer rows.Close()
	out := make(map[string]lifecycledObligation)
	for rows.Next() {
		var obligation lifecycledObligation
		if err := rows.Scan(&obligation.reference, &obligation.periodStart, &obligation.periodEnd,
			&obligation.state, &obligation.cancelReason, &obligation.effectiveDue,
			&obligation.revision); err != nil {
			t.Fatalf("scan obligation for %s: %v", registration, err)
		}
		out[obligation.periodStart] = obligation
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("iterate obligations for %s: %v", registration, err)
	}
	return out
}

func markObligationState(t *testing.T, st *store.Store, registration, periodStart, state string) {
	t.Helper()
	tag, err := st.Exec(t.Context(),
		`UPDATE obligation SET state = $3 WHERE registration_reference = $1 AND period_start = $2`,
		registration, periodStart, state)
	if err != nil || tag.RowsAffected() != 1 {
		t.Fatalf("mark obligation %s %s as %s: rows=%d err=%v",
			registration, periodStart, state, tag.RowsAffected(), err)
	}
}

func TestF3bSuspensionAndResumptionMoveObligations(t *testing.T) {
	t.Parallel()
	pack, at, registration, reader := lifecyclePackAndReader(t, 4, "2026-06-01")
	st, receiver := newSuspensionReceiver(t, pack, reader, at)
	startLifecycleRegistration(t, receiver, registration, "2026-06-01")
	markObligationState(t, st, registration, "2026-07-01", filing.ObligationOverdue)
	before := readLifecycleObligations(t, st, registration)
	if len(before) != 6 {
		t.Fatalf("initial obligations = %d, want 6", len(before))
	}
	augustDue := before["2026-08-01"].effectiveDue
	novemberDue := before["2026-11-01"].effectiveDue

	suspend := lifecycleEvent(t, "evt-suspend-f3b", filing.EventTypeTypeRegistrationSuspended,
		"type_registration_suspended", registration, "2026-08-10")
	receiveLifecycle(t, receiver, suspend)
	assertSuspensionMovedObligations(t, st, registration, suspend.ID, augustDue)

	resume := lifecycleEvent(t, "evt-resume-f3b", filing.EventTypeTypeRegistrationReactivated,
		"type_registration_reactivated", registration, "2026-11-05")
	receiveLifecycle(t, receiver, resume)
	assertResumptionMovedObligations(t, st, registration, resume.ID, novemberDue)
}

func lifecyclePackAndReader(t *testing.T, horizon int, effectiveStart string) (*countrypack.Pack, time.Time, string, *fakeSnapshotReader) {
	t.Helper()
	pack := f1dReferencePack(t)
	pack.Filing.ObligationHorizonMonths = horizon
	at := time.Date(2026, 8, 10, 12, 0, 0, 0, time.UTC)
	const registration = "typereg-vat"
	reader := &fakeSnapshotReader{responses: map[string]snapshotResponse{
		registration: {snapshot: monthlySnapshotFrom(registration, effectiveStart, at)},
	}}
	return pack, at, registration, reader
}

func receiveLifecycle(t *testing.T, receiver *filing.ViewReceiver, event filing.Event) {
	t.Helper()
	if err := receiver.Receive(t.Context(), filing.Destination, event); err != nil {
		t.Fatalf("receive %s: %v", event.Type, err)
	}
}

func assertSuspensionMovedObligations(t *testing.T, st *store.Store, registration, sourceEvent, augustDue string) {
	t.Helper()
	afterSuspend := readLifecycleObligations(t, st, registration)
	if got := afterSuspend["2026-07-01"]; got.state != filing.ObligationOverdue || got.cancelReason != "" {
		t.Fatalf("July obligation after suspension = %+v, want overdue unchanged", got)
	}
	if got := afterSuspend["2026-08-01"]; got.state == filing.ObligationCancelled ||
		got.effectiveDue != augustDue || got.revision != 1 {
		t.Fatalf("August obligation after suspension = %+v, want still due %s", got, augustDue)
	}
	for _, period := range []string{"2026-09-01", "2026-10-01", "2026-11-01"} {
		got := afterSuspend[period]
		if got.state != filing.ObligationCancelled || got.cancelReason != "suspension" || got.revision != 2 {
			t.Fatalf("period %s after suspension = %+v, want cancelled with cause suspension", period, got)
		}
	}
	assertSuspensionStateAndEvents(t, st, registration, sourceEvent)
}

func assertResumptionMovedObligations(t *testing.T, st *store.Store, registration, sourceEvent, novemberDue string) {
	t.Helper()
	afterResume := readLifecycleObligations(t, st, registration)
	for _, period := range []string{"2026-09-01", "2026-10-01"} {
		if got := afterResume[period]; got.state != filing.ObligationCancelled ||
			got.cancelReason != "suspension" {
			t.Fatalf("period %s after resumption = %+v, want still cancelled", period, got)
		}
	}
	november := afterResume["2026-11-01"]
	if november.state != filing.ObligationScheduled || november.cancelReason != "" ||
		november.effectiveDue != novemberDue {
		t.Fatalf("November after resumption = %+v, want scheduled due %s", november, novemberDue)
	}
	for _, period := range []string{"2026-12-01", "2027-01-01", "2027-02-01"} {
		derived, found := afterResume[period]
		if !found || derived.state != filing.ObligationScheduled || derived.revision != 1 {
			t.Fatalf("derived period %s after resumption = %+v found=%v, want scheduled", period, derived, found)
		}
	}
	if len(afterResume) != 9 {
		t.Fatalf("obligations after resumption = %d, want 9", len(afterResume))
	}
	assertResumptionStateAndEvents(t, st, registration, sourceEvent)
}

func assertSuspensionStateAndEvents(t *testing.T, st *store.Store,
	registration, sourceEvent string,
) {
	t.Helper()
	view := readStoredView(t, st, registration)
	if view.state != "suspended" || view.revision != 2 {
		t.Fatalf("view after suspension = %+v, want suspended revision 2", view)
	}
	var factCount int
	if err := st.QueryRow(t.Context(),
		`SELECT count(*) FROM registration_view_fact
		 WHERE registration_reference = $1 AND kind = $2 AND effective_from = '2026-08-10'
		   AND value->>'state' = 'suspended'`, registration, filing.FactState).Scan(&factCount); err != nil {
		t.Fatalf("count suspended facts: %v", err)
	}
	if factCount != 1 {
		t.Fatalf("suspended state facts = %d, want 1", factCount)
	}
	assertCancelledEvents(t, st, sourceEvent)
	assertMovedHistory(t, st, registration, "cancelled", "suspension", sourceEvent, 3)
}

func assertCancelledEvents(t *testing.T, st *store.Store, sourceEvent string) {
	t.Helper()
	rows, err := st.Query(t.Context(),
		`SELECT data FROM outbox WHERE event_type = $1 ORDER BY sequence`,
		filing.EventType(filing.ActionObligationCancelled))
	if err != nil {
		t.Fatalf("query cancelled events: %v", err)
	}
	defer rows.Close()
	var count int
	seen := map[string]bool{}
	for rows.Next() {
		var raw []byte
		if err := rows.Scan(&raw); err != nil {
			t.Fatalf("scan cancelled event: %v", err)
		}
		var payload filing.ObligationCancelledPayload
		if err := json.Unmarshal(raw, &payload); err != nil {
			t.Fatalf("decode cancelled payload: %v", err)
		}
		var marker struct {
			SchemaID      string `json:"schema_id"`
			SchemaVersion int    `json:"schema_version"`
		}
		if err := json.Unmarshal(raw, &marker); err != nil ||
			marker.SchemaID != "ObligationCancelled" || marker.SchemaVersion != 1 {
			t.Fatalf("cancelled schema marker = %+v err=%v", marker, err)
		}
		if payload.Cause != "suspension" || payload.SourceEvent != sourceEvent ||
			seen[payload.Obligation] {
			t.Fatalf("cancelled payload = %+v repeated=%v", payload, seen[payload.Obligation])
		}
		seen[payload.Obligation] = true
		count++
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("iterate cancelled events: %v", err)
	}
	if count != 3 {
		t.Fatalf("cancelled events = %d, want 3", count)
	}
}

func assertMovedHistory(t *testing.T, st *store.Store, registration, toState, cause, sourceEvent string, want int) {
	t.Helper()
	var count int
	if err := st.QueryRow(t.Context(),
		`SELECT count(*) FROM obligation_history h JOIN obligation o ON o.reference = h.obligation
		 WHERE o.registration_reference = $1 AND h.to_state = $2 AND h.cause = $3
		   AND h.source_event = $4`, registration, toState, cause, sourceEvent).Scan(&count); err != nil {
		t.Fatalf("count moved history: %v", err)
	}
	if count != want {
		t.Fatalf("history rows to %s cause %s = %d, want %d", toState, cause, count, want)
	}
}

func assertResumptionStateAndEvents(t *testing.T, st *store.Store, registration, sourceEvent string) {
	t.Helper()
	view := readStoredView(t, st, registration)
	if view.state != "active" || view.revision != 3 {
		t.Fatalf("view after resumption = %+v, want active revision 3", view)
	}
	assertMovedHistory(t, st, registration, filing.ObligationScheduled, "resumption", sourceEvent, 1)
	assertRestoredEvents(t, st, sourceEvent)
}

func assertRestoredEvents(t *testing.T, st *store.Store, sourceEvent string) {
	t.Helper()
	rows, err := st.Query(t.Context(),
		`SELECT data FROM outbox WHERE event_type = $1 ORDER BY sequence`,
		filing.EventType(filing.ActionObligationRestored))
	if err != nil {
		t.Fatalf("query restored events: %v", err)
	}
	defer rows.Close()
	var count int
	for rows.Next() {
		var raw []byte
		if err := rows.Scan(&raw); err != nil {
			t.Fatalf("scan restored event: %v", err)
		}
		var payload filing.ObligationRestoredPayload
		if err := json.Unmarshal(raw, &payload); err != nil {
			t.Fatalf("decode restored payload: %v", err)
		}
		if payload.Cause != "resumption" || payload.SourceEvent != sourceEvent ||
			payload.Obligation == "" {
			t.Fatalf("restored payload = %+v", payload)
		}
		count++
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("iterate restored events: %v", err)
	}
	if count != 1 {
		t.Fatalf("restored events = %d, want 1", count)
	}
}

func TestF3bSuspensionLeavesFiledPeriodAlone(t *testing.T) {
	t.Parallel()
	pack := f1dReferencePack(t)
	pack.Filing.ObligationHorizonMonths = 3
	at := time.Date(2026, 8, 10, 12, 0, 0, 0, time.UTC)
	const registration = "typereg-vat"
	reader := &fakeSnapshotReader{responses: map[string]snapshotResponse{
		registration: {snapshot: monthlySnapshotFrom(registration, "2026-08-01", at)},
	}}
	st, receiver := newSuspensionReceiver(t, pack, reader, at)
	startLifecycleRegistration(t, receiver, registration, "2026-08-01")
	markObligationState(t, st, registration, "2026-09-01", "filed")
	suspend := lifecycleEvent(t, "evt-suspend-filed", filing.EventTypeTypeRegistrationSuspended,
		"type_registration_suspended", registration, "2026-08-10")
	if err := receiver.Receive(t.Context(), filing.Destination, suspend); err != nil {
		t.Fatalf("receive suspension: %v", err)
	}
	after := readLifecycleObligations(t, st, registration)
	if got := after["2026-08-01"]; got.state != filing.ObligationScheduled {
		t.Fatalf("period containing suspension = %+v, want still due", got)
	}
	if got := after["2026-09-01"]; got.state != "filed" || got.cancelReason != "" {
		t.Fatalf("filed period after suspension = %+v, want filed unchanged", got)
	}
	if got := after["2026-10-01"]; got.state != filing.ObligationCancelled {
		t.Fatalf("October after suspension = %+v, want cancelled", got)
	}
	assertCancelledEventsCount(t, st, 1)
}

func assertCancelledEventsCount(t *testing.T, st *store.Store, want int) {
	t.Helper()
	var count int
	if err := st.QueryRow(t.Context(), `SELECT count(*) FROM outbox WHERE event_type = $1`,
		filing.EventType(filing.ActionObligationCancelled)).Scan(&count); err != nil {
		t.Fatalf("count cancelled events: %v", err)
	}
	if count != want {
		t.Fatalf("cancelled events = %d, want %d", count, want)
	}
}

func TestF3bSuspensionDeliveredTwiceAndSecondFactConverge(t *testing.T) {
	t.Parallel()
	pack := f1dReferencePack(t)
	pack.Filing.ObligationHorizonMonths = 3
	at := time.Date(2026, 8, 10, 12, 0, 0, 0, time.UTC)
	const registration = "typereg-vat"
	reader := &fakeSnapshotReader{responses: map[string]snapshotResponse{
		registration: {snapshot: monthlySnapshotFrom(registration, "2026-08-01", at)},
	}}
	st, receiver := newSuspensionReceiver(t, pack, reader, at)
	startLifecycleRegistration(t, receiver, registration, "2026-08-01")
	suspend := lifecycleEvent(t, "evt-suspend-repeat", filing.EventTypeTypeRegistrationSuspended,
		"type_registration_suspended", registration, "2026-08-10")
	if err := receiver.Receive(t.Context(), filing.Destination, suspend); err != nil {
		t.Fatalf("receive suspension: %v", err)
	}
	before := suspensionFootprint(t, st)
	beforeState := suspensionFootprintExcludingInbox(t, st)
	if err := receiver.Receive(t.Context(), filing.Destination, suspend); err != nil {
		t.Fatalf("redeliver suspension: %v", err)
	}
	if after := suspensionFootprint(t, st); after != before {
		t.Fatalf("footprint after redelivery:\nbefore=%s\nafter=%s", before, after)
	}
	second := lifecycleEvent(t, "evt-suspend-notice", filing.EventTypeSuspensionExecuted,
		"suspension_executed", registration, "2026-08-10")
	if err := receiver.Receive(t.Context(), filing.Destination, second); err != nil {
		t.Fatalf("receive second suspension fact: %v", err)
	}
	if after := suspensionFootprintExcludingInbox(t, st); after != beforeState {
		t.Fatalf("footprint after second suspension fact:\nbefore=%s\nafter=%s", beforeState, after)
	}
	if got := filingInboxCount(t, st); got != 3 {
		t.Fatalf("inbox rows = %d, want 3", got)
	}
}

func suspensionFootprint(t *testing.T, st *store.Store) string {
	t.Helper()
	return suspensionFootprintExcludingInbox(t, st) + "|inbox=" + strconv.Itoa(filingInboxCount(t, st))
}

func suspensionFootprintExcludingInbox(t *testing.T, st *store.Store) string {
	t.Helper()
	var obligations, history, outbox, facts, view string
	if err := st.QueryRow(t.Context(), `SELECT COALESCE(string_agg(concat_ws(':', reference,
		state, cancel_reason, revision), ',' ORDER BY reference), '') FROM obligation`).Scan(&obligations); err != nil {
		t.Fatalf("read obligation footprint: %v", err)
	}
	if err := st.QueryRow(t.Context(), `SELECT count(*)::text FROM obligation_history`).Scan(&history); err != nil {
		t.Fatalf("read history count: %v", err)
	}
	if err := st.QueryRow(t.Context(), `SELECT count(*)::text FROM outbox`).Scan(&outbox); err != nil {
		t.Fatalf("read outbox count: %v", err)
	}
	if err := st.QueryRow(t.Context(), `SELECT count(*)::text FROM registration_view_fact`).Scan(&facts); err != nil {
		t.Fatalf("read fact count: %v", err)
	}
	if err := st.QueryRow(t.Context(), `SELECT concat_ws(':', state, parent_state, revision) FROM registration_view LIMIT 1`).Scan(&view); err != nil {
		t.Fatalf("read view state: %v", err)
	}
	return obligations + "|history=" + history + "|outbox=" + outbox + "|facts=" + facts + "|view=" + view
}

func filingInboxCount(t *testing.T, st *store.Store) int {
	t.Helper()
	var count int
	if err := st.QueryRow(t.Context(), `SELECT count(*) FROM inbox_event`).Scan(&count); err != nil {
		t.Fatalf("count inbox rows: %v", err)
	}
	return count
}

func TestF3bTaxpayerSuspensionAppliesToEveryRegistration(t *testing.T) {
	t.Parallel()
	pack := f1dReferencePack(t)
	pack.Filing.ObligationHorizonMonths = 4
	at := time.Date(2026, 8, 10, 12, 0, 0, 0, time.UTC)
	const first, second = "typereg-vat-a", "typereg-vat-b"
	reader := &fakeSnapshotReader{responses: map[string]snapshotResponse{
		first:  {snapshot: monthlySnapshotFrom(first, "2026-06-01", at)},
		second: {snapshot: monthlySnapshotFrom(second, "2026-06-01", at)},
	}}
	st, receiver := newSuspensionReceiver(t, pack, reader, at)
	startLifecycleRegistration(t, receiver, first, "2026-06-01")
	startLifecycleRegistration(t, receiver, second, "2026-06-01")
	suspend := lifecycleEvent(t, "evt-taxpayer-suspend", filing.EventTypeTaxpayerSuspended,
		"taxpayer_suspended", "", "2026-08-10")
	receiveLifecycle(t, receiver, suspend)
	assertTaxpayerSuspendedRegistrations(t, st, first, second)
	reactivate := lifecycleEvent(t, "evt-taxpayer-reactivate", filing.EventTypeTaxpayerReactivated,
		"taxpayer_reactivated", "", "2026-11-05")
	receiveLifecycle(t, receiver, reactivate)
	assertTaxpayerReactivatedRegistrations(t, st, first, second)
}

func assertTaxpayerSuspendedRegistrations(t *testing.T, st *store.Store, first, second string) {
	t.Helper()
	for _, registration := range []string{first, second} {
		view := readStoredView(t, st, registration)
		if view.state != "active" || view.parentState != "suspended" || view.revision != 2 {
			t.Fatalf("view %s after taxpayer suspension = %+v", registration, view)
		}
		obligations := readLifecycleObligations(t, st, registration)
		if got := obligations["2026-08-01"]; got.state == filing.ObligationCancelled {
			t.Fatalf("period containing suspension for %s = %+v, want still due", registration, got)
		}
		for _, period := range []string{"2026-09-01", "2026-10-01", "2026-11-01"} {
			if got := obligations[period]; got.state != filing.ObligationCancelled ||
				got.cancelReason != "suspension" {
				t.Fatalf("period %s for %s = %+v, want cancelled", period, registration, got)
			}
		}
	}
}

func assertTaxpayerReactivatedRegistrations(t *testing.T, st *store.Store, first, second string) {
	t.Helper()
	for _, registration := range []string{first, second} {
		view := readStoredView(t, st, registration)
		if view.state != "active" || view.parentState != "active" || view.revision != 3 {
			t.Fatalf("view %s after reactivation = %+v", registration, view)
		}
		obligations := readLifecycleObligations(t, st, registration)
		if got := obligations["2026-11-01"]; got.state != filing.ObligationScheduled {
			t.Fatalf("November for %s after reactivation = %+v, want scheduled", registration, got)
		}
		if _, found := obligations["2026-12-01"]; !found {
			t.Fatalf("December for %s was not derived", registration)
		}
	}
}

func TestF3bSuspensionAndResumptionInstructionsAgree(t *testing.T) {
	t.Parallel()
	pack := f1dReferencePack(t)
	pack.Filing.ObligationHorizonMonths = 6
	at := time.Date(2026, 8, 10, 12, 0, 0, 0, time.UTC)
	const registration = "typereg-vat"
	reader := &fakeSnapshotReader{responses: map[string]snapshotResponse{
		registration: {snapshot: monthlySnapshotFrom(registration, "2026-06-01", at)},
	}}
	st, receiver := newSuspensionReceiver(t, pack, reader, at)
	startLifecycleRegistration(t, receiver, registration, "2026-06-01")
	suspend := lifecycleEvent(t, "evt-suspend-compare", filing.EventTypeTypeRegistrationSuspended,
		"type_registration_suspended", registration, "2026-08-10")
	if err := receiver.Receive(t.Context(), filing.Destination, suspend); err != nil {
		t.Fatalf("receive suspension: %v", err)
	}
	instructions := filing.NewInstructionReceiver(st, clock.NewFixedClock(at), pack)
	pause := instructionEvent("pause-f3b", filing.EventTypePause, map[string]any{
		"schema_id": "Pause", "schema_version": 1, "reference": "pause-f3b",
		"case_reference": "case-f3b", "registration": registration, "taxpayer": "taxpayer-1",
		"tax_type": "vat", "instruction": "pause", "effective_date": "2026-08-10",
		"created_at": "2026-08-10T12:00:00Z",
	})
	if err := instructions.Receive(t.Context(), filing.Destination, pause); err != nil {
		t.Fatalf("receive pause instruction: %v", err)
	}
	assertComparisonAgrees(t, st, pause.ID, filing.InstructionPause, "2026-09-01")

	resume := lifecycleEvent(t, "evt-resume-compare", filing.EventTypeTypeRegistrationReactivated,
		"type_registration_reactivated", registration, "2026-11-05")
	if err := receiver.Receive(t.Context(), filing.Destination, resume); err != nil {
		t.Fatalf("receive resumption: %v", err)
	}
	resumption := instructionEvent("resume-f3b", filing.EventTypeFilingResumption, map[string]any{
		"schema_id": "TransitionData", "schema_version": 1, "action": "filing_resumption",
		"registration_reference": registration, "tax_type": "vat",
		"effective_date": "2026-11-05",
	})
	if err := instructions.Receive(t.Context(), filing.Destination, resumption); err != nil {
		t.Fatalf("receive resumption instruction: %v", err)
	}
	assertComparisonAgrees(t, st, resumption.ID, filing.InstructionResume, "2026-11-01")
}

func assertComparisonAgrees(t *testing.T, st *store.Store, reference, kind, firstStart string) {
	t.Helper()
	comparisons := readStoredComparisons(t, st)
	var found *storedComparison
	for i := range comparisons {
		if comparisons[i].reference == reference {
			found = &comparisons[i]
			break
		}
	}
	if found == nil {
		t.Fatalf("no comparison for %s", reference)
	}
	if found.kind != kind || found.result != filing.ComparisonAgree {
		t.Fatalf("comparison %s = %+v, want %s agree", reference, *found, kind)
	}
	if len(found.instruction) == 0 || len(found.derived) == 0 ||
		found.instruction[0].Start != firstStart || found.derived[0].Start != firstStart {
		t.Fatalf("comparison %s periods = instruction %+v derived %+v, want first start %s",
			reference, found.instruction, found.derived, firstStart)
	}
	if !slices.Equal(found.instruction, found.derived) {
		t.Fatalf("comparison %s instruction %+v != derived %+v", reference, found.instruction, found.derived)
	}
}

func TestF3bLifecycleEventsRefusedWhenMalformedWithoutChange(t *testing.T) {
	t.Parallel()
	pack := f1dReferencePack(t)
	at := time.Date(2026, 8, 10, 12, 0, 0, 0, time.UTC)
	const registration = "typereg-vat"
	reader := &fakeSnapshotReader{responses: map[string]snapshotResponse{
		registration: {snapshot: monthlySnapshotFrom(registration, "2026-06-01", at)},
	}}
	st, receiver := newSuspensionReceiver(t, pack, reader, at)
	startLifecycleRegistration(t, receiver, registration, "2026-06-01")
	before := suspensionFootprint(t, st)
	base := lifecycleEvent(t, "evt-bad", filing.EventTypeTypeRegistrationSuspended,
		"type_registration_suspended", registration, "2026-08-10")
	cases := []struct {
		name string
		edit func(*filing.Event)
	}{
		{"registration reference missing", func(e *filing.Event) {
			editLifecyclePayload(t, e, func(p map[string]any) { delete(p, "registration_reference") })
		}},
		{"effective date missing", func(e *filing.Event) {
			editLifecyclePayload(t, e, func(p map[string]any) { delete(p, "effective_date") })
		}},
		{"effective date invalid", func(e *filing.Event) {
			editLifecyclePayload(t, e, func(p map[string]any) { p["effective_date"] = "2026-02-30" })
		}},
		{"taxpayer reference missing", func(e *filing.Event) {
			*e = lifecycleEvent(t, "evt-bad", filing.EventTypeTaxpayerSuspended,
				"taxpayer_suspended", "", "2026-08-10")
			editLifecyclePayload(t, e, func(p map[string]any) { delete(p, "taxpayer_reference") })
		}},
		{"action mismatch", func(e *filing.Event) {
			editLifecyclePayload(t, e, func(p map[string]any) { p["action"] = "taxpayer_suspended" })
		}},
	}
	for _, tc := range cases {
		event := base
		event.ID = "evt-bad-" + strings.ReplaceAll(tc.name, " ", "-")
		tc.edit(&event)
		err := receiver.Receive(t.Context(), filing.Destination, event)
		if !errors.Is(err, domain.ErrMalformedPayload) {
			t.Fatalf("%s error = %v, want malformed-payload", tc.name, err)
		}
		if after := suspensionFootprint(t, st); after != before {
			t.Fatalf("%s changed state:\nbefore=%s\nafter=%s", tc.name, before, after)
		}
	}
}

func editLifecyclePayload(t *testing.T, event *filing.Event, edit func(map[string]any)) {
	t.Helper()
	var payload map[string]any
	if err := json.Unmarshal(event.Data, &payload); err != nil {
		t.Fatalf("decode lifecycle event payload: %v", err)
	}
	edit(payload)
	event.Data = inboxPayload(t, payload)
}

func TestF3bLifecycleFactsWithoutViewAreIgnored(t *testing.T) {
	t.Parallel()
	pack := f1dReferencePack(t)
	at := time.Date(2026, 8, 10, 12, 0, 0, 0, time.UTC)
	_, receiver := newSuspensionReceiver(t, pack, nil, at)
	events := []filing.Event{
		lifecycleEvent(t, "evt-no-view-suspend", filing.EventTypeTypeRegistrationSuspended,
			"type_registration_suspended", "typereg-absent", "2026-08-10"),
		lifecycleEvent(t, "evt-no-view-taxpayer", filing.EventTypeTaxpayerReactivated,
			"taxpayer_reactivated", "", "2026-11-05"),
	}
	for _, event := range events {
		if err := receiver.Receive(t.Context(), filing.Destination, event); err != nil {
			t.Fatalf("receive %s without view: %v", event.Type, err)
		}
	}
}

func TestF3bInactiveRegistrationResumptionKeepsCancelledPeriods(t *testing.T) {
	t.Parallel()
	pack := f1dReferencePack(t)
	pack.Filing.ObligationHorizonMonths = 3
	at := time.Date(2026, 8, 10, 12, 0, 0, 0, time.UTC)
	const registration = "typereg-vat"
	reader := &fakeSnapshotReader{responses: map[string]snapshotResponse{
		registration: {snapshot: monthlySnapshotFrom(registration, "2026-08-01", at)},
	}}
	st, receiver := newSuspensionReceiver(t, pack, reader, at)
	startLifecycleRegistration(t, receiver, registration, "2026-08-01")
	suspend := lifecycleEvent(t, "evt-taxpayer-suspend-inactive", filing.EventTypeTaxpayerSuspended,
		"taxpayer_suspended", "", "2026-08-10")
	if err := receiver.Receive(t.Context(), filing.Destination, suspend); err != nil {
		t.Fatalf("receive taxpayer suspension: %v", err)
	}
	reactivate := lifecycleEvent(t, "evt-type-reactivate-inactive", filing.EventTypeTypeRegistrationReactivated,
		"type_registration_reactivated", registration, "2026-11-05")
	if err := receiver.Receive(t.Context(), filing.Destination, reactivate); err != nil {
		t.Fatalf("receive type reactivation under taxpayer suspension: %v", err)
	}
	view := readStoredView(t, st, registration)
	if view.state != "active" || view.parentState != "suspended" {
		t.Fatalf("view after inactive reactivation = %+v, want active registration with suspended parent", view)
	}
	obligations := readLifecycleObligations(t, st, registration)
	if got := obligations["2026-10-01"]; got.state != filing.ObligationCancelled {
		t.Fatalf("October under taxpayer suspension = %+v, want cancelled", got)
	}
}

func TestF3bResumptionWithoutPackRestoresPeriodsOnly(t *testing.T) {
	t.Parallel()
	pack := f1dReferencePack(t)
	pack.Filing.ObligationHorizonMonths = 3
	at := time.Date(2026, 8, 10, 12, 0, 0, 0, time.UTC)
	const registration = "typereg-vat"
	reader := &fakeSnapshotReader{responses: map[string]snapshotResponse{
		registration: {snapshot: monthlySnapshotFrom(registration, "2026-08-01", at)},
	}}
	st, receiver := newSuspensionReceiver(t, pack, reader, at)
	startLifecycleRegistration(t, receiver, registration, "2026-08-01")
	suspend := lifecycleEvent(t, "evt-suspend-nopack", filing.EventTypeTypeRegistrationSuspended,
		"type_registration_suspended", registration, "2026-08-10")
	if err := receiver.Receive(t.Context(), filing.Destination, suspend); err != nil {
		t.Fatalf("receive suspension: %v", err)
	}
	projector := filing.NewViewProjector(nil, clock.NewFixedClock(at))
	noPack := filing.NewViewReceiver(filing.NewInbox(st, clock.NewFixedClock(at),
		filing.WithInboxApply(projector.Apply)))
	resume := lifecycleEvent(t, "evt-resume-nopack", filing.EventTypeTypeRegistrationReactivated,
		"type_registration_reactivated", registration, "2026-10-05")
	if err := noPack.Receive(t.Context(), filing.Destination, resume); err != nil {
		t.Fatalf("receive resumption without pack: %v", err)
	}
	obligations := readLifecycleObligations(t, st, registration)
	if got := obligations["2026-10-01"]; got.state != filing.ObligationScheduled {
		t.Fatalf("October after resumption without pack = %+v, want restored scheduled", got)
	}
	if _, found := obligations["2026-11-01"]; found {
		t.Fatal("resumption without pack derived November")
	}
}
