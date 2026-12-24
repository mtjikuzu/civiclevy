package filing_test

import (
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/mtjikuzu/civiclevy/internal/clock"
	"github.com/mtjikuzu/civiclevy/internal/domain"
	"github.com/mtjikuzu/civiclevy/internal/filing"
	"github.com/mtjikuzu/civiclevy/internal/store"
)

type frequencyObligation struct {
	reference     string
	returnType    string
	periodStart   string
	periodEnd     string
	opensOn       string
	statutoryDue  string
	effectiveDue  string
	state         string
	cancelReason  string
	filedReturn   string
	obligationRev int
}

func frequencyChangeEvent(t *testing.T, id, registration, day, cadence string) filing.Event {
	t.Helper()
	payload := map[string]any{
		"schema_id":              "TransitionData",
		"schema_version":         1,
		"action":                 "frequency_approve",
		"target":                 "frequency-change-1",
		"target_kind":            "frequency-change",
		"revision":               2,
		"previous_state":         "commissioner_escalation",
		"next_state":             "approved",
		"changed_fields":         []string{"state", "frequency"},
		"registration_reference": registration,
		"taxpayer_reference":     "taxpayer-1",
		"effective_date":         day,
		"filing_cadence":         cadence,
	}
	return filing.Event{
		ID: id, Source: "urn:civiclevy:registry",
		Type: filing.EventTypeFrequencyApprove, Subject: "frequency-change-1",
		Time: inboxInstant, Data: inboxPayload(t, payload),
	}
}

func readFrequencyObligations(t *testing.T, st *store.Store, registration string) []frequencyObligation {
	t.Helper()
	rows, err := st.Query(t.Context(),
		`SELECT reference, return_type, period_start, period_end, opens_on,
		        statutory_due_date, effective_due_date, state, cancel_reason,
		        filed_return, revision
		 FROM obligation WHERE registration_reference = $1
		 ORDER BY return_type, period_start`, registration)
	if err != nil {
		t.Fatalf("query obligations for %s: %v", registration, err)
	}
	defer rows.Close()
	var out []frequencyObligation
	for rows.Next() {
		var item frequencyObligation
		if err := rows.Scan(&item.reference, &item.returnType, &item.periodStart,
			&item.periodEnd, &item.opensOn, &item.statutoryDue, &item.effectiveDue,
			&item.state, &item.cancelReason, &item.filedReturn, &item.obligationRev); err != nil {
			t.Fatalf("scan obligation for %s: %v", registration, err)
		}
		out = append(out, item)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("iterate obligations for %s: %v", registration, err)
	}
	return out
}

func frequencyObligationAt(t *testing.T, obligations []frequencyObligation,
	returnType, periodStart string,
) frequencyObligation {
	t.Helper()
	for _, item := range obligations {
		if item.returnType == returnType && item.periodStart == periodStart {
			return item
		}
	}
	t.Fatalf("no %s obligation starting %s in %+v", returnType, periodStart, obligations)
	return frequencyObligation{}
}

func frequencyStart(t *testing.T, horizon int, at time.Time) (
	*store.Store, *filing.ViewReceiver, string,
) {
	t.Helper()
	pack := f1dReferencePack(t)
	pack.Filing.ObligationHorizonMonths = horizon
	const registration = "typereg-vat"
	const effectiveStart = "2026-06-01"
	reader := &fakeSnapshotReader{responses: map[string]snapshotResponse{
		registration: {snapshot: monthlySnapshotFrom(registration, effectiveStart, at)},
	}}
	st, receiver := newSuspensionReceiver(t, pack, reader, at)
	start := lifecycleStartEvent(t, "evt-start-"+registration, registration, effectiveStart)
	start.Time, _ = time.Parse(time.DateOnly, effectiveStart)
	receiveLifecycle(t, receiver, start)
	return st, receiver, registration
}

