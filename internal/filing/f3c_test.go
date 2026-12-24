package filing_test

import (
	"encoding/json"
	"errors"
	"net/http"
	"testing"
	"time"

	"github.com/mtjikuzu/civiclevy/internal/auth"
	"github.com/mtjikuzu/civiclevy/internal/clock"
	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/domain"
	"github.com/mtjikuzu/civiclevy/internal/filing"
	"github.com/mtjikuzu/civiclevy/internal/store"
)

func f3cSetup(t *testing.T, interval int,
) (*store.Store, *filing.ViewReceiver, *countrypack.Pack, string, time.Time) {
	t.Helper()
	pack := f1dReferencePack(t)
	pack.Filing.ObligationHorizonMonths = 4
	pack.Filing.FinalReturn.DueIntervalDays = interval
	pack.Taxes.VAT.FinalReturnDueDays = interval
	at := time.Date(2026, 9, 20, 12, 0, 0, 0, time.UTC)
	const registration = "typereg-vat"
	reader := &fakeSnapshotReader{responses: map[string]snapshotResponse{
		registration: {snapshot: monthlySnapshotFrom(registration, "2026-06-01", at)},
	}}
	st, receiver := newSuspensionReceiver(t, pack, reader, at)
	startLifecycleRegistration(t, receiver, registration, "2026-06-01")
	return st, receiver, pack, registration, at
}

type f3cEventSpec struct {
	id, eventType, action, registration, taxpayer, day string
	at                                                 time.Time
}

func f3cStatusEvent(t *testing.T, spec f3cEventSpec) filing.Event {
	t.Helper()
	target, targetKind, subject := spec.registration, "type-registration", spec.registration
	payload := map[string]any{
		"schema_id": "TransitionData", "schema_version": 1,
		"action": spec.action, "target": target, "target_kind": targetKind,
		"revision": 2, "previous_state": "active", "next_state": "active",
		"changed_fields": []string{}, "effective_date": spec.day,
		"taxpayer_reference": spec.taxpayer, "actor": "principal-maker-a", "office": "B",
	}
	if spec.registration == "" {
		target, targetKind, subject = spec.taxpayer, "taxpayer", spec.taxpayer
		payload["target"] = target
		payload["target_kind"] = targetKind
	} else {
		payload["registration_reference"] = spec.registration
	}
	return filing.Event{
		ID: spec.id, Source: "urn:civiclevy:registry", Type: spec.eventType, Subject: subject,
		Time: spec.at, Data: inboxPayload(t, payload),
	}
}

func f3cTypeProposed(t *testing.T, id, registration string, at time.Time) filing.Event {
	t.Helper()
	return f3cStatusEvent(t, f3cEventSpec{
		id: id, eventType: filing.EventTypeTypeStatusProposed,
		action: "type_status_proposed", registration: registration,
		taxpayer: "taxpayer-1", day: "2026-09-18", at: at,
	})
}

type f3cObligation struct {
	periodStart  string
	periodEnd    string
	opensOn      string
	statutoryDue string
	effectiveDue string
	extendedDue  string
	state        string
	cancelReason string
	finalPeriod  bool
	originalEnd  string
	originalDue  string
	filedReturn  string
	reviewFlag   string
	revision     int
}

func readF3cObligation(t *testing.T, st *store.Store, reference string) f3cObligation {
	t.Helper()
	var o f3cObligation
	if err := st.QueryRow(t.Context(),
		`SELECT period_start, period_end, opens_on, statutory_due_date,
		        effective_due_date, extended_due_date, state, cancel_reason,
		        final_period, original_period_end, original_due_date, filed_return,
		        review_flag, revision
		 FROM obligation WHERE reference = $1`, reference).
		Scan(&o.periodStart, &o.periodEnd, &o.opensOn, &o.statutoryDue,
			&o.effectiveDue, &o.extendedDue, &o.state, &o.cancelReason,
			&o.finalPeriod, &o.originalEnd, &o.originalDue, &o.filedReturn,
			&o.reviewFlag, &o.revision); err != nil {
		t.Fatalf("read F3c obligation %s: %v", reference, err)
	}
	return o
}

