package filing_test

import (
	"errors"
	"strconv"
	"testing"
	"time"

	"github.com/mtjikuzu/civiclevy/internal/clock"
	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/domain"
	"github.com/mtjikuzu/civiclevy/internal/filing"
	"github.com/mtjikuzu/civiclevy/internal/store"
	"github.com/mtjikuzu/civiclevy/internal/testpack"
)

type f3eObligation struct {
	periodStart  string
	periodEnd    string
	state        string
	cancelReason string
	cancelFinal  bool
	filedReturn  string
	revision     int
}

func f3eSetup(t *testing.T, at time.Time,
	refs ...string,
) (*store.Store, *filing.ViewReceiver, *countrypack.Pack) {
	t.Helper()
	pack := f1dReferencePack(t)
	pack.Filing.ObligationHorizonMonths = 4
	responses := make(map[string]snapshotResponse, len(refs))
	for _, ref := range refs {
		responses[ref] = snapshotResponse{snapshot: monthlySnapshotFrom(ref, "2026-06-01", at)}
	}
	reader := &fakeSnapshotReader{responses: responses}
	st, receiver := newSuspensionReceiver(t, pack, reader, at)
	for _, ref := range refs {
		startLifecycleRegistration(t, receiver, ref, "2026-06-01")
	}
	return st, receiver, pack
}

func f3eClosureEvent(t *testing.T, id, eventType, action, registration,
	nextState, day string,
) filing.Event {
	t.Helper()
	const taxpayer = "taxpayer-1"
	target, targetKind, subject := taxpayer, "taxpayer", taxpayer
	payload := map[string]any{
		"schema_id":      "TransitionData",
		"schema_version": 1,
		"action":         action,
		"target":         target,
		"target_kind":    targetKind,
		"revision":       2,
		"previous_state": "active",
		"next_state":     nextState,
		"changed_fields": []string{"state"},
		"effective_date": day,
	}
	if registration != "" {
		target, targetKind, subject = registration, "type-registration", registration
		payload["target"] = target
		payload["target_kind"] = targetKind
		payload["registration_reference"] = registration
	}
	payload["taxpayer_reference"] = taxpayer
	return filing.Event{
		ID: id, Source: "urn:civiclevy:registry", Type: eventType, Subject: subject,
		Time: inboxInstant, Data: inboxPayload(t, payload),
	}
}

func readF3eObligations(t *testing.T, st *store.Store, registration string) map[string]f3eObligation {
	t.Helper()
	rows, err := st.Query(t.Context(),
		`SELECT period_start, period_end, state, cancel_reason, cancel_final,
		        filed_return, revision
		 FROM obligation WHERE registration_reference = $1 ORDER BY period_start`, registration)
	if err != nil {
		t.Fatalf("query obligations for %s: %v", registration, err)
	}
	defer rows.Close()
	out := make(map[string]f3eObligation)
	for rows.Next() {
		var obligation f3eObligation
		if err := rows.Scan(&obligation.periodStart, &obligation.periodEnd,
			&obligation.state, &obligation.cancelReason, &obligation.cancelFinal,
			&obligation.filedReturn, &obligation.revision); err != nil {
			t.Fatalf("scan obligation for %s: %v", registration, err)
		}
		out[obligation.periodStart] = obligation
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("iterate obligations for %s: %v", registration, err)
	}
	return out
}

func f3eFootprint(t *testing.T, st *store.Store) string {
	t.Helper()
	var obligations, views string
	if err := st.QueryRow(t.Context(),
		`SELECT COALESCE(string_agg(concat_ws(':', reference, state, cancel_reason,
		            cancel_final, revision), ',' ORDER BY reference), '') FROM obligation`).
		Scan(&obligations); err != nil {
		t.Fatalf("read obligation footprint: %v", err)
	}
	if err := st.QueryRow(t.Context(),
		`SELECT COALESCE(string_agg(concat_ws(':', registration_reference, state,
		            parent_state, effective_end, revision), ',' ORDER BY registration_reference), '')
		 FROM registration_view`).Scan(&views); err != nil {
		t.Fatalf("read view footprint: %v", err)
	}
	var history, outbox, facts, inbox int
	if err := st.QueryRow(t.Context(),
		`SELECT (SELECT count(*) FROM obligation_history),
		        (SELECT count(*) FROM outbox),
		        (SELECT count(*) FROM registration_view_fact),
		        (SELECT count(*) FROM inbox_event)`).
		Scan(&history, &outbox, &facts, &inbox); err != nil {
		t.Fatalf("read closure counts: %v", err)
	}
	return obligations + "|views=" + views + "|history=" + strconv.Itoa(history) +
		"|outbox=" + strconv.Itoa(outbox) + "|facts=" + strconv.Itoa(facts) +
		"|inbox=" + strconv.Itoa(inbox)
}

