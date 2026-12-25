package filing_test

import (
	"encoding/json"
	"fmt"
	"net/http"
	"testing"
	"time"

	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/filing"
	"github.com/mtjikuzu/civiclevy/internal/store"
)

const (
	f4oRegistration = "typereg-1"
	f4oReturnType   = "vat_monthly"
)

var f4oStarts = []string{
	"2026-07-01", "2026-08-01", "2026-09-01", "2026-10-01",
	"2026-11-01", "2026-12-01", "2027-01-01", "2027-02-01",
	"2027-03-01", "2027-04-01", "2027-05-01", "2027-06-01",
	"2027-07-01", "2027-08-01",
}

type f4oChronicEvent struct {
	EventID   string
	Subject   string
	EventType string
	Payload   filing.ChronicNilDetectedPayload
	SchemaID  string
	Version   int
}

func f4oScenario(t *testing.T) (http.Handler, *store.Store) {
	t.Helper()
	handler, st := f1iHandler(t)
	f1iSeedRegistration(t, st, f4oRegistration)
	return handler, st
}

func f4oSeedObligations(t *testing.T, st *store.Store, starts []string) []string {
	t.Helper()
	refs := make([]string, 0, len(starts))
	for i, start := range starts {
		ref := fmt.Sprintf("ob-f4o-%02d", i)
		f1iSeedObligation(t, st, f4oRegistration, ref, start, "2027-01-01", "open")
		refs = append(refs, ref)
	}
	return refs
}

func f4oNilReturn(t *testing.T, handler http.Handler, obligation, key string) filing.ReturnVersionView {
	t.Helper()
	rec := f1yRequest(t, handler, f1eOwner1(), obligation, "", key)
	view := f1lDecodeVersion(t, rec, http.StatusCreated)
	if !view.Nil || view.Receipt == nil || view.State != filing.ReturnStateSubmitted {
		t.Fatalf("nil return for %s = %+v, want submitted nil version with receipt", obligation, view)
	}
	return view
}

func f4oNonNilReturn(t *testing.T, handler http.Handler, obligation, key string) {
	t.Helper()
	opened := f1iOpenReturn(t, handler, obligation)
	fields := map[string]string{
		"box_01_std_sales":   "100000.00",
		"box_02_output_vat":  "10000.00",
		"box_03_input_vat":   "0.00",
		"box_04_import_vat":  "0.00",
		"box_05_net_tax_due": "10000.00",
	}
	f1iDecodeReturn(t, f1iRequest(t, handler, f1eOwner1(), http.MethodPut,
		f1iDraftPath(opened.Reference), f1iSaveBody(1, fields)), http.StatusOK)
	view := f1lDecodeVersion(t, f1lSubmit(t, handler, f1eOwner1(), opened.Reference,
		`{"acknowledged_warnings":[]}`, key), http.StatusCreated)
	if view.Nil || view.State != filing.ReturnStateSubmitted {
		t.Fatalf("non-nil return for %s = %+v, want submitted non-nil version", obligation, view)
	}
}

func f4oChronicEvents(t *testing.T, st *store.Store) []f4oChronicEvent {
	t.Helper()
	rows, err := st.Query(t.Context(),
		`SELECT event_id, subject, event_type, data FROM outbox
		 WHERE event_type = $1 ORDER BY id`,
		filing.EventType(filing.ActionChronicNilDetected))
	if err != nil {
		t.Fatalf("query chronic_nil_detected events: %v", err)
	}
	defer rows.Close()
	events := make([]f4oChronicEvent, 0)
	for rows.Next() {
		var event f4oChronicEvent
		var raw []byte
		if err := rows.Scan(&event.EventID, &event.Subject, &event.EventType, &raw); err != nil {
			t.Fatalf("scan chronic_nil_detected event: %v", err)
		}
		if err := json.Unmarshal(raw, &event.Payload); err != nil {
			t.Fatalf("decode chronic_nil_detected payload: %v", err)
		}
		var marker struct {
			SchemaID      string `json:"schema_id"`
			SchemaVersion int    `json:"schema_version"`
		}
		if err := json.Unmarshal(raw, &marker); err != nil {
			t.Fatalf("decode chronic_nil_detected schema marker: %v", err)
		}
		event.SchemaID, event.Version = marker.SchemaID, marker.SchemaVersion
		events = append(events, event)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("iterate chronic_nil_detected events: %v", err)
	}
	return events
}

func f4oAssertEventPeriods(t *testing.T, periods []filing.ChronicNilDetectedPeriod,
	starts []string,
) {
	t.Helper()
	if len(periods) != len(starts) {
		t.Fatalf("event periods = %+v, want %d periods", periods, len(starts))
	}
	for i, start := range starts {
		end, err := time.Parse(time.DateOnly, start)
		if err != nil {
			t.Fatalf("parse period start %s: %v", start, err)
		}
		wantEnd := end.AddDate(0, 1, 0).Format(time.DateOnly)
		if periods[i].PeriodStart != start || periods[i].PeriodEnd != wantEnd {
			t.Fatalf("event period %d = %+v, want %s to %s", i, periods[i], start, wantEnd)
		}
	}
}