func TestF3cCessationClipsFinalPeriodAndCancelsLater(t *testing.T) {
	t.Parallel()
	st, receiver, pack, registration, at := f3cSetup(t, 30)
	event := f3cTypeProposed(t, "evt-cessation-f3c", registration, at)
	receiveLifecycle(t, receiver, event)

	september := readF3cObligation(t, st,
		filing.ObligationReference(registration, "vat_monthly", "2026-09-01"))
	if september.periodStart != "2026-09-01" || september.periodEnd != "2026-09-19" ||
		september.opensOn != "2026-09-19" || september.statutoryDue != "2026-10-20" ||
		september.effectiveDue != "2026-10-20" || september.state != filing.ObligationScheduled ||
		!september.finalPeriod || september.originalEnd != "2026-10-01" ||
		september.originalDue != "2026-10-20" || september.revision != 2 ||
		september.reviewFlag != "" {
		t.Fatalf("September after cessation = %+v, want clipped final period due 2026-10-20", september)
	}
	for _, start := range []string{"2026-10-01", "2026-11-01", "2026-12-01"} {
		later := readF3cObligation(t, st,
			filing.ObligationReference(registration, "vat_monthly", start))
		if later.state != filing.ObligationCancelled || later.cancelReason != "cessation" ||
			later.revision != 2 || later.finalPeriod {
			t.Fatalf("period %s after cessation = %+v, want cancelled with cause cessation", start, later)
		}
	}
	assertF3cEvents(t, st, event.ID, 1, 3)
	assertF3cHistoryCause(t, st, registration, "final_period", 1)
	assertF3cMovedHistory(t, st, registration, "cancelled", "cessation", 3)

	handler := filing.NewObligationHandler(st, pack, clock.NewFixedClock(at))
	checker := auth.Principal{
		ID: "principal-checker-b", Roles: []auth.Role{auth.RoleChecker},
		Office: "B", Offices: []auth.Office{"B"}, Segments: []string{"large"},
	}
	view := decodeObligationView(t, obligationRead(t, handler, checker, http.MethodGet,
		"/api/v1/obligations/"+septemberReference(registration)))
	if !view.FinalPeriod || view.OriginalPeriodEnd != "2026-10-01" ||
		view.PeriodEnd != "2026-09-19" || view.State != filing.ObligationOpen ||
		view.ReviewFlag != "" {
		t.Fatalf("officer final-period read = %+v", view)
	}
}

func septemberReference(registration string) string {
	return filing.ObligationReference(registration, "vat_monthly", "2026-09-01")
}

