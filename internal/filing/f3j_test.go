package filing_test

import (
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/domain"
	"github.com/mtjikuzu/civiclevy/internal/filing"
	"github.com/mtjikuzu/civiclevy/internal/store"
)

func f3jAccreditationEvent(t *testing.T, id, action, day, nextState string) filing.Event {
	t.Helper()
	payload := map[string]any{
		"schema_id":              "TransitionData",
		"schema_version":         1,
		"action":                 action,
		"target":                 "party-1",
		"target_kind":            "party",
		"revision":               2,
		"previous_state":         "active",
		"next_state":             nextState,
		"changed_fields":         []string{"state", "filing_signal"},
		"effective_date":         day,
		"registration_reference": "typereg-vat",
		"taxpayer_reference":     "taxpayer-1",
		"tax_type":               "vat",
	}
	eventType := "io.civiclevy.registry." + action
	return filing.Event{
		ID: id, Source: "urn:civiclevy:registry", Type: eventType,
		Subject: "party-1", Time: inboxInstant, Data: inboxPayload(t, payload),
	}
}

func f3jSnapshotFrom(ref, taxType, effectiveStart string, at time.Time) filing.Snapshot {
	snap := monthlySnapshotFrom(ref, effectiveStart, at)
	snap.Facts.TaxType = taxType
	return snap
}

func TestF3jExemptionCancelsInsideWindowAndRestoresFromSuspensionDay(t *testing.T) {
	t.Parallel()
	pack := f1dReferencePack(t)
	pack.Filing.ObligationHorizonMonths = 8
	at := time.Date(2027, 2, 10, 12, 0, 0, 0, time.UTC)
	const registration = "typereg-vat"
	reader := &fakeSnapshotReader{responses: map[string]snapshotResponse{
		registration: {snapshot: f3jSnapshotFrom(registration, "vat", "2027-01-01", at)},
	}}
	st, receiver := newSuspensionReceiver(t, pack, reader, at)
	startLifecycleRegistration(t, receiver, registration, "2027-01-01")
	markObligationState(t, st, registration, "2027-07-01", "filed")
	before := readLifecycleObligations(t, st, registration)
	if len(before) != 9 {
		t.Fatalf("initial obligations = %d, want 9", len(before))
	}

	active := f3jAccreditationEvent(t, "evt-exempt-active",
		"accreditation_status_approved", "2027-03-01", "active")
	receiveLifecycle(t, receiver, active)
	assertExemptionActive(t, st, registration, active.ID)

	suspended := f3jAccreditationEvent(t, "evt-exempt-suspended",
		"accreditation_exemption_suspended", "2027-06-01", "suspended")
	receiveLifecycle(t, receiver, suspended)
	assertExemptionRestored(t, st, registration, suspended.ID)
}

func assertExemptionActive(t *testing.T, st *store.Store, registration, sourceEvent string) {
	t.Helper()
	afterActive := readLifecycleObligations(t, st, registration)
	for _, period := range []string{"2027-03-01", "2027-04-01", "2027-05-01", "2027-06-01", "2027-08-01", "2027-09-01"} {
		got := afterActive[period]
		if got.state != filing.ObligationCancelled || got.cancelReason != "exemption" || got.revision != 2 {
			t.Fatalf("period %s after exemption = %+v, want cancelled with cause exemption", period, got)
		}
	}
	if got := afterActive["2027-01-01"]; got.state != filing.ObligationScheduled || got.revision != 1 {
		t.Fatalf("January after exemption = %+v, want untouched", got)
	}
	if got := afterActive["2027-07-01"]; got.state != "filed" || got.revision != 1 {
		t.Fatalf("filed July after exemption = %+v, want filed untouched", got)
	}
	assertExemptionView(t, st, registration, true, 2, "2027-03-01")
	assertCancelledCauseEvents(t, st, sourceEvent, "exemption", 6)
	assertMovedHistory(t, st, registration, filing.ObligationCancelled, "exemption", sourceEvent, 6)
}

