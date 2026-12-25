package filing_test

import (
	"encoding/json"
	"errors"
	"testing"
	"time"

	"github.com/mtjikuzu/civiclevy/internal/clock"
	"github.com/mtjikuzu/civiclevy/internal/domain"
	"github.com/mtjikuzu/civiclevy/internal/filing"
	"github.com/mtjikuzu/civiclevy/internal/store"
)

var (
	reliefPlacedEventTime = time.Date(2027, 5, 20, 8, 30, 0, 0, time.UTC)
	reliefLiftedEventTime = time.Date(2027, 6, 1, 8, 30, 0, 0, time.UTC)
)

func reliefHoldEvent(t *testing.T, id, eventType, source string, at time.Time,
	data json.RawMessage,
) filing.Event {
	t.Helper()
	return filing.Event{
		ID: id, Source: source, Type: eventType,
		Subject: "CLREG-0000000000000001", Time: at, Data: data,
	}
}

func placedReliefHoldEvent(t *testing.T, id string) filing.Event {
	t.Helper()
	return reliefHoldEvent(t, id, filing.EventTypeReliefHoldPlaced, filing.EnforcementSource,
		reliefPlacedEventTime, readHandoffFixture(t, "relief_hold_placed.json"))
}

func liftedReliefHoldEvent(t *testing.T, id string) filing.Event {
	t.Helper()
	return reliefHoldEvent(t, id, filing.EventTypeReliefHoldLifted, filing.EnforcementSource,
		reliefLiftedEventTime, readHandoffFixture(t, "relief_hold_lifted.json"))
}

func newReliefHoldInbox(st *store.Store) *filing.Inbox {
	projector := filing.NewReliefHoldProjector()
	return filing.NewInbox(st, clock.NewFixedClock(reliefPlacedEventTime),
		filing.WithInboxApply(projector.Apply))
}

func reliefHoldRowCount(t *testing.T, st *store.Store) int {
	t.Helper()
	var count int
	if err := st.QueryRow(t.Context(), `SELECT count(*) FROM relief_hold_view`).Scan(&count); err != nil {
		t.Fatalf("count relief_hold_view: %v", err)
	}
	return count
}

func TestF6cReliefHoldPlacedThenLiftedShowsBothInstants(t *testing.T) {
	t.Parallel()
	st := openFilingTestStore(t)
	inbox := newReliefHoldInbox(st)
	if err := inbox.Receive(t.Context(), filing.Destination, placedReliefHoldEvent(t, "evt-hold-placed-1")); err != nil {
		t.Fatalf("receive placed hold: %v", err)
	}
	if err := inbox.Receive(t.Context(), filing.Destination, liftedReliefHoldEvent(t, "evt-hold-lifted-1")); err != nil {
		t.Fatalf("receive lifted hold: %v", err)
	}
	holds := filing.NewReliefHolds(st, f1dReferencePack(t))
	held, found, err := holds.Hold(t.Context(), reliefHoldReference)
	if err != nil || !found {
		t.Fatalf("load relief hold = %+v found=%v err=%v", held, found, err)
	}
	if held.HoldReference != reliefHoldReference ||
		held.RegistrationReference != "CLREG-0000000000000001" ||
		held.TaxpayerReference != "TP-000001" || held.TaxType != "vat" ||
		!held.PlacedAt.Equal(time.Date(2027, 5, 20, 8, 0, 0, 0, time.UTC)) ||
		!held.LiftedAt.Equal(time.Date(2027, 6, 1, 8, 0, 0, 0, time.UTC)) {
		t.Fatalf("relief hold view = %+v", held)
	}
	if got := reliefHoldRowCount(t, st); got != 1 {
		t.Fatalf("relief_hold_view rows = %d, want 1", got)
	}
	all, err := holds.Holds(t.Context())
	if err != nil || len(all) != 1 || all[0].HoldReference != reliefHoldReference {
		t.Fatalf("relief holds = %+v, %v; want one", all, err)
	}
	if got := countInboxEvents(t, st); got != 2 {
		t.Fatalf("inbox_event rows = %d, want 2", got)
	}
	checkpoint, found, err := holds.Checkpoint(t.Context(), filing.EnforcementSource)
	if err != nil || !found || !checkpoint.Equal(reliefLiftedEventTime) {
		t.Fatalf("checkpoint = %s found=%v err=%v, want %s",
			checkpoint, found, err, reliefLiftedEventTime)
	}
}