func TestF3cFiledFinalPeriodIsLeftUnchangedAndFlagged(t *testing.T) {
	t.Parallel()
	st, receiver, pack, registration, at := f3cSetup(t, 30)
	reference := septemberReference(registration)
	before := readF3cObligation(t, st, reference)
	if _, err := st.Exec(t.Context(),
		`UPDATE obligation SET state = 'filed', filed_return = 'return-sep' WHERE reference = $1`,
		reference); err != nil {
		t.Fatalf("mark September filed: %v", err)
	}
	event := f3cTypeProposed(t, "evt-cessation-filed-f3c", registration, at)
	receiveLifecycle(t, receiver, event)

	after := readF3cObligation(t, st, reference)
	if after.periodStart != before.periodStart || after.periodEnd != before.periodEnd ||
		after.opensOn != before.opensOn || after.statutoryDue != before.statutoryDue ||
		after.effectiveDue != before.effectiveDue || after.extendedDue != before.extendedDue ||
		after.state != "filed" || after.filedReturn != "return-sep" ||
		after.finalPeriod || after.originalEnd != "" || after.originalDue != "" ||
		after.reviewFlag != filing.ReviewFlagFinalPeriodMismatch || after.revision != 2 {
		t.Fatalf("filed final period after cessation = %+v, want period unchanged and flagged", after)
	}
	for _, start := range []string{"2026-10-01", "2026-11-01", "2026-12-01"} {
		later := readF3cObligation(t, st,
			filing.ObligationReference(registration, "vat_monthly", start))
		if later.state != filing.ObligationCancelled || later.cancelReason != "cessation" {
			t.Fatalf("later period %s after filed cessation = %+v, want cancelled", start, later)
		}
	}
	assertF3cEvents(t, st, event.ID, 0, 3)
	assertF3cHistoryCause(t, st, registration, "final_period", 0)

	handler := filing.NewObligationHandler(st, pack, clock.NewFixedClock(at))
	checker := auth.Principal{
		ID: "principal-checker-b", Roles: []auth.Role{auth.RoleChecker},
		Office: "B", Offices: []auth.Office{"B"}, Segments: []string{"large"},
	}
	view := decodeObligationView(t, obligationRead(t, handler, checker, http.MethodGet,
		"/api/v1/obligations/"+reference))
	if view.ReviewFlag != filing.ReviewFlagFinalPeriodMismatch || view.FinalPeriod ||
		view.OriginalPeriodEnd != "" || view.PeriodEnd != before.periodEnd {
		t.Fatalf("officer flagged filed period = %+v", view)
	}
}

func TestF3cTaxpayerStatusProposedAppliesToEveryRegistration(t *testing.T) {
	t.Parallel()
	pack := f1dReferencePack(t)
	pack.Filing.ObligationHorizonMonths = 4
	pack.Filing.FinalReturn.DueIntervalDays = 30
	pack.Taxes.VAT.FinalReturnDueDays = 30
	at := time.Date(2026, 9, 20, 12, 0, 0, 0, time.UTC)
	const first, second = "typereg-vat-a", "typereg-vat-b"
	reader := &fakeSnapshotReader{responses: map[string]snapshotResponse{
		first:  {snapshot: monthlySnapshotFrom(first, "2026-06-01", at)},
		second: {snapshot: monthlySnapshotFrom(second, "2026-06-01", at)},
	}}
	st, receiver := newSuspensionReceiver(t, pack, reader, at)
	startLifecycleRegistration(t, receiver, first, "2026-06-01")
	startLifecycleRegistration(t, receiver, second, "2026-06-01")
	event := f3cStatusEvent(t, f3cEventSpec{
		id: "evt-taxpayer-status-f3c", eventType: filing.EventTypeTaxpayerStatusProposed,
		action: "taxpayer_status_proposed", taxpayer: "taxpayer-1", day: "2026-09-18", at: at,
	})
	receiveLifecycle(t, receiver, event)
	for _, registration := range []string{first, second} {
		september := readF3cObligation(t, st,
			filing.ObligationReference(registration, "vat_monthly", "2026-09-01"))
		if september.periodEnd != "2026-09-19" || !september.finalPeriod ||
			september.effectiveDue != "2026-10-20" {
			t.Fatalf("September for %s = %+v, want clipped final period", registration, september)
		}
		for _, start := range []string{"2026-10-01", "2026-11-01", "2026-12-01"} {
			later := readF3cObligation(t, st,
				filing.ObligationReference(registration, "vat_monthly", start))
			if later.state != filing.ObligationCancelled || later.cancelReason != "cessation" {
				t.Fatalf("period %s for %s = %+v, want cancelled", start, registration, later)
			}
		}
	}
	assertF3cEvents(t, st, event.ID, 2, 6)
	before := suspensionFootprint(t, st)
	if err := receiver.Receive(t.Context(), filing.Destination, event); err != nil {
		t.Fatalf("redeliver taxpayer status proposed: %v", err)
	}
	if after := suspensionFootprint(t, st); after != before {
		t.Fatalf("redelivery changed footprint:\nbefore=%s\nafter=%s", before, after)
	}
}

