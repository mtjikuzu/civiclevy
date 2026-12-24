package filing_test

import (
	"encoding/json"
	"errors"
	"net/http"
	"strconv"
	"testing"
	"time"

	"github.com/mtjikuzu/civiclevy/internal/auth"
	"github.com/mtjikuzu/civiclevy/internal/clock"
	"github.com/mtjikuzu/civiclevy/internal/domain"
	"github.com/mtjikuzu/civiclevy/internal/filing"
	"github.com/mtjikuzu/civiclevy/internal/store"
)

func f3dRestoreEvent(t *testing.T, id, eventType, action, registration string,
	day string, at time.Time,
) filing.Event {
	t.Helper()
	return f3cStatusEvent(t, f3cEventSpec{
		id: id, eventType: eventType, action: action,
		registration: registration, taxpayer: "taxpayer-1", day: day, at: at,
	})
}

func f3dStateFootprint(t *testing.T, st *store.Store) string {
	t.Helper()
	var obligations string
	if err := st.QueryRow(t.Context(),
		`SELECT COALESCE(string_agg(concat_ws(':', reference, period_start, period_end,
		        opens_on, statutory_due_date, effective_due_date, extended_due_date,
		        state, cancel_reason, final_period, original_period_end,
		        original_due_date, filed_return, review_flag, revision),
		        ',' ORDER BY reference), '')
		 FROM obligation`).Scan(&obligations); err != nil {
		t.Fatalf("read full obligation footprint: %v", err)
	}
	return obligations + "|" + suspensionFootprintExcludingInbox(t, st)
}

func f3dFootprint(t *testing.T, st *store.Store) string {
	t.Helper()
	return f3dStateFootprint(t, st) + "|inbox=" + strconv.Itoa(filingInboxCount(t, st))
}

func assertF3dRestoredPeriods(t *testing.T, st *store.Store, registration string) {
	t.Helper()
	september := readF3cObligation(t, st, septemberReference(registration))
	if september.periodStart != "2026-09-01" || september.periodEnd != "2026-10-01" ||
		september.opensOn != "2026-10-01" || september.statutoryDue != "2026-10-20" ||
		september.effectiveDue != "2026-10-20" || september.extendedDue != "" ||
		september.state != filing.ObligationScheduled || september.cancelReason != "" ||
		september.finalPeriod || september.originalEnd != "" || september.originalDue != "" ||
		september.filedReturn != "" || september.reviewFlag != "" || september.revision != 3 {
		t.Fatalf("September after restoration = %+v, want full month due 2026-10-20", september)
	}
	for _, start := range []string{"2026-10-01", "2026-11-01", "2026-12-01"} {
		later := readF3cObligation(t, st,
			filing.ObligationReference(registration, "vat_monthly", start))
		if later.state != filing.ObligationScheduled || later.cancelReason != "" ||
			later.finalPeriod || later.revision != 3 {
			t.Fatalf("period %s after restoration = %+v, want scheduled with cleared cancellation",
				start, later)
		}
	}
}

func assertF3dEvents(t *testing.T, st *store.Store, restoreID string,
	wantDue, wantRestored int,
) {
	t.Helper()
	assertF3dDueEvents(t, st, wantDue)
	rows, err := st.Query(t.Context(),
		`SELECT data FROM outbox WHERE event_type = $1 ORDER BY sequence`,
		filing.EventType(filing.ActionObligationRestored))
	if err != nil {
		t.Fatalf("query restored events: %v", err)
	}
	defer rows.Close()
	count := 0
	for rows.Next() {
		var raw []byte
		if err := rows.Scan(&raw); err != nil {
			t.Fatalf("scan restored event: %v", err)
		}
		var payload filing.ObligationRestoredPayload
		if err := json.Unmarshal(raw, &payload); err != nil {
			t.Fatalf("decode restored event: %v", err)
		}
		if payload.Cause != "restoration" || payload.SourceEvent != restoreID ||
			payload.Obligation == "" {
			t.Fatalf("restored payload = %+v, want cause restoration from %s", payload, restoreID)
		}
		count++
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("iterate restored events: %v", err)
	}
	if count != wantRestored {
		t.Fatalf("restored events = %d, want %d", count, wantRestored)
	}
}