func TestF6cReliefHoldDeliveredTwiceLeavesOneRow(t *testing.T) {
	t.Parallel()
	st := openFilingTestStore(t)
	inbox := newReliefHoldInbox(st)
	placed := placedReliefHoldEvent(t, "evt-hold-repeated")
	for range 3 {
		if err := inbox.Receive(t.Context(), filing.Destination, placed); err != nil {
			t.Fatalf("receive repeated placed hold: %v", err)
		}
	}
	lifted := liftedReliefHoldEvent(t, "evt-hold-lift-repeated")
	for range 2 {
		if err := inbox.Receive(t.Context(), filing.Destination, lifted); err != nil {
			t.Fatalf("receive repeated lifted hold: %v", err)
		}
	}
	if got := reliefHoldRowCount(t, st); got != 1 {
		t.Fatalf("relief_hold_view rows after repeats = %d, want 1", got)
	}
	if got := countInboxEvents(t, st); got != 2 {
		t.Fatalf("inbox_event rows after repeats = %d, want 2", got)
	}
	var duplicated string
	if err := st.QueryRow(t.Context(),
		`SELECT hold_reference FROM relief_hold_view WHERE hold_reference = $1`,
		reliefHoldReference).Scan(&duplicated); err != nil || duplicated != reliefHoldReference {
		t.Fatalf("stored hold reference = %q, %v", duplicated, err)
	}
}

func countInboxEvents(t *testing.T, st *store.Store) int {
	t.Helper()
	var count int
	if err := st.QueryRow(t.Context(), `SELECT count(*) FROM inbox_event`).Scan(&count); err != nil {
		t.Fatalf("count inbox_event: %v", err)
	}
	return count
}

func TestReliefHoldViewDeliveredRepeatedlyInEitherOrder(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		first func(*testing.T, string) filing.Event
		last  func(*testing.T, string) filing.Event
	}{
		{name: "placed then lifted", first: placedReliefHoldEvent, last: liftedReliefHoldEvent},
		{name: "lifted then placed", first: liftedReliefHoldEvent, last: placedReliefHoldEvent},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			st := openFilingTestStore(t)
			inbox := newReliefHoldInbox(st)
			for _, event := range []filing.Event{
				tc.first(t, "evt-order-first"),
				tc.first(t, "evt-order-first"),
				tc.last(t, "evt-order-last"),
				tc.last(t, "evt-order-last"),
			} {
				if err := inbox.Receive(t.Context(), filing.Destination, event); err != nil {
					t.Fatalf("receive %s: %v", event.Type, err)
				}
			}
			held, found, err := filing.NewReliefHolds(st, f1dReferencePack(t)).
				Hold(t.Context(), reliefHoldReference)
			if err != nil || !found {
				t.Fatalf("load relief hold = %+v found=%v err=%v", held, found, err)
			}
			if got := reliefHoldRowCount(t, st); got != 1 {
				t.Fatalf("relief_hold_view rows = %d, want 1", got)
			}
			if held.PlacedAt.IsZero() || held.LiftedAt.IsZero() {
				t.Fatalf("relief hold missing an instant: %+v", held)
			}
		})
	}
}

func TestF6cReliefHoldFreshnessUsesPackTolerance(t *testing.T) {
	t.Parallel()
	st := openFilingTestStore(t)
	pack := f1dReferencePack(t)
	holds := filing.NewReliefHolds(st, pack)
	tolerance := pack.ReliefHoldFreshnessTolerance()
	if tolerance != time.Hour {
		t.Fatalf("freshness tolerance = %s, want 1h", tolerance)
	}
	assertNoReliefCheckpoint(t, holds)
	inbox := newReliefHoldInbox(st)
	if err := inbox.Receive(t.Context(), filing.Destination, placedReliefHoldEvent(t, "evt-fresh-1")); err != nil {
		t.Fatalf("receive placed hold: %v", err)
	}
	assertPlacedHoldRecorded(t, holds)
	assertFreshnessWindow(t, holds, tolerance)
	assertHeartbeatFreshness(t, holds, tolerance)
}