func TestF3cMalformedStatusProposedRefusedWithoutChange(t *testing.T) {
	t.Parallel()
	st, receiver, _, registration, at := f3cSetup(t, 30)
	before := suspensionFootprint(t, st)
	cases := []struct {
		name  string
		event func() filing.Event
	}{
		{"type missing registration", func() filing.Event {
			e := f3cTypeProposed(t, "evt-bad-f3c", registration, at)
			editLifecyclePayload(t, &e, func(p map[string]any) { delete(p, "registration_reference") })
			return e
		}},
		{"type missing effective date", func() filing.Event {
			e := f3cTypeProposed(t, "evt-bad-f3c", registration, at)
			editLifecyclePayload(t, &e, func(p map[string]any) { delete(p, "effective_date") })
			return e
		}},
		{"type invalid effective date", func() filing.Event {
			e := f3cTypeProposed(t, "evt-bad-f3c", registration, at)
			editLifecyclePayload(t, &e, func(p map[string]any) { p["effective_date"] = "2026-02-30" })
			return e
		}},
		{"type action mismatch", func() filing.Event {
			e := f3cTypeProposed(t, "evt-bad-f3c", registration, at)
			editLifecyclePayload(t, &e, func(p map[string]any) { p["action"] = "type_status_cancelled" })
			return e
		}},
		{"taxpayer missing reference", func() filing.Event {
			e := f3cStatusEvent(t, f3cEventSpec{
				id: "evt-bad-f3c", eventType: filing.EventTypeTaxpayerStatusProposed,
				action: "taxpayer_status_proposed", taxpayer: "taxpayer-1", day: "2026-09-18", at: at,
			})
			editLifecyclePayload(t, &e, func(p map[string]any) { delete(p, "taxpayer_reference") })
			return e
		}},
		{"taxpayer invalid date", func() filing.Event {
			return f3cStatusEvent(t, f3cEventSpec{
				id: "evt-bad-f3c", eventType: filing.EventTypeTaxpayerStatusProposed,
				action: "taxpayer_status_proposed", taxpayer: "taxpayer-1", day: "not-a-day", at: at,
			})
		}},
	}
	for _, tc := range cases {
		err := receiver.Receive(t.Context(), filing.Destination, tc.event())
		if !errors.Is(err, domain.ErrMalformedPayload) {
			t.Fatalf("%s error = %v, want malformed-payload", tc.name, err)
		}
		if after := suspensionFootprint(t, st); after != before {
			t.Fatalf("%s changed state:\nbefore=%s\nafter=%s", tc.name, before, after)
		}
	}
}

func TestF3cStatusWithoutViewIsIgnored(t *testing.T) {
	t.Parallel()
	pack := f1dReferencePack(t)
	pack.Filing.FinalReturn.DueIntervalDays = 30
	at := time.Date(2026, 9, 20, 12, 0, 0, 0, time.UTC)
	st, receiver := newSuspensionReceiver(t, pack, nil, at)
	for _, event := range []filing.Event{
		f3cTypeProposed(t, "evt-no-view-type-f3c", "typereg-absent", at),
		f3cStatusEvent(t, f3cEventSpec{
			id: "evt-no-view-taxpayer-f3c", eventType: filing.EventTypeTaxpayerStatusProposed,
			action: "taxpayer_status_proposed", taxpayer: "taxpayer-absent", day: "2026-09-18", at: at,
		}),
	} {
		if err := receiver.Receive(t.Context(), filing.Destination, event); err != nil {
			t.Fatalf("receive %s without view: %v", event.Type, err)
		}
	}
	var count int
	if err := st.QueryRow(t.Context(), `SELECT count(*) FROM obligation`).Scan(&count); err != nil {
		t.Fatalf("count obligations: %v", err)
	}
	if count != 0 {
		t.Fatalf("obligations without view = %d, want 0", count)
	}
}