func TestF3eClosureKeepsOverdueBeforeEndAndCancelsLaterPeriods(t *testing.T) {
	t.Parallel()
	at := time.Date(2026, 9, 30, 12, 0, 0, 0, time.UTC)
	const registration = "typereg-vat"
	st, receiver, _ := f3eSetup(t, at, registration)
	markObligationState(t, st, registration, "2026-08-01", filing.ObligationOverdue)
	before := readF3eObligations(t, st, registration)
	if len(before) != 7 {
		t.Fatalf("initial obligations = %d, want 7", len(before))
	}
	event := f3eClosureEvent(t, "evt-close-f3e", filing.EventTypeTypeRegistrationClosed,
		"type_registration_closed", registration, "closed", "2026-09-30")
	receiveLifecycle(t, receiver, event)

	after := readF3eObligations(t, st, registration)
	august := after["2026-08-01"]
	if august.state != filing.ObligationOverdue || august.cancelReason != "" ||
		august.cancelFinal || august.revision != before["2026-08-01"].revision {
		t.Fatalf("August after closure = %+v, want overdue unchanged", august)
	}
	september := after["2026-09-01"]
	if september.state == filing.ObligationCancelled || september.cancelReason != "" ||
		september.cancelFinal {
		t.Fatalf("September after closure = %+v, want still due and unchanged", september)
	}
	for _, start := range []string{"2026-10-01", "2026-11-01", "2026-12-01"} {
		later := after[start]
		if later.state != filing.ObligationCancelled || later.cancelReason != "closure" ||
			!later.cancelFinal || later.revision != 2 {
			t.Fatalf("period %s after closure = %+v, want cancelled with cause closure final", start, later)
		}
	}
	view := readStoredView(t, st, registration)
	if view.state != "closed" || view.parentState != "active" ||
		view.effectiveEnd != "2026-09-30" || view.revision != 2 {
		t.Fatalf("view after closure = %+v, want closed on 2026-09-30", view)
	}
	assertF3eClosureEvents(t, st, event.ID, registration, 3)
	var facts int
	if err := st.QueryRow(t.Context(),
		`SELECT count(*) FROM registration_view_fact
		 WHERE registration_reference = $1 AND kind = $2
		   AND effective_from = '2026-09-30' AND value->>'state' = 'closed'`,
		registration, filing.FactState).Scan(&facts); err != nil {
		t.Fatalf("count closure facts: %v", err)
	}
	if facts != 1 {
		t.Fatalf("closure state facts = %d, want 1", facts)
	}
	footprint := f3eFootprint(t, st)
	if err := receiver.Receive(t.Context(), filing.Destination, event); err != nil {
		t.Fatalf("redeliver closure: %v", err)
	}
	if got := f3eFootprint(t, st); got != footprint {
		t.Fatalf("closure redelivery changed footprint:\nbefore=%s\nafter=%s", footprint, got)
	}
}

func assertF3eClosureEvents(t *testing.T, st *store.Store, sourceEvent, registration string, want int) {
	t.Helper()
	var cancelled, history int
	if err := st.QueryRow(t.Context(),
		`SELECT (SELECT count(*) FROM outbox
		         WHERE event_type = $1 AND subject = $2
		           AND data->>'cause' = 'closure' AND data->>'source_event' = $3),
		        (SELECT count(*) FROM obligation_history h
		         JOIN obligation o ON o.reference = h.obligation
		         WHERE o.registration_reference = $4 AND h.cause = 'closure'
		           AND h.to_state = 'cancelled' AND h.source_event = $3)`,
		filing.EventType(filing.ActionObligationCancelled), registration, sourceEvent,
		registration).Scan(&cancelled, &history); err != nil {
		t.Fatalf("count closure events and history: %v", err)
	}
	if cancelled != want || history != want {
		t.Fatalf("closure cancellation events=%d history=%d, want %d each", cancelled, history, want)
	}
}