func assertNoReliefCheckpoint(t *testing.T, holds *filing.ReliefHolds) {
	t.Helper()
	fresh, err := holds.Fresh(t.Context(), filing.EnforcementSource, reliefPlacedEventTime)
	if err != nil || fresh {
		t.Fatalf("fresh with no checkpoint = %v, %v; want not fresh", fresh, err)
	}
	all, err := holds.Holds(t.Context())
	if err != nil || len(all) != 0 {
		t.Fatalf("empty relief holds = %+v, %v; want none", all, err)
	}
	_, found, err := holds.Hold(t.Context(), "HOLD-missing")
	if err != nil || found {
		t.Fatalf("missing relief hold found=%v err=%v, want none", found, err)
	}
}

func assertPlacedHoldRecorded(t *testing.T, holds *filing.ReliefHolds) {
	t.Helper()
	placedHold, found, err := holds.Hold(t.Context(), reliefHoldReference)
	if err != nil || !found || placedHold.PlacedAt.IsZero() || !placedHold.LiftedAt.IsZero() {
		t.Fatalf("placed hold = %+v found=%v err=%v", placedHold, found, err)
	}
}

func assertFreshnessWindow(t *testing.T, holds *filing.ReliefHolds, tolerance time.Duration) {
	t.Helper()
	for _, tc := range []struct {
		name    string
		cutoff  time.Time
		healthy bool
	}{
		{name: "cutoff within tolerance", cutoff: reliefPlacedEventTime.Add(tolerance - time.Second), healthy: true},
		{name: "cutoff exactly at tolerance", cutoff: reliefPlacedEventTime.Add(tolerance), healthy: true},
		{name: "cutoff past tolerance", cutoff: reliefPlacedEventTime.Add(tolerance + time.Second), healthy: false},
		{name: "checkpoint ahead of cutoff", cutoff: reliefPlacedEventTime.Add(-time.Minute), healthy: true},
	} {
		fresh, err := holds.Fresh(t.Context(), filing.EnforcementSource, tc.cutoff)
		if err != nil || fresh != tc.healthy {
			t.Fatalf("%s: Fresh = %v, %v; want %v", tc.name, fresh, err, tc.healthy)
		}
	}
}

func assertHeartbeatFreshness(t *testing.T, holds *filing.ReliefHolds, tolerance time.Duration) {
	t.Helper()
	heartbeat := reliefPlacedEventTime.Add(2 * time.Hour)
	if err := holds.Heartbeat(t.Context(), filing.EnforcementSource, heartbeat); err != nil {
		t.Fatalf("heartbeat: %v", err)
	}
	assertFreshness(t, holds, heartbeat.Add(tolerance-time.Second), true)
	assertFreshness(t, holds, heartbeat.Add(tolerance+time.Second), false)
	if err := holds.Heartbeat(t.Context(), filing.EnforcementSource, reliefPlacedEventTime); err != nil {
		t.Fatalf("older heartbeat: %v", err)
	}
	checkpoint, found, err := holds.Checkpoint(t.Context(), filing.EnforcementSource)
	if err != nil || !found || !checkpoint.Equal(heartbeat) {
		t.Fatalf("checkpoint after older heartbeat = %s found=%v err=%v, want %s",
			checkpoint, found, err, heartbeat)
	}
}

func assertFreshness(t *testing.T, holds *filing.ReliefHolds, cutoff time.Time, want bool) {
	t.Helper()
	fresh, err := holds.Fresh(t.Context(), filing.EnforcementSource, cutoff)
	if err != nil || fresh != want {
		t.Fatalf("Fresh at %s = %v, %v; want %v", cutoff, fresh, err, want)
	}
}