func assertF3cEvents(t *testing.T, st *store.Store, sourceEvent string,
	wantDue, wantCancelled int,
) {
	t.Helper()
	assertF3cDueEvents(t, st, wantDue)
	assertF3cCancelledEvents(t, st, sourceEvent, wantCancelled)
}

func assertF3cDueEvents(t *testing.T, st *store.Store, want int) {
	t.Helper()
	rows, err := st.Query(t.Context(),
		`SELECT data FROM outbox WHERE event_type = $1 ORDER BY sequence`,
		filing.EventType(filing.ActionObligationDueDateChanged))
	if err != nil {
		t.Fatalf("query due date events: %v", err)
	}
	defer rows.Close()
	count := 0
	for rows.Next() {
		var raw []byte
		if err := rows.Scan(&raw); err != nil {
			t.Fatalf("scan due date event: %v", err)
		}
		var payload filing.ObligationDueDateChangedPayload
		if err := json.Unmarshal(raw, &payload); err != nil {
			t.Fatalf("decode due date event: %v", err)
		}
		if payload.Cause != filing.ObligationDueDateCauseFinalPeriod ||
			payload.Obligation == "" || payload.PreviousDueDate == "" ||
			payload.NewDueDate == "" {
			t.Fatalf("due date payload = %+v", payload)
		}
		count++
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("iterate due date events: %v", err)
	}
	if count != want {
		t.Fatalf("due date changed events = %d, want %d", count, want)
	}
}

func assertF3cCancelledEvents(t *testing.T, st *store.Store, sourceEvent string, want int) {
	t.Helper()
	rows, err := st.Query(t.Context(),
		`SELECT data FROM outbox WHERE event_type = $1 ORDER BY sequence`,
		filing.EventType(filing.ActionObligationCancelled))
	if err != nil {
		t.Fatalf("query cancellation events: %v", err)
	}
	defer rows.Close()
	count := 0
	for rows.Next() {
		var raw []byte
		if err := rows.Scan(&raw); err != nil {
			t.Fatalf("scan cancellation event: %v", err)
		}
		var payload filing.ObligationCancelledPayload
		if err := json.Unmarshal(raw, &payload); err != nil {
			t.Fatalf("decode cancellation event: %v", err)
		}
		if payload.Cause != "cessation" || payload.SourceEvent != sourceEvent ||
			payload.Obligation == "" {
			t.Fatalf("cancellation payload = %+v", payload)
		}
		count++
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("iterate cancellation events: %v", err)
	}
	if count != want {
		t.Fatalf("cancellation events = %d, want %d", count, want)
	}
}

func assertF3cHistoryCause(t *testing.T, st *store.Store, registration, cause string, want int) {
	t.Helper()
	var count int
	if err := st.QueryRow(t.Context(),
		`SELECT count(*) FROM obligation_history h JOIN obligation o ON o.reference = h.obligation
		 WHERE o.registration_reference = $1 AND h.cause = $2`,
		registration, cause).Scan(&count); err != nil {
		t.Fatalf("count F3c history cause: %v", err)
	}
	if count != want {
		t.Fatalf("history rows cause %s = %d, want %d", cause, count, want)
	}
}

func assertF3cMovedHistory(t *testing.T, st *store.Store, registration, toState, cause string,
	want int,
) {
	t.Helper()
	var count int
	if err := st.QueryRow(t.Context(),
		`SELECT count(*) FROM obligation_history h JOIN obligation o ON o.reference = h.obligation
		 WHERE o.registration_reference = $1 AND h.to_state = $2 AND h.cause = $3`,
		registration, toState, cause).Scan(&count); err != nil {
		t.Fatalf("count F3c history: %v", err)
	}
	if count != want {
		t.Fatalf("history rows to %s cause %s = %d, want %d", toState, cause, count, want)
	}
}