func assertExemptionRestored(t *testing.T, st *store.Store, registration, sourceEvent string) {
	t.Helper()
	afterRestore := readLifecycleObligations(t, st, registration)
	for _, period := range []string{"2027-03-01", "2027-04-01", "2027-05-01"} {
		got := afterRestore[period]
		if got.state != filing.ObligationCancelled || got.cancelReason != "exemption" {
			t.Fatalf("period %s after suspension of exemption = %+v, want still cancelled", period, got)
		}
	}
	for _, period := range []string{"2027-06-01", "2027-08-01", "2027-09-01"} {
		got := afterRestore[period]
		if got.state != filing.ObligationScheduled || got.cancelReason != "" || got.revision != 3 {
			t.Fatalf("period %s after suspension of exemption = %+v, want restored scheduled", period, got)
		}
	}
	if got := afterRestore["2027-07-01"]; got.state != "filed" {
		t.Fatalf("filed July after exemption ended = %+v, want filed unchanged", got)
	}
	assertExemptionView(t, st, registration, false, 3, "2027-06-01")
	assertRestoredCauseEvents(t, st, sourceEvent, "exemption", 3)
	assertMovedHistory(t, st, registration, filing.ObligationScheduled, "exemption", sourceEvent, 3)
}

func assertExemptionView(t *testing.T, st *store.Store, registration string,
	exempt bool, revision int, day string,
) {
	t.Helper()
	view := readStoredView(t, st, registration)
	if view.exempt != exempt || view.revision != revision {
		t.Fatalf("view after exemption = %+v, want exempt=%v revision=%d", view, exempt, revision)
	}
	exemptText := "false"
	if exempt {
		exemptText = "true"
	}
	var facts int
	if err := st.QueryRow(t.Context(),
		`SELECT count(*) FROM registration_view_fact
		 WHERE registration_reference = $1 AND kind = $2 AND effective_from = $3
		   AND value->>'exempt' = $4`, registration, filing.FactExemption, day,
		exemptText).Scan(&facts); err != nil {
		t.Fatalf("count exemption facts: %v", err)
	}
	if facts == 0 {
		t.Fatalf("no exemption fact for %s effective %s exempt=%v", registration, day, exempt)
	}
}

func assertCancelledCauseEvents(t *testing.T, st *store.Store, sourceEvent, cause string, want int) {
	t.Helper()
	rows, err := st.Query(t.Context(),
		`SELECT data FROM outbox WHERE event_type = $1 ORDER BY sequence`,
		filing.EventType(filing.ActionObligationCancelled))
	if err != nil {
		t.Fatalf("query cancelled events: %v", err)
	}
	defer rows.Close()
	var count int
	for rows.Next() {
		var raw []byte
		if err := rows.Scan(&raw); err != nil {
			t.Fatalf("scan cancelled event: %v", err)
		}
		var payload filing.ObligationCancelledPayload
		if err := json.Unmarshal(raw, &payload); err != nil {
			t.Fatalf("decode cancelled payload: %v", err)
		}
		if payload.SourceEvent == sourceEvent {
			if payload.Cause != cause || payload.Obligation == "" {
				t.Fatalf("cancelled payload = %+v, want cause %s", payload, cause)
			}
			count++
		}
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("iterate cancelled events: %v", err)
	}
	if count != want {
		t.Fatalf("cancelled events for %s = %d, want %d", sourceEvent, count, want)
	}
}

func assertRestoredCauseEvents(t *testing.T, st *store.Store, sourceEvent, cause string, want int) {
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
		if payload.SourceEvent == sourceEvent {
			if payload.Cause != cause || payload.Obligation == "" {
				t.Fatalf("restored payload = %+v, want cause %s", payload, cause)
			}
			count++
		}
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("iterate restored events: %v", err)
	}
	if count != want {
		t.Fatalf("restored events for %s = %d, want %d", sourceEvent, count, want)
	}
}