func TestF3fFrequencyChangeCancelsUnfiledMonthsAndDerivesQuarter(t *testing.T) {
	t.Parallel()
	at := time.Date(2026, 9, 1, 12, 0, 0, 0, time.UTC)
	st, receiver, registration := frequencyStart(t, 4, at)
	initial := readFrequencyObligations(t, st, registration)
	if len(initial) != 7 {
		t.Fatalf("initial obligations = %d, want 7 monthly periods", len(initial))
	}
	change := frequencyChangeEvent(t, "evt-frequency-f3f", registration, "2026-10-01", "quarterly")
	receiveLifecycle(t, receiver, change)

	obligations := readFrequencyObligations(t, st, registration)
	if len(obligations) != 9 {
		t.Fatalf("obligations after change = %d, want 7 monthly rows and 2 quarterly rows", len(obligations))
	}
	assertMonthlyUnchanged(t, obligations, "2026-06-01", "2026-07-01", "2026-08-01", "2026-09-01")
	assertMonthlyFrequencyCancelled(t, obligations, "2026-10-01", "2026-11-01", "2026-12-01")
	assertQuarterlyChange(t, obligations, registration)
	view := readStoredView(t, st, registration)
	if view.frequency != "quarterly" || view.revision != 2 {
		t.Fatalf("view after frequency change = %+v, want quarterly revision 2", view)
	}
	assertFrequencyStateAndEvents(t, st, registration, change.ID)
}

func assertMonthlyUnchanged(t *testing.T, obligations []frequencyObligation, starts ...string) {
	t.Helper()
	for _, start := range starts {
		got := frequencyObligationAt(t, obligations, "vat_monthly", start)
		if got.state != filing.ObligationScheduled || got.cancelReason != "" || got.obligationRev != 1 {
			t.Fatalf("monthly %s after change = %+v, want scheduled unchanged", start, got)
		}
	}
}

func assertMonthlyFrequencyCancelled(t *testing.T, obligations []frequencyObligation, starts ...string) {
	t.Helper()
	for _, start := range starts {
		got := frequencyObligationAt(t, obligations, "vat_monthly", start)
		if got.state != filing.ObligationCancelled || got.cancelReason != "frequency" || got.obligationRev != 2 {
			t.Fatalf("monthly %s after change = %+v, want cancelled with cause frequency", start, got)
		}
	}
}

func assertQuarterlyChange(t *testing.T, obligations []frequencyObligation, registration string) {
	t.Helper()
	quarter := frequencyObligationAt(t, obligations, "vat_quarterly", "2026-10-01")
	if quarter.periodEnd != "2027-01-01" || quarter.statutoryDue != "2027-01-20" ||
		quarter.effectiveDue != "2027-01-20" || quarter.state != filing.ObligationScheduled ||
		quarter.reference != filing.ObligationReference(registration, "vat_quarterly", "2026-10-01") {
		t.Fatalf("quarterly obligation = %+v, want October to December due 2027-01-20", quarter)
	}
	nextQuarter := frequencyObligationAt(t, obligations, "vat_quarterly", "2027-01-01")
	if nextQuarter.periodEnd != "2027-04-01" || nextQuarter.statutoryDue != "2027-04-20" {
		t.Fatalf("next quarterly obligation = %+v, want January to March due 2027-04-20", nextQuarter)
	}
}

func assertFrequencyStateAndEvents(t *testing.T, st *store.Store, registration, sourceEvent string) {
	t.Helper()
	var factCount int
	if err := st.QueryRow(t.Context(),
		`SELECT count(*) FROM registration_view_fact
		 WHERE registration_reference = $1 AND kind = $2 AND effective_from = '2026-10-01'
		   AND value->>'frequency' = 'quarterly'`, registration, filing.FactFrequency).Scan(&factCount); err != nil {
		t.Fatalf("count frequency facts: %v", err)
	}
	if factCount != 1 {
		t.Fatalf("frequency facts = %d, want 1", factCount)
	}
	assertMovedHistory(t, st, registration, "cancelled", "frequency", sourceEvent, 3)
	assertFrequencyCancelledEvents(t, st, sourceEvent, 3)
}