func f4oAssertChronicEvent(t *testing.T, event f4oChronicEvent, starts []string) {
	t.Helper()
	if event.Subject != f4oRegistration ||
		event.EventType != filing.EventType(filing.ActionChronicNilDetected) ||
		event.SchemaID != "ChronicNilDetected" || event.Version != 1 ||
		event.Payload.RegistrationReference != f4oRegistration ||
		event.Payload.Count != len(starts) {
		t.Fatalf("chronic_nil_detected event = %+v, want registration %s and %d periods",
			event, f4oRegistration, len(starts))
	}
	f4oAssertEventPeriods(t, event.Payload.Periods, starts)
}

func TestF4oPublishesOnceWhenSixthConsecutiveNilReturnAccepted(t *testing.T) {
	t.Parallel()
	handler, st := f4oScenario(t)
	obligations := f4oSeedObligations(t, st, f4oStarts[:7])

	for i := 0; i < 5; i++ {
		f4oNilReturn(t, handler, obligations[i], fmt.Sprintf("f4o-threshold-%d", i))
		if got := len(f4oChronicEvents(t, st)); got != 0 {
			t.Fatalf("chronic_nil_detected events after %d nil returns = %d, want 0", i+1, got)
		}
	}
	f4oNilReturn(t, handler, obligations[5], "f4o-threshold-5")
	events := f4oChronicEvents(t, st)
	if len(events) != 1 {
		t.Fatalf("chronic_nil_detected events after sixth nil return = %d, want 1", len(events))
	}
	f4oAssertChronicEvent(t, events[0], f4oStarts[:6])

	f4oNilReturn(t, handler, obligations[6], "f4o-threshold-6")
	if got := len(f4oChronicEvents(t, st)); got != 1 {
		t.Fatalf("chronic_nil_detected events after seventh nil return = %d, want 1", got)
	}
}

func TestF4oNonNilReturnResetsChronicNilRun(t *testing.T) {
	t.Parallel()
	handler, st := f4oScenario(t)
	obligations := f4oSeedObligations(t, st, f4oStarts[:13])

	for i := 0; i < 6; i++ {
		f4oNilReturn(t, handler, obligations[i], fmt.Sprintf("f4o-first-%d", i))
	}
	first := f4oChronicEvents(t, st)
	if len(first) != 1 {
		t.Fatalf("chronic_nil_detected events for first run = %d, want 1", len(first))
	}
	f4oAssertChronicEvent(t, first[0], f4oStarts[:6])

	f4oNonNilReturn(t, handler, obligations[6], "f4o-reset")
	if got := len(f4oChronicEvents(t, st)); got != 1 {
		t.Fatalf("chronic_nil_detected events after non-nil return = %d, want 1", got)
	}
	for i := 7; i < 13; i++ {
		f4oNilReturn(t, handler, obligations[i], fmt.Sprintf("f4o-second-%d", i))
		if want := 1; i < 12 {
			if got := len(f4oChronicEvents(t, st)); got != want {
				t.Fatalf("chronic_nil_detected events after %d second-run nil returns = %d, want %d",
					i-6, got, want)
			}
		}
	}
	events := f4oChronicEvents(t, st)
	if len(events) != 2 {
		t.Fatalf("chronic_nil_detected events for second run = %d, want 2", len(events))
	}
	f4oAssertChronicEvent(t, events[1], f4oStarts[7:13])
}

func TestF4oAmendmentToNonNilResetsChronicNilRun(t *testing.T) {
	t.Parallel()
	handler, st := f4oScenario(t)
	obligations := f4oSeedObligations(t, st, f4oStarts[:12])

	var sixth filing.ReturnVersionView
	for i := 0; i < 6; i++ {
		sixth = f4oNilReturn(t, handler, obligations[i], fmt.Sprintf("f4o-amend-%d", i))
	}
	if got := len(f4oChronicEvents(t, st)); got != 1 {
		t.Fatalf("chronic_nil_detected events before amendment = %d, want 1", got)
	}
	f4oPostReturn(t, st, sixth.Return)
	f1iDecodeReturn(t, f1iRequest(t, handler, f1eOwner1(), http.MethodPost,
		f2iAmendPath(sixth.Return), `{"reason":"Replace nil with actual sales"}`),
		http.StatusCreated)
	f1iDecodeReturn(t, f1iRequest(t, handler, f1eOwner1(), http.MethodPut,
		f1iDraftPath(sixth.Return), `{"revision":1,"fields":`+f2iAmendedFields+`}`),
		http.StatusOK)
	f1lDecodeVersion(t, f1lSubmit(t, handler, f1eOwner1(), sixth.Return,
		`{"acknowledged_warnings":[],"confirm_supersede":true}`, "f4o-amend-submit"),
		http.StatusCreated)
	if got := f4oStandingVersion(t, st, sixth.Return); got != 2 {
		t.Fatalf("standing version after non-nil amendment = %d, want 2", got)
	}
	if got := len(f4oChronicEvents(t, st)); got != 1 {
		t.Fatalf("chronic_nil_detected events after amendment = %d, want 1", got)
	}

	for i := 6; i < 12; i++ {
		f4oNilReturn(t, handler, obligations[i], fmt.Sprintf("f4o-amend-%d", i))
	}
	events := f4oChronicEvents(t, st)
	if len(events) != 2 {
		t.Fatalf("chronic_nil_detected events after reset run = %d, want 2", len(events))
	}
	f4oAssertChronicEvent(t, events[1], f4oStarts[6:12])
}