func TestF3jDormantPackWaivesNilObligationsAndReactivationDerivesForward(t *testing.T) {
	t.Parallel()
	pack := f1dReferencePack(t)
	pack.Filing.ObligationHorizonMonths = 4
	pack.Filing.DormantPolicy = countrypack.FilingDormantWaive
	at := time.Date(2027, 8, 10, 12, 0, 0, 0, time.UTC)
	const vat, paye = "typereg-vat", "typereg-paye"
	reader := &fakeSnapshotReader{responses: map[string]snapshotResponse{
		vat:  {snapshot: f3jSnapshotFrom(vat, "vat", "2027-06-01", at)},
		paye: {snapshot: f3jSnapshotFrom(paye, "paye", "2027-06-01", at)},
	}}
	st, receiver := newSuspensionReceiver(t, pack, reader, at)
	startLifecycleRegistration(t, receiver, vat, "2027-06-01")
	startLifecycleRegistration(t, receiver, paye, "2027-06-01")
	markObligationState(t, st, vat, "2027-07-01", "filed")
	markObligationState(t, st, vat, "2027-08-01", filing.ObligationOverdue)

	dormant := lifecycleEvent(t, "evt-taxpayer-dormant", filing.EventTypeTaxpayerDormant,
		"taxpayer_dormant", "", "2027-08-10")
	receiveLifecycle(t, receiver, dormant)
	assertDormantViews(t, st, vat, paye)
	assertDormantObligations(t, st, vat, paye, dormant.ID)

	reactivated := lifecycleEvent(t, "evt-taxpayer-reactivated", filing.EventTypeTaxpayerReactivated,
		"taxpayer_reactivated", "", "2027-12-05")
	receiveLifecycle(t, receiver, reactivated)
	assertReactivatedViews(t, st, vat, paye)
	assertReactivatedObligations(t, st, vat, paye)
}

func assertDormantViews(t *testing.T, st *store.Store, registrations ...string) {
	t.Helper()
	for _, registration := range registrations {
		view := readStoredView(t, st, registration)
		if !view.dormant || view.parentState != "dormant" || view.revision != 2 {
			t.Fatalf("view %s after dormancy = %+v, want dormant parent revision 2", registration, view)
		}
	}
}

func assertReactivatedViews(t *testing.T, st *store.Store, registrations ...string) {
	t.Helper()
	for _, registration := range registrations {
		view := readStoredView(t, st, registration)
		if view.dormant || view.parentState != "active" || view.revision != 3 {
			t.Fatalf("view %s after reactivation = %+v, want active not dormant revision 3", registration, view)
		}
	}
}

func assertDormantObligations(t *testing.T, st *store.Store, vat, paye, sourceEvent string) {
	t.Helper()
	vatAfter := readLifecycleObligations(t, st, vat)
	if got := vatAfter["2027-07-01"]; got.state != "filed" || got.cancelReason != "" {
		t.Fatalf("filed VAT after dormancy = %+v, want filed unchanged", got)
	}
	for _, period := range []string{"2027-06-01", "2027-08-01", "2027-09-01", "2027-10-01", "2027-11-01"} {
		got := vatAfter[period]
		if got.state != "waived" || got.cancelReason != "dormant" || got.revision != 2 {
			t.Fatalf("VAT period %s after dormancy = %+v, want waived with cause dormant", period, got)
		}
	}
	assertMovedHistory(t, st, vat, "waived", "dormant", sourceEvent, 5)
	payeAfter := readLifecycleObligations(t, st, paye)
	for _, period := range []string{"2027-06-01", "2027-07-01", "2027-08-01", "2027-09-01", "2027-10-01", "2027-11-01"} {
		got := payeAfter[period]
		if got.state != "waived" || got.cancelReason != "dormant" || got.revision != 2 {
			t.Fatalf("PAYE period %s after dormancy = %+v, want waived with cause dormant", period, got)
		}
	}
	assertMovedHistory(t, st, paye, "waived", "dormant", sourceEvent, 6)
}