func assertFrequencyCancelledEvents(t *testing.T, st *store.Store, sourceEvent string, want int) {
	t.Helper()
	rows, err := st.Query(t.Context(),
		`SELECT data FROM outbox WHERE event_type = $1 ORDER BY sequence`,
		filing.EventType(filing.ActionObligationCancelled))
	if err != nil {
		t.Fatalf("query frequency cancelled events: %v", err)
	}
	defer rows.Close()
	count := 0
	for rows.Next() {
		var raw []byte
		if err := rows.Scan(&raw); err != nil {
			t.Fatalf("scan cancelled event: %v", err)
		}
		var payload filing.ObligationCancelledPayload
		if err := json.Unmarshal(raw, &payload); err != nil {
			t.Fatalf("decode cancelled payload: %v", err)
		}
		if payload.Cause != "frequency" || payload.SourceEvent != sourceEvent || payload.Obligation == "" {
			t.Fatalf("cancelled payload = %+v", payload)
		}
		count++
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("iterate cancelled events: %v", err)
	}
	if count != want {
		t.Fatalf("frequency cancelled events = %d, want %d", count, want)
	}
}

func TestF3fFrequencyChangeCoversEveryDayOnce(t *testing.T) {
	t.Parallel()
	at := time.Date(2026, 9, 1, 12, 0, 0, 0, time.UTC)
	st, receiver, registration := frequencyStart(t, 4, at)
	receiveLifecycle(t, receiver,
		frequencyChangeEvent(t, "evt-frequency-coverage", registration, "2026-10-01", "quarterly"))
	obligations := readFrequencyObligations(t, st, registration)
	start, err := time.Parse(time.DateOnly, "2026-09-01")
	if err != nil {
		t.Fatal(err)
	}
	end, err := time.Parse(time.DateOnly, "2027-01-01")
	if err != nil {
		t.Fatal(err)
	}
	for day := start; day.Before(end); day = day.AddDate(0, 0, 1) {
		key := day.Format(time.DateOnly)
		covered := 0
		for _, item := range obligations {
			if item.state == filing.ObligationCancelled {
				continue
			}
			if item.periodStart <= key && key < item.periodEnd {
				covered++
			}
		}
		if covered != 1 {
			t.Fatalf("day %s covered by %d live obligations, want 1: %+v", key, covered, obligations)
		}
	}
}

func TestF3fFrequencyReversionReturnsToMonthly(t *testing.T) {
	t.Parallel()
	at := time.Date(2026, 9, 1, 12, 0, 0, 0, time.UTC)
	st, receiver, registration := frequencyStart(t, 8, at)
	receiveLifecycle(t, receiver,
		frequencyChangeEvent(t, "evt-frequency-quarterly", registration, "2026-10-01", "quarterly"))
	revert := frequencyChangeEvent(t, "evt-frequency-revert", registration, "2027-01-01", "monthly")
	receiveLifecycle(t, receiver, revert)

	obligations := readFrequencyObligations(t, st, registration)
	for _, start := range []string{
		"2027-01-01", "2027-02-01", "2027-03-01", "2027-04-01",
		"2027-05-01", "2027-06-01", "2027-07-01", "2027-08-01",
	} {
		got := frequencyObligationAt(t, obligations, "vat_monthly", start)
		if got.state != filing.ObligationScheduled || got.cancelReason != "" {
			t.Fatalf("monthly %s after reversion = %+v, want scheduled", start, got)
		}
	}
	for _, start := range []string{"2027-01-01", "2027-04-01"} {
		got := frequencyObligationAt(t, obligations, "vat_quarterly", start)
		if got.state != filing.ObligationCancelled || got.cancelReason != "frequency" {
			t.Fatalf("quarterly %s after reversion = %+v, want cancelled with cause frequency", start, got)
		}
	}
	keptQuarter := frequencyObligationAt(t, obligations, "vat_quarterly", "2026-10-01")
	if keptQuarter.state != filing.ObligationScheduled {
		t.Fatalf("quarterly 2026-10-01 after reversion = %+v, want still scheduled", keptQuarter)
	}
	for _, start := range []string{"2026-10-01", "2026-11-01", "2026-12-01"} {
		got := frequencyObligationAt(t, obligations, "vat_monthly", start)
		if got.state != filing.ObligationCancelled || got.cancelReason != "frequency" {
			t.Fatalf("monthly %s after reversion = %+v, want still cancelled", start, got)
		}
	}
	view := readStoredView(t, st, registration)
	if view.frequency != "monthly" || view.revision != 3 {
		t.Fatalf("view after reversion = %+v, want monthly revision 3", view)
	}
	assertMovedHistory(t, st, registration, filing.ObligationScheduled, "frequency", revert.ID, 4)
	assertFrequencyRestoredEvents(t, st, revert.ID, 4)
}