func assertF3dDueEvents(t *testing.T, st *store.Store, want int) {
	t.Helper()
	rows, err := st.Query(t.Context(),
		`SELECT data FROM outbox WHERE event_type = $1 ORDER BY sequence`,
		filing.EventType(filing.ActionObligationDueDateChanged))
	if err != nil {
		t.Fatalf("query due date events: %v", err)
	}
	defer rows.Close()
	finalPeriod, restoration := 0, 0
	for rows.Next() {
		var raw []byte
		if err := rows.Scan(&raw); err != nil {
			t.Fatalf("scan due date event: %v", err)
		}
		var payload filing.ObligationDueDateChangedPayload
		if err := json.Unmarshal(raw, &payload); err != nil {
			t.Fatalf("decode due date event: %v", err)
		}
		switch payload.Cause {
		case filing.ObligationDueDateCauseFinalPeriod:
			finalPeriod++
		case "restoration":
			restoration++
			if payload.PreviousDueDate == "" || payload.NewDueDate == "" ||
				payload.Obligation == "" {
				t.Fatalf("restoration due date payload = %+v", payload)
			}
		default:
			t.Fatalf("unexpected due date cause %+v", payload)
		}
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("iterate due date events: %v", err)
	}
	if finalPeriod+restoration != want || finalPeriod != restoration {
		t.Fatalf("due date events final_period=%d restoration=%d, want %d total and paired",
			finalPeriod, restoration, want)
	}
}

func assertF3dDueRestored(t *testing.T, st *store.Store, previous, next string) {
	t.Helper()
	var raw []byte
	if err := st.QueryRow(t.Context(),
		`SELECT data FROM outbox WHERE event_type = $1 AND data->>'cause' = 'restoration'
		 ORDER BY sequence LIMIT 1`,
		filing.EventType(filing.ActionObligationDueDateChanged)).Scan(&raw); err != nil {
		t.Fatalf("read restoration due date event: %v", err)
	}
	var payload filing.ObligationDueDateChangedPayload
	if err := json.Unmarshal(raw, &payload); err != nil {
		t.Fatalf("decode restoration due date event: %v", err)
	}
	if payload.PreviousDueDate != previous || payload.NewDueDate != next {
		t.Fatalf("restoration due date payload = %+v, want %s -> %s", payload, previous, next)
	}
}

func TestF3dRestoreUndoesCessationAndRedeliveryIsIdempotent(t *testing.T) {
	t.Parallel()
	st, receiver, _, registration, at := f3cSetup(t, 45)
	receiveLifecycle(t, receiver, f3cTypeProposed(t, "evt-cessation-f3d", registration, at))
	restore := f3dRestoreEvent(t, "evt-restore-f3d", filing.EventTypeTypeStatusRejected,
		"type_status_rejected", registration, "2026-09-20", at)
	receiveLifecycle(t, receiver, restore)

	assertF3dRestoredPeriods(t, st, registration)
	assertF3dEvents(t, st, restore.ID, 2, 3)
	assertF3dDueRestored(t, st, "2026-11-04", "2026-10-20")
	assertF3cHistoryCause(t, st, registration, "restoration", 4)
	before := f3dFootprint(t, st)
	if err := receiver.Receive(t.Context(), filing.Destination, restore); err != nil {
		t.Fatalf("redeliver restore: %v", err)
	}
	if after := f3dFootprint(t, st); after != before {
		t.Fatalf("redelivery changed state:\nbefore=%s\nafter=%s", before, after)
	}
}