func assertReactivatedObligations(t *testing.T, st *store.Store, registrations ...string) {
	t.Helper()
	for _, registration := range registrations {
		reactivated := readLifecycleObligations(t, st, registration)
		if got := reactivated["2027-11-01"]; got.state != "waived" || got.cancelReason != "dormant" {
			t.Fatalf("%s November after reactivation = %+v, want still waived", registration, got)
		}
		for _, period := range []string{"2027-12-01", "2028-01-01", "2028-02-01", "2028-03-01"} {
			got, found := reactivated[period]
			if !found || got.state != filing.ObligationScheduled || got.revision != 1 {
				t.Fatalf("%s period %s after reactivation = %+v found=%v, want newly derived",
					registration, period, got, found)
			}
		}
	}
}

func TestF3jDormantPackKeepContinuesFilingDuties(t *testing.T) {
	t.Parallel()
	pack := f1dReferencePack(t)
	pack.Filing.ObligationHorizonMonths = 4
	pack.Filing.DormantPolicy = countrypack.FilingDormantKeep
	at := time.Date(2027, 8, 10, 12, 0, 0, 0, time.UTC)
	const registration = "typereg-vat"
	reader := &fakeSnapshotReader{responses: map[string]snapshotResponse{
		registration: {snapshot: f3jSnapshotFrom(registration, "vat", "2027-06-01", at)},
	}}
	st, receiver := newSuspensionReceiver(t, pack, reader, at)
	startLifecycleRegistration(t, receiver, registration, "2027-06-01")
	dormant := lifecycleEvent(t, "evt-taxpayer-dormant-keep", filing.EventTypeTaxpayerDormant,
		"taxpayer_dormant", "", "2027-08-10")
	receiveLifecycle(t, receiver, dormant)
	view := readStoredView(t, st, registration)
	if !view.dormant || view.parentState != "dormant" || view.revision != 2 {
		t.Fatalf("view after dormancy keep = %+v", view)
	}
	obligations := readLifecycleObligations(t, st, registration)
	if len(obligations) != 6 {
		t.Fatalf("obligations after dormancy keep = %d, want 6", len(obligations))
	}
	for period, got := range obligations {
		if got.state != filing.ObligationScheduled || got.revision != 1 {
			t.Fatalf("period %s after dormancy keep = %+v, want scheduled unchanged", period, got)
		}
	}
	model := filing.RegistrationView{
		RegistrationReference: registration, TaxpayerReference: "taxpayer-1", TaxType: "vat",
		State: "active", ParentState: "dormant", Dormant: true, ViewState: filing.ViewReady,
		EffectiveStart: "2027-06-01", Frequency: "monthly", FiscalYearEnd: "12-31",
	}
	kept, err := filing.DeriveObligations(model, pack, "2027-08-10")
	if err != nil || len(kept) == 0 {
		t.Fatalf("DeriveObligations dormant keep = %d periods, err=%v; want duties", len(kept), err)
	}
	waiving := f1dReferencePack(t)
	waiving.Filing.DormantPolicy = countrypack.FilingDormantWaive
	waived, err := filing.DeriveObligations(model, waiving, "2027-08-10")
	if err != nil || len(waived) != 0 {
		t.Fatalf("DeriveObligations dormant waive = %d periods, err=%v; want none", len(waived), err)
	}
}