func TestF3eClosedRegistrationHorizonCreatesNothingFurther(t *testing.T) {
	t.Parallel()
	at := time.Date(2026, 9, 30, 12, 0, 0, 0, time.UTC)
	const registration = "typereg-vat"
	st, receiver, pack := f3eSetup(t, at, registration)
	event := f3eClosureEvent(t, "evt-close-horizon-f3e", filing.EventTypeTypeRegistrationClosed,
		"type_registration_closed", registration, "closed", "2026-09-30")
	receiveLifecycle(t, receiver, event)
	before := f3eFootprint(t, st)

	dailyClock := newDailyTestClock(time.Date(2026, 11, 20, 2, 0, 0, 0, time.UTC))
	if err := filing.NewDaily(st, pack, dailyClock).RunHorizon(t.Context()); err != nil {
		t.Fatalf("RunHorizon after closure: %v", err)
	}
	if got := f3eFootprint(t, st); got != before {
		t.Fatalf("horizon changed a closed registration:\nbefore=%s\nafter=%s", before, got)
	}
}

type f3eTerminalCase struct {
	name, eventType, action, nextState string
}

func TestF3eTaxpayerTerminalStatusClosesEveryRegistration(t *testing.T) {
	t.Parallel()
	for _, tc := range []f3eTerminalCase{
		{name: "deregistered", eventType: filing.EventTypeTaxpayerDeregistered,
			action: "taxpayer_deregistered", nextState: "deregistered"},
		{name: "deceased", eventType: filing.EventTypeTaxpayerDeceased,
			action: "taxpayer_deceased", nextState: "deceased"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			assertF3eTerminalTaxpayer(t, tc)
		})
	}
}

func assertF3eTerminalTaxpayer(t *testing.T, tc f3eTerminalCase) {
	t.Helper()
	at := time.Date(2026, 9, 30, 12, 0, 0, 0, time.UTC)
	const first, second = "typereg-vat-a", "typereg-vat-b"
	st, receiver, _ := f3eSetup(t, at, first, second)
	event := f3eClosureEvent(t, "evt-"+tc.name+"-f3e", tc.eventType, tc.action,
		"", tc.nextState, "2026-09-30")
	receiveLifecycle(t, receiver, event)
	for _, registration := range []string{first, second} {
		assertF3eClosedView(t, st, registration, tc)
		assertF3eTerminalObligations(t, st, registration, tc)
	}
	assertF3eClosureEvents(t, st, event.ID, first, 3)
	assertF3eClosureEvents(t, st, event.ID, second, 3)
}

func assertF3eClosedView(t *testing.T, st *store.Store, registration string, tc f3eTerminalCase) {
	t.Helper()
	view := readStoredView(t, st, registration)
	if view.state != "closed" || view.parentState != tc.nextState ||
		view.effectiveEnd != "2026-09-30" || view.revision != 2 {
		t.Fatalf("view %s after %s = %+v, want closed", registration, tc.name, view)
	}
}

func assertF3eTerminalObligations(t *testing.T, st *store.Store, registration string,
	tc f3eTerminalCase,
) {
	t.Helper()
	obligations := readF3eObligations(t, st, registration)
	for _, start := range []string{"2026-10-01", "2026-11-01", "2026-12-01"} {
		later := obligations[start]
		if later.state != filing.ObligationCancelled ||
			later.cancelReason != "closure" || !later.cancelFinal {
			t.Fatalf("period %s for %s after %s = %+v, want closure cancellation",
				start, registration, tc.name, later)
		}
	}
	if september := obligations["2026-09-01"]; september.state == filing.ObligationCancelled {
		t.Fatalf("September for %s was cancelled by %s: %+v", registration, tc.name, september)
	}
}