func assertFrequencyRestoredEvents(t *testing.T, st *store.Store, sourceEvent string, want int) {
	t.Helper()
	rows, err := st.Query(t.Context(),
		`SELECT data FROM outbox WHERE event_type = $1 ORDER BY sequence`,
		filing.EventType(filing.ActionObligationRestored))
	if err != nil {
		t.Fatalf("query frequency restored events: %v", err)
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
			t.Fatalf("decode restored payload: %v", err)
		}
		if payload.Cause != "frequency" || payload.SourceEvent != sourceEvent || payload.Obligation == "" {
			t.Fatalf("restored payload = %+v", payload)
		}
		count++
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("iterate restored events: %v", err)
	}
	if count != want {
		t.Fatalf("frequency restored events = %d, want %d", count, want)
	}
}

func TestF3fFrequencyChangeKeepsFiledPeriod(t *testing.T) {
	t.Parallel()
	at := time.Date(2026, 9, 1, 12, 0, 0, 0, time.UTC)
	st, receiver, registration := frequencyStart(t, 4, at)
	if _, err := st.Exec(t.Context(),
		`UPDATE obligation SET state = 'filed', filed_return = 'return-filed'
		 WHERE registration_reference = $1 AND return_type = 'vat_monthly' AND period_start = '2026-11-01'`,
		registration); err != nil {
		t.Fatalf("mark November filed: %v", err)
	}
	before := frequencyObligationAt(t, readFrequencyObligations(t, st, registration),
		"vat_monthly", "2026-11-01")
	receiveLifecycle(t, receiver,
		frequencyChangeEvent(t, "evt-frequency-filed", registration, "2026-10-01", "quarterly"))
	obligations := readFrequencyObligations(t, st, registration)
	after := frequencyObligationAt(t, obligations, "vat_monthly", "2026-11-01")
	if after != before || after.state != "filed" || after.filedReturn != "return-filed" || after.cancelReason != "" {
		t.Fatalf("filed November after change = %+v, want unchanged %+v", after, before)
	}
	for _, start := range []string{"2026-10-01", "2026-12-01"} {
		got := frequencyObligationAt(t, obligations, "vat_monthly", start)
		if got.state != filing.ObligationCancelled || got.cancelReason != "frequency" {
			t.Fatalf("unfiled monthly %s = %+v, want cancelled", start, got)
		}
	}
	for _, item := range obligations {
		if item.returnType == "vat_quarterly" && item.periodStart == "2026-10-01" {
			t.Fatalf("quarterly obligation overlaps filed November period: %+v", item)
		}
	}
}

func TestF3fFrequencyDeliveredTwiceAndSecondFactConverge(t *testing.T) {
	t.Parallel()
	at := time.Date(2026, 9, 1, 12, 0, 0, 0, time.UTC)
	st, receiver, registration := frequencyStart(t, 4, at)
	change := frequencyChangeEvent(t, "evt-frequency-repeat", registration, "2026-10-01", "quarterly")
	receiveLifecycle(t, receiver, change)
	before := suspensionFootprint(t, st)
	beforeState := suspensionFootprintExcludingInbox(t, st)
	receiveLifecycle(t, receiver, change)
	if after := suspensionFootprint(t, st); after != before {
		t.Fatalf("footprint after redelivery:\nbefore=%s\nafter=%s", before, after)
	}
	second := frequencyChangeEvent(t, "evt-frequency-repeat-second", registration, "2026-10-01", "quarterly")
	receiveLifecycle(t, receiver, second)
	if after := suspensionFootprintExcludingInbox(t, st); after != beforeState {
		t.Fatalf("footprint after second frequency fact:\nbefore=%s\nafter=%s", beforeState, after)
	}
	if got := filingInboxCount(t, st); got != 3 {
		t.Fatalf("inbox rows = %d, want 3", got)
	}
}