func TestF3jExemptionAndDormancyRedeliveryConverge(t *testing.T) {
	t.Parallel()
	pack := f1dReferencePack(t)
	pack.Filing.ObligationHorizonMonths = 4
	at := time.Date(2027, 8, 10, 12, 0, 0, 0, time.UTC)
	const registration = "typereg-vat"
	reader := &fakeSnapshotReader{responses: map[string]snapshotResponse{
		registration: {snapshot: f3jSnapshotFrom(registration, "vat", "2027-06-01", at)},
	}}
	st, receiver := newSuspensionReceiver(t, pack, reader, at)
	startLifecycleRegistration(t, receiver, registration, "2027-06-01")
	exemption := f3jAccreditationEvent(t, "evt-exempt-repeat",
		"accreditation_status_approved", "2027-07-01", "active")
	receiveLifecycle(t, receiver, exemption)
	before := suspensionFootprint(t, st)
	receiveLifecycle(t, receiver, exemption)
	if after := suspensionFootprint(t, st); after != before {
		t.Fatalf("exemption redelivery changed footprint:\nbefore=%s\nafter=%s", before, after)
	}
	dormant := lifecycleEvent(t, "evt-dormant-repeat", filing.EventTypeTaxpayerDormant,
		"taxpayer_dormant", "", "2027-09-01")
	receiveLifecycle(t, receiver, dormant)
	beforeDormant := suspensionFootprint(t, st)
	receiveLifecycle(t, receiver, dormant)
	if after := suspensionFootprint(t, st); after != beforeDormant {
		t.Fatalf("dormancy redelivery changed footprint:\nbefore=%s\nafter=%s", beforeDormant, after)
	}
}