func TestF6cReliefHoldViewRefusesInvalidEventsWithoutMutation(t *testing.T) {
	t.Parallel()
	st := openFilingTestStore(t)
	inbox := newReliefHoldInbox(st)
	placed := readHandoffFixture(t, "relief_hold_placed.json")
	unknown := readHandoffFixture(t, "relief_hold_placed_version_99.json")
	malformed := json.RawMessage(`{"schema_id":"ReliefHoldPlaced","schema_version":1,"hold_reference":"HOLD-000001"}`)
	cases := []struct {
		name  string
		event filing.Event
		want  error
	}{
		{
			name: "missing event id",
			event: reliefHoldEvent(t, "", filing.EventTypeReliefHoldPlaced,
				filing.EnforcementSource, reliefPlacedEventTime, placed),
			want: domain.ErrMalformedPayload,
		},
		{
			name: "unknown version",
			event: reliefHoldEvent(t, "evt-bad-version", filing.EventTypeReliefHoldPlaced,
				filing.EnforcementSource, reliefPlacedEventTime, unknown),
			want: domain.ErrUnknownVersion,
		},
		{
			name: "malformed version one",
			event: reliefHoldEvent(t, "evt-bad-malformed", filing.EventTypeReliefHoldPlaced,
				filing.EnforcementSource, reliefPlacedEventTime, malformed),
			want: domain.ErrMalformedPayload,
		},
		{
			name: "schema does not match action",
			event: reliefHoldEvent(t, "evt-bad-schema", filing.EventTypeReliefHoldLifted,
				filing.EnforcementSource, reliefPlacedEventTime, placed),
			want: domain.ErrMalformedPayload,
		},
		{
			name: "unsupported enforcement type",
			event: reliefHoldEvent(t, "evt-bad-type",
				"io.civiclevy.enforcement.relief_hold_unknown",
				filing.EnforcementSource, reliefPlacedEventTime, placed),
			want: domain.ErrMalformedPayload,
		},
		{
			name: "wrong source",
			event: reliefHoldEvent(t, "evt-bad-source", filing.EventTypeReliefHoldPlaced,
				"urn:civiclevy:registry", reliefPlacedEventTime, placed),
			want: domain.ErrMalformedPayload,
		},
		{
			name: "missing event time",
			event: reliefHoldEvent(t, "evt-bad-time", filing.EventTypeReliefHoldPlaced,
				filing.EnforcementSource, time.Time{}, placed),
			want: domain.ErrMalformedPayload,
		},
	}
	for _, tc := range cases {
		err := inbox.Receive(t.Context(), filing.Destination, tc.event)
		if !errors.Is(err, tc.want) {
			t.Fatalf("%s error = %v, want %v", tc.name, err, tc.want)
		}
	}
	if got := reliefHoldRowCount(t, st); got != 0 {
		t.Fatalf("relief_hold_view rows after refusals = %d, want 0", got)
	}
	if got := countInboxEvents(t, st); got != 0 {
		t.Fatalf("inbox_event rows after refusals = %d, want 0", got)
	}
	holds := filing.NewReliefHolds(st, f1dReferencePack(t))
	if _, found, err := holds.Checkpoint(t.Context(), filing.EnforcementSource); err != nil || found {
		t.Fatalf("checkpoint after refusals found=%v err=%v, want none", found, err)
	}
}