func TestF3fFrequencyEventsRefusedWhenMalformedWithoutChange(t *testing.T) {
	t.Parallel()
	at := time.Date(2026, 9, 1, 12, 0, 0, 0, time.UTC)
	st, receiver, registration := frequencyStart(t, 4, at)
	before := suspensionFootprint(t, st)
	base := frequencyChangeEvent(t, "evt-frequency-bad", registration, "2026-10-01", "quarterly")
	cases := []struct {
		name string
		edit func(map[string]any)
	}{
		{"registration reference missing", func(p map[string]any) { delete(p, "registration_reference") }},
		{"effective date missing", func(p map[string]any) { delete(p, "effective_date") }},
		{"effective date invalid", func(p map[string]any) { p["effective_date"] = "2026-02-30" }},
		{"filing cadence missing", func(p map[string]any) { delete(p, "filing_cadence") }},
		{"filing cadence unknown", func(p map[string]any) { p["filing_cadence"] = "weekly" }},
		{"action mismatch", func(p map[string]any) { p["action"] = "frequency_reject" }},
	}
	for _, tc := range cases {
		event := base
		event.ID = "evt-frequency-bad-" + strings.ReplaceAll(tc.name, " ", "-")
		var payload map[string]any
		if err := json.Unmarshal(event.Data, &payload); err != nil {
			t.Fatalf("decode frequency payload: %v", err)
		}
		tc.edit(payload)
		event.Data = inboxPayload(t, payload)
		err := receiver.Receive(t.Context(), filing.Destination, event)
		if !errors.Is(err, domain.ErrMalformedPayload) {
			t.Fatalf("%s error = %v, want malformed-payload", tc.name, err)
		}
		if after := suspensionFootprint(t, st); after != before {
			t.Fatalf("%s changed state:\nbefore=%s\nafter=%s", tc.name, before, after)
		}
	}
}

func TestF3fFrequencyFactsWithoutViewAreIgnored(t *testing.T) {
	t.Parallel()
	at := time.Date(2026, 9, 1, 12, 0, 0, 0, time.UTC)
	pack := f1dReferencePack(t)
	_, receiver := newSuspensionReceiver(t, pack, nil, at)
	event := frequencyChangeEvent(t, "evt-frequency-no-view", "typereg-absent", "2026-10-01", "quarterly")
	if err := receiver.Receive(t.Context(), filing.Destination, event); err != nil {
		t.Fatalf("receive frequency change without view: %v", err)
	}
}

func TestF3fFrequencyChangeHorizonKeepsNewCadenceFromItsEffect(t *testing.T) {
	t.Parallel()
	at := time.Date(2026, 9, 1, 12, 0, 0, 0, time.UTC)
	pack := f1dReferencePack(t)
	pack.Filing.ObligationHorizonMonths = 4
	const registration = "typereg-vat"
	reader := &fakeSnapshotReader{responses: map[string]snapshotResponse{
		registration: {snapshot: monthlySnapshotFrom(registration, "2026-06-01", at)},
	}}
	st, receiver := newSuspensionReceiver(t, pack, reader, at)
	start := lifecycleStartEvent(t, "evt-start-"+registration, registration, "2026-06-01")
	start.Time, _ = time.Parse(time.DateOnly, "2026-06-01")
	receiveLifecycle(t, receiver, start)
	receiveLifecycle(t, receiver,
		frequencyChangeEvent(t, "evt-frequency-horizon", registration, "2026-10-01", "quarterly"))

	later := time.Date(2027, 1, 15, 12, 0, 0, 0, time.UTC)
	daily := filing.NewDaily(st, pack, clock.NewFixedClock(later))
	if err := daily.RunHorizon(t.Context()); err != nil {
		t.Fatalf("RunHorizon: %v", err)
	}
	obligations := readFrequencyObligations(t, st, registration)
	for _, item := range obligations {
		if item.returnType == "vat_quarterly" && item.periodStart < "2026-10-01" {
			t.Fatalf("horizon derived quarterly period before frequency change: %+v", item)
		}
		if item.returnType == "vat_monthly" && item.periodStart >= "2026-10-01" &&
			item.state != filing.ObligationCancelled {
			t.Fatalf("horizon revived monthly period after frequency change: %+v", item)
		}
	}
	quarter := frequencyObligationAt(t, obligations, "vat_quarterly", "2027-04-01")
	if quarter.periodEnd != "2027-07-01" || quarter.state != filing.ObligationScheduled {
		t.Fatalf("horizon quarter = %+v, want April to June scheduled", quarter)
	}
}