func TestF3dRejectedCaseKeepsClippedReturnAndFlagsFullMonth(t *testing.T) {
	t.Parallel()
	st, receiver, pack, registration, at := f3cSetup(t, 30)
	receiveLifecycle(t, receiver, f3dRestoreEvent(t, "evt-cessation-taxpayer-f3d",
		filing.EventTypeTaxpayerStatusProposed, "taxpayer_status_proposed", "",
		"2026-09-18", at))
	reference := septemberReference(registration)
	if _, err := st.Exec(t.Context(),
		`UPDATE obligation SET state = 'filed', filed_return = 'return-final-sep',
		        first_filed_on = '2026-09-25' WHERE reference = $1`, reference); err != nil {
		t.Fatalf("mark clipped September filed: %v", err)
	}
	restore := f3dRestoreEvent(t, "evt-reject-taxpayer-f3d",
		filing.EventTypeTaxpayerStatusRejected, "taxpayer_status_rejected", "",
		"2026-09-26", at)
	receiveLifecycle(t, receiver, restore)

	september := readF3cObligation(t, st, reference)
	if september.periodStart != "2026-09-01" || september.periodEnd != "2026-10-01" ||
		september.opensOn != "2026-10-01" || september.statutoryDue != "2026-10-20" ||
		september.effectiveDue != "2026-10-20" || september.state != "filed" ||
		september.filedReturn != "return-final-sep" || september.finalPeriod ||
		september.originalEnd != "" || september.originalDue != "" ||
		september.reviewFlag != filing.ReviewFlagFinalPeriodMismatch || september.revision != 3 {
		t.Fatalf("filed clipped September after reject = %+v, want full month filed and flagged",
			september)
	}
	assertF3dEvents(t, st, restore.ID, 2, 3)
	for _, start := range []string{"2026-10-01", "2026-11-01", "2026-12-01"} {
		later := readF3cObligation(t, st,
			filing.ObligationReference(registration, "vat_monthly", start))
		if later.state != filing.ObligationScheduled || later.cancelReason != "" ||
			later.revision != 3 {
			t.Fatalf("period %s after rejected case = %+v, want restored", start, later)
		}
	}
	handler := filing.NewObligationHandler(st, pack, clock.NewFixedClock(at))
	checker := auth.Principal{
		ID: "principal-checker-b", Roles: []auth.Role{auth.RoleChecker},
		Office: "B", Offices: []auth.Office{"B"}, Segments: []string{"large"},
	}
	view := decodeObligationView(t, obligationRead(t, handler, checker, http.MethodGet,
		"/api/v1/obligations/"+reference))
	if view.ReviewFlag != filing.ReviewFlagFinalPeriodMismatch ||
		view.PeriodEnd != "2026-10-01" || view.FinalPeriod || view.State != "filed" {
		t.Fatalf("officer restored filed period = %+v", view)
	}
}

func TestF3dRestoreAppliesToEveryRegistrationOfTaxpayer(t *testing.T) {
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
	receiveLifecycle(t, receiver, f3dRestoreEvent(t, "evt-taxpayer-proposed-f3d",
		filing.EventTypeTaxpayerStatusProposed, "taxpayer_status_proposed", "",
		"2026-09-18", at))
	restore := f3dRestoreEvent(t, "evt-withdraw-taxpayer-f3d",
		filing.EventTypeTaxpayerStatusWithdrawn, "taxpayer_status_withdrawn", "",
		"2026-09-21", at)
	receiveLifecycle(t, receiver, restore)
	for _, registration := range []string{first, second} {
		september := readF3cObligation(t, st, septemberReference(registration))
		if september.periodEnd != "2026-10-01" || september.finalPeriod ||
			september.effectiveDue != "2026-10-20" || september.state != filing.ObligationScheduled {
			t.Fatalf("September for %s after withdrawal = %+v", registration, september)
		}
		for _, start := range []string{"2026-10-01", "2026-11-01", "2026-12-01"} {
			later := readF3cObligation(t, st,
				filing.ObligationReference(registration, "vat_monthly", start))
			if later.state != filing.ObligationScheduled || later.cancelReason != "" {
				t.Fatalf("later %s for %s after withdrawal = %+v", start, registration, later)
			}
		}
	}
	assertF3dEvents(t, st, restore.ID, 4, 6)
}