func TestF3eClosureMakesEarlierCancellationsFinal(t *testing.T) {
	t.Parallel()
	at := time.Date(2026, 9, 30, 12, 0, 0, 0, time.UTC)
	const registration = "typereg-vat"
	pack, err := testpack.Default(clock.NewFixedClock(at))
	if err != nil {
		t.Fatalf("load pack: %v", err)
	}
	pack.Filing.ObligationHorizonMonths = 4
	pack.Filing.FinalReturn.DueIntervalDays = 30
	pack.Taxes.VAT.FinalReturnDueDays = 30
	reader := &fakeSnapshotReader{responses: map[string]snapshotResponse{
		registration: {snapshot: monthlySnapshotFrom(registration, "2026-06-01", at)},
	}}
	st, receiver := newSuspensionReceiver(t, pack, reader, at)
	startLifecycleRegistration(t, receiver, registration, "2026-06-01")
	proposed := f3cTypeProposed(t, "evt-cessation-f3e", registration, at)
	receiveLifecycle(t, receiver, proposed)
	before := readF3eObligations(t, st, registration)
	for _, start := range []string{"2026-10-01", "2026-11-01", "2026-12-01"} {
		got := before[start]
		if got.state != filing.ObligationCancelled || got.cancelReason != "cessation" ||
			got.cancelFinal {
			t.Fatalf("period %s after cessation = %+v, want non-final cessation cancellation", start, got)
		}
	}
	closure := f3eClosureEvent(t, "evt-close-after-cessation-f3e",
		filing.EventTypeTypeRegistrationClosed, "type_registration_closed",
		registration, "closed", "2026-09-30")
	receiveLifecycle(t, receiver, closure)
	after := readF3eObligations(t, st, registration)
	for _, start := range []string{"2026-10-01", "2026-11-01", "2026-12-01"} {
		got := after[start]
		if got.state != filing.ObligationCancelled || got.cancelReason != "cessation" ||
			!got.cancelFinal || got.revision != before[start].revision+1 {
			t.Fatalf("period %s after closure = %+v, want earlier cessation cancellation made final", start, got)
		}
	}
	var cancelledEvents int
	if err := st.QueryRow(t.Context(),
		`SELECT count(*) FROM outbox WHERE event_type = $1 AND data->>'source_event' = $2`,
		filing.EventType(filing.ActionObligationCancelled), closure.ID).Scan(&cancelledEvents); err != nil {
		t.Fatalf("count closure cancellation events: %v", err)
	}
	if cancelledEvents != 0 {
		t.Fatalf("closure published %d events for already cancelled periods, want 0", cancelledEvents)
	}
}

func TestF3eMalformedClosureEventsRefusedWithoutChange(t *testing.T) {
	t.Parallel()
	at := time.Date(2026, 9, 30, 12, 0, 0, 0, time.UTC)
	const registration = "typereg-vat"
	st, receiver, _ := f3eSetup(t, at, registration)
	before := f3eFootprint(t, st)
	cases := []struct {
		name  string
		event func() filing.Event
	}{
		{"type closure missing registration", func() filing.Event {
			e := f3eClosureEvent(t, "evt-bad-f3e-type", filing.EventTypeTypeRegistrationClosed,
				"type_registration_closed", registration, "closed", "2026-09-30")
			editLifecyclePayload(t, &e, func(p map[string]any) { delete(p, "registration_reference") })
			return e
		}},
		{"type closure invalid effective date", func() filing.Event {
			return f3eClosureEvent(t, "evt-bad-f3e-date", filing.EventTypeTypeRegistrationClosed,
				"type_registration_closed", registration, "closed", "not-a-day")
		}},
		{"taxpayer closure missing taxpayer", func() filing.Event {
			e := f3eClosureEvent(t, "evt-bad-f3e-taxpayer",
				filing.EventTypeTaxpayerDeregistered, "taxpayer_deregistered",
				"", "deregistered", "2026-09-30")
			editLifecyclePayload(t, &e, func(p map[string]any) { delete(p, "taxpayer_reference") })
			return e
		}},
		{"deceased missing effective date", func() filing.Event {
			e := f3eClosureEvent(t, "evt-bad-f3e-deceased",
				filing.EventTypeTaxpayerDeceased, "taxpayer_deceased",
				"", "deceased", "2026-09-30")
			editLifecyclePayload(t, &e, func(p map[string]any) { delete(p, "effective_date") })
			return e
		}},
	}
	for _, tc := range cases {
		err := receiver.Receive(t.Context(), filing.Destination, tc.event())
		if !errors.Is(err, domain.ErrMalformedPayload) {
			t.Fatalf("%s error = %v, want malformed payload", tc.name, err)
		}
		if got := f3eFootprint(t, st); got != before {
			t.Fatalf("%s changed footprint:\nbefore=%s\nafter=%s", tc.name, before, got)
		}
	}
}