func TestReliefHoldsRejectMissingConfiguration(t *testing.T) {
	t.Parallel()
	if !filing.IsReliefHoldEventType(filing.EventTypeReliefHoldPlaced) ||
		!filing.IsReliefHoldEventType(filing.EventTypeReliefHoldLifted) ||
		filing.IsReliefHoldEventType(filing.EventTypeFilingRegistrationStart) ||
		filing.IsReliefHoldEventType("") {
		t.Fatal("IsReliefHoldEventType did not recognise exactly the two hold event types")
	}
	st := openFilingTestStore(t)
	if _, _, err := (*filing.ReliefHolds)(nil).Hold(t.Context(), "HOLD-000001"); err == nil {
		t.Fatal("nil relief holds Hold = nil error, want error")
	}
	if _, err := (*filing.ReliefHolds)(nil).Holds(t.Context()); err == nil {
		t.Fatal("nil relief holds Holds = nil error, want error")
	}
	if _, _, err := (*filing.ReliefHolds)(nil).Checkpoint(t.Context(), filing.EnforcementSource); err == nil {
		t.Fatal("nil relief holds Checkpoint = nil error, want error")
	}
	if _, err := (*filing.ReliefHolds)(nil).Fresh(t.Context(), filing.EnforcementSource, reliefPlacedEventTime); err == nil {
		t.Fatal("nil relief holds Fresh = nil error, want error")
	}
	if err := (*filing.ReliefHolds)(nil).Heartbeat(t.Context(), filing.EnforcementSource, reliefPlacedEventTime); err == nil {
		t.Fatal("nil relief holds Heartbeat = nil error, want error")
	}
	holds := filing.NewReliefHolds(st, nil)
	fresh, err := holds.Fresh(t.Context(), filing.EnforcementSource, reliefPlacedEventTime)
	if err != nil || fresh {
		t.Fatalf("Fresh without pack = %v, %v; want not fresh", fresh, err)
	}
	if _, err := holds.Fresh(t.Context(), filing.EnforcementSource, time.Time{}); err == nil {
		t.Fatal("Fresh without cutoff = nil error, want error")
	}
	if _, _, err := holds.Hold(t.Context(), ""); err == nil {
		t.Fatal("Hold without reference = nil error, want error")
	}
	if err := holds.Heartbeat(t.Context(), "", reliefPlacedEventTime); err == nil {
		t.Fatal("Heartbeat without source = nil error, want error")
	}
	if err := holds.Heartbeat(t.Context(), filing.EnforcementSource, time.Time{}); err == nil {
		t.Fatal("Heartbeat without time = nil error, want error")
	}
}

func TestReliefHoldProjectorRefusesInvalidApplication(t *testing.T) {
	t.Parallel()
	projector := filing.NewReliefHoldProjector()
	placed := placedReliefHoldEvent(t, "evt-projector-1")
	if err := projector.Apply(t.Context(), nil, placed); err == nil {
		t.Fatal("Apply without transaction = nil error, want error")
	}
	failing := &stubTx{err: errors.New("exec failed")}
	cases := []struct {
		name  string
		tx    *stubTx
		event filing.Event
	}{
		{name: "missing source", tx: &stubTx{}, event: func() filing.Event {
			event := placed
			event.Source = ""
			return event
		}()},
		{name: "missing event time", tx: &stubTx{}, event: func() filing.Event {
			event := placed
			event.Time = time.Time{}
			return event
		}()},
		{name: "unsupported type", tx: &stubTx{}, event: func() filing.Event {
			event := placed
			event.Type = "io.civiclevy.enforcement.other"
			return event
		}()},
		{name: "malformed placed", tx: &stubTx{}, event: func() filing.Event {
			event := placed
			event.Data = json.RawMessage(`{"schema_id":"ReliefHoldPlaced","schema_version":1}`)
			return event
		}()},
		{name: "malformed lifted", tx: &stubTx{}, event: func() filing.Event {
			event := placed
			event.Type = filing.EventTypeReliefHoldLifted
			event.Data = json.RawMessage(`{"schema_id":"ReliefHoldLifted","schema_version":1}`)
			return event
		}()},
		{name: "place write fails", tx: failing, event: placed},
		{name: "lift write fails", tx: failing, event: func() filing.Event {
			event := placed
			event.Type = filing.EventTypeReliefHoldLifted
			event.Data = readHandoffFixture(t, "relief_hold_lifted.json")
			return event
		}()},
	}
	for _, tc := range cases {
		if err := projector.Apply(t.Context(), tc.tx, tc.event); err == nil {
			t.Fatalf("%s: Apply = nil error, want error", tc.name)
		}
	}
}