func TestF3dRestoreWithoutTruncationDoesNothing(t *testing.T) {
	t.Parallel()
	st, receiver, _, registration, at := f3cSetup(t, 30)
	restore := f3dRestoreEvent(t, "evt-restore-no-truncate-f3d",
		filing.EventTypeTypeStatusRejected, "type_status_rejected", registration,
		"2026-09-20", at)
	editLifecyclePayload(t, &restore, func(p map[string]any) { delete(p, "actor") })
	before := f3dStateFootprint(t, st)
	receiveLifecycle(t, receiver, restore)
	if after := f3dStateFootprint(t, st); after != before {
		t.Fatalf("restore without truncation changed state:\nbefore=%s\nafter=%s", before, after)
	}
}

func TestF3dMalformedRestoresRefusedWithoutChange(t *testing.T) {
	t.Parallel()
	st, receiver, _, registration, at := f3cSetup(t, 30)
	before := f3dFootprint(t, st)
	cases := []struct {
		name  string
		event func() filing.Event
	}{
		{"type rejected missing registration", func() filing.Event {
			e := f3dRestoreEvent(t, "evt-bad-f3d", filing.EventTypeTypeStatusRejected,
				"type_status_rejected", registration, "2026-09-20", at)
			editLifecyclePayload(t, &e, func(p map[string]any) { delete(p, "registration_reference") })
			return e
		}},
		{"type rejected missing date", func() filing.Event {
			e := f3dRestoreEvent(t, "evt-bad-f3d", filing.EventTypeTypeStatusRejected,
				"type_status_rejected", registration, "2026-09-20", at)
			editLifecyclePayload(t, &e, func(p map[string]any) { delete(p, "effective_date") })
			return e
		}},
		{"type cancelled invalid date", func() filing.Event {
			e := f3dRestoreEvent(t, "evt-bad-f3d", filing.EventTypeTypeStatusCancelled,
				"type_status_cancelled", registration, "2026-02-30", at)
			return e
		}},
		{"type cancelled action mismatch", func() filing.Event {
			e := f3dRestoreEvent(t, "evt-bad-f3d", filing.EventTypeTypeStatusCancelled,
				"type_status_rejected", registration, "2026-09-20", at)
			return e
		}},
		{"taxpayer rejected missing reference", func() filing.Event {
			e := f3dRestoreEvent(t, "evt-bad-f3d", filing.EventTypeTaxpayerStatusRejected,
				"taxpayer_status_rejected", "", "2026-09-20", at)
			editLifecyclePayload(t, &e, func(p map[string]any) { delete(p, "taxpayer_reference") })
			return e
		}},
		{"taxpayer withdrawn invalid date", func() filing.Event {
			return f3dRestoreEvent(t, "evt-bad-f3d", filing.EventTypeTaxpayerStatusWithdrawn,
				"taxpayer_status_withdrawn", "", "not-a-day", at)
		}},
	}
	for _, tc := range cases {
		err := receiver.Receive(t.Context(), filing.Destination, tc.event())
		if !errors.Is(err, domain.ErrMalformedPayload) {
			t.Fatalf("%s error = %v, want malformed-payload", tc.name, err)
		}
		if after := f3dFootprint(t, st); after != before {
			t.Fatalf("%s changed state:\nbefore=%s\nafter=%s", tc.name, before, after)
		}
	}
}

func TestF3dRestoresWithoutViewAreIgnored(t *testing.T) {
	t.Parallel()
	pack := f1dReferencePack(t)
	pack.Filing.FinalReturn.DueIntervalDays = 30
	at := time.Date(2026, 9, 20, 12, 0, 0, 0, time.UTC)
	st, receiver := newSuspensionReceiver(t, pack, nil, at)
	for _, event := range []filing.Event{
		f3dRestoreEvent(t, "evt-no-view-type-f3d", filing.EventTypeTypeStatusRejected,
			"type_status_rejected", "typereg-absent", "2026-09-20", at),
		f3dRestoreEvent(t, "evt-no-view-taxpayer-f3d", filing.EventTypeTaxpayerStatusWithdrawn,
			"taxpayer_status_withdrawn", "", "2026-09-20", at),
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