func TestF3jMalformedExemptionAndDormancyRefusedWithoutChange(t *testing.T) {
	t.Parallel()
	pack := f1dReferencePack(t)
	pack.Filing.ObligationHorizonMonths = 4
	at := time.Date(2027, 8, 10, 12, 0, 0, 0, time.UTC)
	const registration = "typereg-vat"
	reader := &fakeSnapshotReader{responses: map[string]snapshotResponse{
		registration: {snapshot: f3jSnapshotFrom(registration, "vat", "2027-06-01", at)},
	}}
	st, receiver := newSuspensionReceiver(t, pack, reader, at)
	startLifecycleRegistration(t, receiver, registration, "2027-06-01")
	before := suspensionFootprint(t, st)
	cases := []struct {
		name string
		edit func(*filing.Event)
	}{
		{"exemption effective date missing", func(e *filing.Event) {
			editLifecyclePayload(t, e, func(p map[string]any) { delete(p, "effective_date") })
		}},
		{"exemption effective date invalid", func(e *filing.Event) {
			editLifecyclePayload(t, e, func(p map[string]any) { p["effective_date"] = "2027-02-30" })
		}},
		{"exemption action mismatch", func(e *filing.Event) {
			editLifecyclePayload(t, e, func(p map[string]any) { p["action"] = "taxpayer_dormant" })
		}},
		{"exemption references missing", func(e *filing.Event) {
			editLifecyclePayload(t, e, func(p map[string]any) {
				delete(p, "registration_reference")
				delete(p, "taxpayer_reference")
			})
		}},
		{"dormancy taxpayer reference missing", func(e *filing.Event) {
			*e = lifecycleEvent(t, "evt-bad-dormant-missing", filing.EventTypeTaxpayerDormant,
				"taxpayer_dormant", "", "2027-08-10")
			editLifecyclePayload(t, e, func(p map[string]any) { delete(p, "taxpayer_reference") })
		}},
		{"dormancy effective date missing", func(e *filing.Event) {
			*e = lifecycleEvent(t, "evt-bad-dormant-date", filing.EventTypeTaxpayerDormant,
				"taxpayer_dormant", "", "2027-08-10")
			editLifecyclePayload(t, e, func(p map[string]any) { delete(p, "effective_date") })
		}},
		{"dormancy action mismatch", func(e *filing.Event) {
			*e = lifecycleEvent(t, "evt-bad-dormant-action", filing.EventTypeTaxpayerDormant,
				"taxpayer_dormant", "", "2027-08-10")
			editLifecyclePayload(t, e, func(p map[string]any) { p["action"] = "type_registration_suspended" })
		}},
	}
	for _, tc := range cases {
		event := f3jAccreditationEvent(t, "evt-bad-"+strings.ReplaceAll(tc.name, " ", "-"),
			"accreditation_status_approved", "2027-07-01", "active")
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

func TestF3jExemptionAppliesByTaxpayerAndTaxType(t *testing.T) {
	t.Parallel()
	pack := f1dReferencePack(t)
	pack.Filing.ObligationHorizonMonths = 4
	at := time.Date(2027, 8, 10, 12, 0, 0, 0, time.UTC)
	const vat, paye = "typereg-vat", "typereg-paye"
	reader := &fakeSnapshotReader{responses: map[string]snapshotResponse{
		vat:  {snapshot: f3jSnapshotFrom(vat, "vat", "2027-06-01", at)},
		paye: {snapshot: f3jSnapshotFrom(paye, "paye", "2027-06-01", at)},
	}}
	st, receiver := newSuspensionReceiver(t, pack, reader, at)
	startLifecycleRegistration(t, receiver, vat, "2027-06-01")
	startLifecycleRegistration(t, receiver, paye, "2027-06-01")
	active := f3jTaxpayerAccreditationEvent(t, "evt-exempt-taxpayer-active",
		"accreditation_status_approved", "", "2027-07-01")
	receiveLifecycle(t, receiver, active)
	assertTaxpayerExemptionApplied(t, st, vat, paye)
	suspended := f3jTaxpayerAccreditationEvent(t, "evt-exempt-taxpayer-end",
		"accreditation_exemption_suspended", "suspended", "2027-08-01")
	receiveLifecycle(t, receiver, suspended)
	assertTaxpayerExemptionEnded(t, st, vat)
}

func assertTaxpayerExemptionApplied(t *testing.T, st *store.Store, vat, paye string) {
	t.Helper()
	vatView := readStoredView(t, st, vat)
	if !vatView.exempt || vatView.revision != 2 {
		t.Fatalf("VAT view after taxpayer exemption = %+v", vatView)
	}
	payeView := readStoredView(t, st, paye)
	if payeView.exempt || payeView.revision != 1 {
		t.Fatalf("PAYE view after VAT-only exemption = %+v, want untouched", payeView)
	}
	vatObligations := readLifecycleObligations(t, st, vat)
	for _, period := range []string{"2027-07-01", "2027-08-01", "2027-09-01", "2027-10-01", "2027-11-01"} {
		got := vatObligations[period]
		if got.state != filing.ObligationCancelled || got.cancelReason != "exemption" {
			t.Fatalf("VAT period %s after taxpayer exemption = %+v, want cancelled", period, got)
		}
	}
	for period, got := range readLifecycleObligations(t, st, paye) {
		if got.state != filing.ObligationScheduled || got.cancelReason != "" {
			t.Fatalf("PAYE period %s after VAT-only exemption = %+v, want untouched", period, got)
		}
	}
}

func assertTaxpayerExemptionEnded(t *testing.T, st *store.Store, vat string) {
	t.Helper()
	restored := readLifecycleObligations(t, st, vat)
	if got := restored["2027-07-01"]; got.state != filing.ObligationCancelled {
		t.Fatalf("July VAT after exemption end = %+v, want still cancelled", got)
	}
	for _, period := range []string{"2027-08-01", "2027-09-01", "2027-10-01", "2027-11-01"} {
		got := restored[period]
		if got.state != filing.ObligationScheduled || got.cancelReason != "" {
			t.Fatalf("VAT period %s after exemption end = %+v, want restored", period, got)
		}
	}
}

func f3jTaxpayerAccreditationEvent(t *testing.T, id, action, nextState, day string) filing.Event {
	t.Helper()
	payload := map[string]any{
		"schema_id":          "TransitionData",
		"schema_version":     1,
		"action":             action,
		"target":             "taxpayer-1",
		"target_kind":        "taxpayer",
		"revision":           2,
		"previous_state":     "active",
		"next_state":         nextState,
		"changed_fields":     []string{"state", "filing_signal"},
		"effective_date":     day,
		"taxpayer_reference": "taxpayer-1",
		"tax_type":           "vat",
		"actor":              "principal-officer",
	}
	return filing.Event{
		ID: id, Source: "urn:civiclevy:registry", Type: "io.civiclevy.registry." + action,
		Subject: "taxpayer-1", Time: inboxInstant, Data: inboxPayload(t, payload),
	}
}