func f4oPostReturn(t *testing.T, st *store.Store, returnRef string) {
	t.Helper()
	var handoffRef, businessRef string
	if err := st.QueryRow(t.Context(),
		`SELECT h.reference, e.business_reference
		 FROM liability_handoff h
		 JOIN liability_handoff_entry e ON e.handoff = h.reference
		 WHERE h."return" = $1 AND e.kind = $2
		 ORDER BY e.sequence LIMIT 1`,
		returnRef, filing.HandoffEntryPost).Scan(&handoffRef, &businessRef); err != nil {
		t.Fatalf("read handoff for %s: %v", returnRef, err)
	}
	ackAt := f1iInstant.Add(5 * time.Second)
	ack := f1uAcknowledgement(t, handoffRef, []string{businessRef}, f1uJournalReference, ackAt)
	event := f1uAcknowledgementEvent(t, "f4o-ack:"+returnRef, ack, ackAt)
	inbox := filing.NewInbox(st, f1iClock(),
		filing.WithInboxApply(filing.NewHandoffAcknowledgements(f1iPack(t)).Apply))
	if err := inbox.Receive(t.Context(), filing.Destination, event); err != nil {
		t.Fatalf("acknowledge handoff for %s: %v", returnRef, err)
	}
}

func f4oStandingVersion(t *testing.T, st *store.Store, returnRef string) int {
	t.Helper()
	var standing int
	if err := st.QueryRow(t.Context(),
		`SELECT standing_version FROM tax_return WHERE reference = $1`,
		returnRef).Scan(&standing); err != nil {
		t.Fatalf("read standing version for %s: %v", returnRef, err)
	}
	return standing
}

func f4oPackWithThreshold(t *testing.T, threshold int) *countrypack.Pack {
	t.Helper()
	base := f1iPack(t)
	copied := *base
	copied.Filing.ReturnTypes = append([]countrypack.ReturnType(nil), base.Filing.ReturnTypes...)
	for i := range copied.Filing.ReturnTypes {
		if copied.Filing.ReturnTypes[i].Code == f4oReturnType {
			copied.Filing.ReturnTypes[i].Nil.ChronicThreshold = threshold
		}
	}
	return &copied
}

func TestF4oHonoursPackChronicThreshold(t *testing.T) {
	t.Parallel()
	handler, st := f1iHandlerWithPack(t, f4oPackWithThreshold(t, 3))
	f1iSeedRegistration(t, st, f4oRegistration)
	obligations := f4oSeedObligations(t, st, f4oStarts[:4])

	for i := 0; i < 2; i++ {
		f4oNilReturn(t, handler, obligations[i], fmt.Sprintf("f4o-three-%d", i))
		if got := len(f4oChronicEvents(t, st)); got != 0 {
			t.Fatalf("chronic_nil_detected events below threshold = %d, want 0", got)
		}
	}
	f4oNilReturn(t, handler, obligations[2], "f4o-three-2")
	events := f4oChronicEvents(t, st)
	if len(events) != 1 {
		t.Fatalf("chronic_nil_detected events at threshold 3 = %d, want 1", len(events))
	}
	f4oAssertChronicEvent(t, events[0], f4oStarts[:3])

	f4oNilReturn(t, handler, obligations[3], "f4o-three-3")
	if got := len(f4oChronicEvents(t, st)); got != 1 {
		t.Fatalf("chronic_nil_detected events past threshold = %d, want 1", got)
	}
}

func TestF4oSkipsReturnTypeWithoutChronicThreshold(t *testing.T) {
	t.Parallel()
	handler, st := f1iHandlerWithPack(t, f4oPackWithThreshold(t, 0))
	f1iSeedRegistration(t, st, f4oRegistration)
	obligations := f4oSeedObligations(t, st, f4oStarts[:6])

	for i := 0; i < len(obligations); i++ {
		f4oNilReturn(t, handler, obligations[i], fmt.Sprintf("f4o-disabled-%d", i))
	}
	if got := len(f4oChronicEvents(t, st)); got != 0 {
		t.Fatalf("chronic_nil_detected events without threshold = %d, want 0", got)
	}
}
