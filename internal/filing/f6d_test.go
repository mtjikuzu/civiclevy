package filing_test

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/filing"
	"github.com/mtjikuzu/civiclevy/internal/store"
)

type f6dHarness struct {
	st    *store.Store
	pack  *countrypack.Pack
	base  string
	clock *dailyTestClock
	daily *filing.Daily
}

type f6dRequestRow struct {
	Reference             string
	RegistrationReference string
	TaxpayerReference     string
	TaxType               string
	ScopeKey              string
	Blocked               bool
	RequestedOn           string
}

type f6dSkipRow struct {
	RunWindow  time.Time
	Obligation string
	Reason     string
}

func f6dPrepare(t *testing.T, refs ...string) f6dHarness {
	t.Helper()
	st, pack, base := seedDailyRegistrations(t, 12, refs...)
	pack.Filing.NonFilers.CaseGranularity = countrypack.CaseGranularityOnePerPeriod
	segments := make(map[string]string, len(refs))
	for _, ref := range refs {
		segments[ref] = countrypack.SizeSmall
	}
	setF6aSegments(t, st, pack, segments)
	c := newDailyTestClock(time.Date(2027, time.January, 15, 2, 0, 0, 0, time.UTC))
	daily := filing.NewDaily(st, pack, c)
	if err := daily.RunOpen(t.Context()); err != nil {
		t.Fatalf("RunOpen: %v", err)
	}
	c.Set(time.Date(2027, time.January, 21, 2, 0, 0, 0, time.UTC))
	if err := daily.RunOverdue(t.Context()); err != nil {
		t.Fatalf("RunOverdue: %v", err)
	}
	c.Set(f6dDay91())
	if err := daily.RunEscalation(t.Context()); err != nil {
		t.Fatalf("RunEscalation: %v", err)
	}
	return f6dHarness{st: st, pack: pack, base: base, clock: c, daily: daily}
}

func f6dDay91() time.Time {
	return time.Date(2027, time.April, 21, 2, 0, 0, 0, time.UTC)
}

func f6dMakeFresh(t *testing.T, h f6dHarness, at time.Time) {
	t.Helper()
	if err := filing.NewReliefHolds(h.st, h.pack).Heartbeat(t.Context(),
		filing.EnforcementSource, at); err != nil {
		t.Fatalf("record fresh relief checkpoint: %v", err)
	}
}

func f6dDeliverHold(t *testing.T, st *store.Store, id string, placed bool,
	in filing.ReliefHoldInput, eventTime time.Time,
) {
	t.Helper()
	var payload any
	var eventType string
	var err error
	if placed {
		payload, err = filing.BuildReliefHoldPlaced(in)
		eventType = filing.EventTypeReliefHoldPlaced
	} else {
		payload, err = filing.BuildReliefHoldLifted(in)
		eventType = filing.EventTypeReliefHoldLifted
	}
	if err != nil {
		t.Fatalf("build relief hold event: %v", err)
	}
	raw, err := json.Marshal(payload)
	if err != nil {
		t.Fatalf("encode relief hold event: %v", err)
	}
	inbox := filing.NewInbox(st, newDailyTestClock(eventTime),
		filing.WithInboxApply(filing.NewReliefHoldProjector().Apply))
	event := filing.Event{
		ID: id, Source: filing.EnforcementSource, Type: eventType,
		Subject: "subject-" + id, Time: eventTime, Data: raw,
	}
	if err := inbox.Receive(t.Context(), filing.Destination, event); err != nil {
		t.Fatalf("receive relief hold event %s: %v", id, err)
	}
}

func f6dRequests(t *testing.T, st *store.Store, ref string) []f6dRequestRow {
	t.Helper()
	rows, err := st.Query(t.Context(),
		`SELECT reference, registration_reference, taxpayer_reference, tax_type,
		        scope_key, collection_actions_blocked, requested_on
		 FROM non_filer_case_request WHERE registration_reference = $1
		 ORDER BY reference`, ref)
	if err != nil {
		t.Fatalf("list non-filer case requests: %v", err)
	}
	defer rows.Close()
	var out []f6dRequestRow
	for rows.Next() {
		var row f6dRequestRow
		if err := rows.Scan(&row.Reference, &row.RegistrationReference, &row.TaxpayerReference,
			&row.TaxType, &row.ScopeKey, &row.Blocked, &row.RequestedOn); err != nil {
			t.Fatalf("scan non-filer case request: %v", err)
		}
		out = append(out, row)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("iterate non-filer case requests: %v", err)
	}
	return out
}

func f6dRequestCount(t *testing.T, st *store.Store) int {
	t.Helper()
	return f6dScalar(t, st, `SELECT count(*) FROM non_filer_case_request`)
}

func f6dEventCount(t *testing.T, st *store.Store) int {
	t.Helper()
	return f6dScalar(t, st,
		`SELECT count(*) FROM outbox WHERE event_type = $1`,
		filing.EventType(filing.ActionNonFilerCaseRequested))
}

func f6dSkipCount(t *testing.T, st *store.Store) int {
	t.Helper()
	return f6dScalar(t, st, `SELECT count(*) FROM relief_check_skip`)
}

func f6dScalar(t *testing.T, st *store.Store, query string, args ...any) int {
	t.Helper()
	var got int
	if err := st.QueryRow(t.Context(), query, args...).Scan(&got); err != nil {
		t.Fatalf("scalar %q: %v", query, err)
	}
	return got
}

func f6dCoveredObligations(t *testing.T, st *store.Store, request string) []string {
	t.Helper()
	rows, err := st.Query(t.Context(),
		`SELECT o.reference
		 FROM non_filer_case_request_obligation c
		 JOIN obligation o ON o.reference = c.obligation
		 WHERE c.request = $1 ORDER BY o.period_start, o.reference`, request)
	if err != nil {
		t.Fatalf("list covered obligations: %v", err)
	}
	defer rows.Close()
	var refs []string
	for rows.Next() {
		var ref string
		if err := rows.Scan(&ref); err != nil {
			t.Fatalf("scan covered obligation: %v", err)
		}
		refs = append(refs, ref)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("iterate covered obligations: %v", err)
	}
	return refs
}

func f6dSkips(t *testing.T, st *store.Store) []f6dSkipRow {
	t.Helper()
	rows, err := st.Query(t.Context(),
		`SELECT run_window, obligation, reason FROM relief_check_skip ORDER BY id`)
	if err != nil {
		t.Fatalf("list relief check skips: %v", err)
	}
	defer rows.Close()
	var out []f6dSkipRow
	for rows.Next() {
		var row f6dSkipRow
		if err := rows.Scan(&row.RunWindow, &row.Obligation, &row.Reason); err != nil {
			t.Fatalf("scan relief check skip: %v", err)
		}
		out = append(out, row)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("iterate relief check skips: %v", err)
	}
	return out
}

func f6dReadEvent(t *testing.T, st *store.Store, request string) filing.NonFilerCaseRequested {
	t.Helper()
	var eventID, subject, eventType string
	var eventTime time.Time
	var raw []byte
	if err := st.QueryRow(t.Context(),
		`SELECT event_id, event_type, subject, event_time, data
		 FROM outbox WHERE event_id = $1`, "non-filer-case-requested:"+request).
		Scan(&eventID, &eventType, &subject, &eventTime, &raw); err != nil {
		t.Fatalf("read non-filer case event for %s: %v", request, err)
	}
	row := f6dRequests(t, st, subject)
	if len(row) != 1 || row[0].Reference != request {
		t.Fatalf("event subject %s request rows = %+v, want request %s", subject, row, request)
	}
	if eventType != filing.EventType(filing.ActionNonFilerCaseRequested) ||
		eventTime.IsZero() || subject != row[0].RegistrationReference {
		t.Fatalf("event envelope = %s/%s at %s", eventType, subject, eventTime)
	}
	payload, err := filing.ReadNonFilerCaseRequested(raw)
	if err != nil {
		t.Fatalf("read non-filer case event payload: %v", err)
	}
	return payload
}

func TestF6dActiveReliefHoldPublishesBlockedRequest(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		in   filing.ReliefHoldInput
	}{
		{name: "registration scope", in: filing.ReliefHoldInput{
			HoldReference: "HOLD-F6D-REG", RegistrationReference: "typereg-1",
			EffectiveAt: time.Date(2027, time.April, 20, 12, 0, 0, 0, time.UTC),
		}},
		{name: "taxpayer scope", in: filing.ReliefHoldInput{
			HoldReference: "HOLD-F6D-TP", TaxpayerReference: "taxpayer-1",
			TaxType: "vat", EffectiveAt: time.Date(2027, time.April, 20, 12, 0, 0, 0, time.UTC),
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			f6dAssertActiveHoldRequest(t, tc.in)
		})
	}
}

func f6dAssertActiveHoldRequest(t *testing.T, hold filing.ReliefHoldInput) {
	t.Helper()
	h := f6dPrepare(t, "typereg-1")
	eventTime := time.Date(2027, time.April, 21, 1, 30, 0, 0, time.UTC)
	f6dDeliverHold(t, h.st, "evt-f6d-hold-active", true, hold, eventTime)
	if err := h.daily.RunNonFilerCases(t.Context()); err != nil {
		t.Fatalf("RunNonFilerCases: %v", err)
	}
	requests := f6dRequests(t, h.st, "typereg-1")
	if len(requests) != 1 {
		t.Fatalf("non-filer case requests = %+v, want one", requests)
	}
	request := requests[0]
	escalated := readF6aFirstObligation(t, h.st, "typereg-1")
	if !request.Blocked || request.RegistrationReference != "typereg-1" ||
		request.TaxpayerReference != "taxpayer-1" || request.TaxType != "vat" ||
		request.RequestedOn != "2027-04-21" ||
		request.ScopeKey != "period:"+escalated.Reference {
		t.Fatalf("non-filer case request = %+v, obligation %s", request, escalated.Reference)
	}
	covered := f6dCoveredObligations(t, h.st, request.Reference)
	if len(covered) != 1 || covered[0] != escalated.Reference {
		t.Fatalf("covered obligations = %v, want [%s]", covered, escalated.Reference)
	}
	payload := f6dReadEvent(t, h.st, request.Reference)
	if !payload.CollectionActionsBlocked || payload.RequestReference != request.Reference ||
		payload.RequestedOn != "2027-04-21" || len(payload.Obligations) != 1 ||
		payload.Obligations[0].Reference != escalated.Reference ||
		payload.Obligations[0].DaysOverdue != 91 {
		t.Fatalf("non_filer_case_requested payload = %+v", payload)
	}
	if got := f6dEventCount(t, h.st); got != 1 {
		t.Fatalf("non-filer case events = %d, want 1", got)
	}
	assertF6dRerunsPublishNothing(t, h)
}

func assertF6dRerunsPublishNothing(t *testing.T, h f6dHarness) {
	t.Helper()
	if err := h.daily.RunNonFilerCases(t.Context()); err != nil {
		t.Fatalf("repeat RunNonFilerCases same day: %v", err)
	}
	h.clock.Set(f6dDay91().AddDate(0, 0, 1))
	if err := h.daily.RunNonFilerCases(t.Context()); err != nil {
		t.Fatalf("next-day RunNonFilerCases: %v", err)
	}
	if got := f6dRequestCount(t, h.st); got != 1 {
		t.Fatalf("requests after reruns = %d, want 1", got)
	}
	if got := f6dEventCount(t, h.st); got != 1 {
		t.Fatalf("events after reruns = %d, want 1", got)
	}
	if got := f6dSkipCount(t, h.st); got != 0 {
		t.Fatalf("skip rows after reruns = %d, want 0", got)
	}
}

func TestF6dLiftedReliefHoldDoesNotBlockCollection(t *testing.T) {
	t.Parallel()
	h := f6dPrepare(t, "typereg-1")
	placedAt := time.Date(2027, time.April, 1, 12, 0, 0, 0, time.UTC)
	liftedAt := time.Date(2027, time.April, 20, 12, 0, 0, 0, time.UTC)
	eventTime := time.Date(2027, time.April, 21, 1, 30, 0, 0, time.UTC)
	registrationHold := filing.ReliefHoldInput{
		HoldReference: "HOLD-F6D-LIFTED", RegistrationReference: "typereg-1",
		EffectiveAt: placedAt,
	}
	f6dDeliverHold(t, h.st, "evt-f6d-lift-placed", true, registrationHold, eventTime)
	registrationHold.EffectiveAt = liftedAt
	f6dDeliverHold(t, h.st, "evt-f6d-lift-lifted", false, registrationHold, eventTime)
	if err := h.daily.RunNonFilerCases(t.Context()); err != nil {
		t.Fatalf("RunNonFilerCases: %v", err)
	}
	requests := f6dRequests(t, h.st, "typereg-1")
	if len(requests) != 1 || requests[0].Blocked {
		t.Fatalf("request under lifted hold = %+v, want one unblocked request", requests)
	}
	payload := f6dReadEvent(t, h.st, requests[0].Reference)
	if payload.CollectionActionsBlocked {
		t.Fatalf("non_filer_case_requested collection_actions_blocked = true, want false")
	}
}

func TestF6dStaleReliefViewSkipsThenFreshRunPublishes(t *testing.T) {
	t.Parallel()
	h := f6dPrepare(t, "typereg-1")
	escalated := readF6aFirstObligation(t, h.st, "typereg-1")
	if err := h.daily.RunNonFilerCases(t.Context()); err != nil {
		t.Fatalf("RunNonFilerCases with stale relief view: %v", err)
	}
	if got := f6dRequestCount(t, h.st); got != 0 {
		t.Fatalf("requests with stale relief view = %d, want 0", got)
	}
	if got := f6dEventCount(t, h.st); got != 0 {
		t.Fatalf("events with stale relief view = %d, want 0", got)
	}
	skips := f6dSkips(t, h.st)
	wantWindow := time.Date(2027, time.April, 21, 0, 0, 0, 0, time.UTC)
	if len(skips) != 1 || skips[0].Obligation != escalated.Reference ||
		skips[0].Reason != filing.ReliefCheckSkipReasonNotFresh ||
		!skips[0].RunWindow.Equal(wantWindow) {
		t.Fatalf("relief check skips = %+v, want one for %s at %s",
			skips, escalated.Reference, wantWindow)
	}

	nextDay := f6dDay91().AddDate(0, 0, 1)
	h.clock.Set(nextDay)
	f6dMakeFresh(t, h, nextDay)
	if err := h.daily.RunNonFilerCases(t.Context()); err != nil {
		t.Fatalf("RunNonFilerCases with fresh relief view: %v", err)
	}
	requests := f6dRequests(t, h.st, "typereg-1")
	if len(requests) != 1 || requests[0].Blocked {
		t.Fatalf("requests after fresh run = %+v, want one unblocked", requests)
	}
	covered := f6dCoveredObligations(t, h.st, requests[0].Reference)
	if len(covered) != 1 || covered[0] != escalated.Reference {
		t.Fatalf("covered obligations after fresh run = %v, want [%s]",
			covered, escalated.Reference)
	}
	if got := f6dSkipCount(t, h.st); got != 1 {
		t.Fatalf("skip rows after fresh run = %d, want the original one", got)
	}
}

func TestF6dConsolidatedGranularityListsAllEscalatedPeriods(t *testing.T) {
	t.Parallel()
	st, pack, _ := seedDailyRegistrations(t, 12, "typereg-1")
	pack.Filing.NonFilers.CaseGranularity = countrypack.CaseGranularityConsolidatedPerRegistration
	setF6aSegments(t, st, pack, map[string]string{"typereg-1": countrypack.SizeSmall})
	c := newDailyTestClock(time.Date(2027, time.January, 15, 2, 0, 0, 0, time.UTC))
	daily := filing.NewDaily(st, pack, c)
	if err := daily.RunOpen(t.Context()); err != nil {
		t.Fatalf("RunOpen: %v", err)
	}
	c.Set(time.Date(2027, time.January, 21, 2, 0, 0, 0, time.UTC))
	if err := daily.RunOverdue(t.Context()); err != nil {
		t.Fatalf("RunOverdue: %v", err)
	}
	runAt := time.Date(2027, time.June, 21, 2, 0, 0, 0, time.UTC)
	c.Set(runAt)
	if err := daily.RunOpen(t.Context()); err != nil {
		t.Fatalf("RunOpen at day 91 for third period: %v", err)
	}
	if err := daily.RunOverdue(t.Context()); err != nil {
		t.Fatalf("RunOverdue at day 91 for third period: %v", err)
	}
	if err := daily.RunEscalation(t.Context()); err != nil {
		t.Fatalf("RunEscalation at day 91 for third period: %v", err)
	}
	escalated := f6dReadEscalatedObligations(t, st, "typereg-1")
	if len(escalated) != 3 {
		t.Fatalf("escalated obligations = %v, want three", escalated)
	}
	f6dMakeFresh(t, f6dHarness{st: st, pack: pack}, runAt)
	if err := daily.RunNonFilerCases(t.Context()); err != nil {
		t.Fatalf("RunNonFilerCases: %v", err)
	}
	requests := f6dRequests(t, st, "typereg-1")
	if len(requests) != 1 || requests[0].Blocked ||
		requests[0].ScopeKey != "registration:typereg-1" ||
		requests[0].RequestedOn != "2027-06-21" {
		t.Fatalf("consolidated request = %+v, want one for the registration", requests)
	}
	covered := f6dCoveredObligations(t, st, requests[0].Reference)
	if strings.Join(covered, ",") != strings.Join(escalated, ",") {
		t.Fatalf("consolidated covered obligations = %v, want %v", covered, escalated)
	}
	payload := f6dReadEvent(t, st, requests[0].Reference)
	if len(payload.Obligations) != 3 {
		t.Fatalf("consolidated payload obligations = %d, want 3", len(payload.Obligations))
	}
	for i, obligation := range payload.Obligations {
		if obligation.Reference != escalated[i] {
			t.Fatalf("payload obligation %d = %s, want %s", i, obligation.Reference, escalated[i])
		}
	}
	if got := f6dEventCount(t, st); got != 1 {
		t.Fatalf("consolidated events = %d, want 1", got)
	}
}

func f6dReadEscalatedObligations(t *testing.T, st *store.Store, ref string) []string {
	t.Helper()
	rows, err := st.Query(t.Context(),
		`SELECT reference FROM obligation
		 WHERE registration_reference = $1 AND state = $2
		 ORDER BY period_start, reference`, ref, filing.ObligationEscalated)
	if err != nil {
		t.Fatalf("list escalated obligations: %v", err)
	}
	defer rows.Close()
	var refs []string
	for rows.Next() {
		var obligation string
		if err := rows.Scan(&obligation); err != nil {
			t.Fatalf("scan escalated obligation: %v", err)
		}
		refs = append(refs, obligation)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("iterate escalated obligations: %v", err)
	}
	return refs
}

func TestF6dTaxTypeFallsBackToObligationReturnType(t *testing.T) {
	t.Parallel()
	h := f6dPrepare(t, "typereg-1")
	f6dMakeFresh(t, h, f6dDay91())
	execAdmin(t, h.base, `UPDATE filing.registration_view SET tax_type = ''
		WHERE registration_reference = 'typereg-1'`)
	if err := h.daily.RunNonFilerCases(t.Context()); err != nil {
		t.Fatalf("RunNonFilerCases: %v", err)
	}
	requests := f6dRequests(t, h.st, "typereg-1")
	if len(requests) != 1 || requests[0].TaxType != "vat" {
		t.Fatalf("request with empty view tax type = %+v, want tax type vat", requests)
	}
}

func TestF6dDatabaseRefusesDuplicateRequestScopeAndObligation(t *testing.T) {
	t.Parallel()
	h := f6dPrepare(t, "typereg-1")
	f6dMakeFresh(t, h, f6dDay91())
	if err := h.daily.RunNonFilerCases(t.Context()); err != nil {
		t.Fatalf("RunNonFilerCases: %v", err)
	}
	requests := f6dRequests(t, h.st, "typereg-1")
	if len(requests) != 1 {
		t.Fatalf("requests = %+v, want one", requests)
	}
	request := requests[0]
	if _, err := h.st.Exec(t.Context(),
		`INSERT INTO non_filer_case_request
		 (reference, registration_reference, taxpayer_reference, tax_type, scope_key,
		  collection_actions_blocked, requested_on)
		 VALUES ('NFR-DUPLICATE', $1, 'taxpayer-1', 'vat', $2, false, '2027-04-21')`,
		request.RegistrationReference, request.ScopeKey); err == nil {
		t.Fatal("duplicate non-filer case request scope accepted, want unique violation")
	}
	covered := f6dCoveredObligations(t, h.st, request.Reference)
	if len(covered) != 1 {
		t.Fatalf("covered obligations = %v, want one", covered)
	}
	if _, err := h.st.Exec(t.Context(),
		`INSERT INTO non_filer_case_request
		 (reference, registration_reference, taxpayer_reference, tax_type, scope_key,
		  collection_actions_blocked, requested_on)
		 VALUES ('NFR-OTHER', $1, 'taxpayer-1', 'vat', 'period:other', false, '2027-04-21')`,
		request.RegistrationReference); err != nil {
		t.Fatalf("insert second request for obligation test: %v", err)
	}
	if _, err := h.st.Exec(t.Context(),
		`INSERT INTO non_filer_case_request_obligation (request, obligation)
		 VALUES ('NFR-OTHER', $1)`, covered[0]); err == nil {
		t.Fatal("duplicate covered obligation accepted, want unique violation")
	}
	if _, err := h.st.Exec(t.Context(),
		`INSERT INTO relief_check_skip (run_window, obligation, reason)
		 VALUES ($1, $2, 'first')`, f6dDay91(), covered[0]); err != nil {
		t.Fatalf("insert first skip: %v", err)
	}
	if _, err := h.st.Exec(t.Context(),
		`INSERT INTO relief_check_skip (run_window, obligation, reason)
		 VALUES ($1, $2, 'second')`, f6dDay91(), covered[0]); err == nil {
		t.Fatal("duplicate relief check skip accepted, want unique violation")
	}
}

func TestF6dCaseStageRollsBackRefusalsAndResumes(t *testing.T) {
	t.Parallel()
	h := f6dPrepare(t, "typereg-1")
	f6dMakeFresh(t, h, f6dDay91())
	escalated := readF6aFirstObligation(t, h.st, "typereg-1")
	execAdmin(t, h.base, `UPDATE filing.obligation SET effective_due_date = '2020-02-30'
		WHERE reference = '`+escalated.Reference+`'`)
	assertF6dRunError(t, h, "due date")
	execAdmin(t, h.base, `UPDATE filing.obligation SET effective_due_date = '2027-01-20'
		WHERE reference = '`+escalated.Reference+`'`)
	f6dAssertRefusalRollback(t, h, "filing.non_filer_case_request",
		`REVOKE INSERT ON filing.non_filer_case_request FROM civiclevy_filing_runtime`,
		`GRANT INSERT ON filing.non_filer_case_request TO civiclevy_filing_runtime`)
	f6dAssertRefusalRollback(t, h, "filing.non_filer_case_request_obligation",
		`REVOKE INSERT ON filing.non_filer_case_request_obligation FROM civiclevy_filing_runtime`,
		`GRANT INSERT ON filing.non_filer_case_request_obligation TO civiclevy_filing_runtime`)
	f6dAssertRefusalRollback(t, h, "filing.outbox",
		`REVOKE INSERT ON filing.outbox FROM civiclevy_filing_runtime`,
		`GRANT INSERT ON filing.outbox TO civiclevy_filing_runtime`)
	f6dAssertRefusalRollback(t, h, "filing.source_checkpoint",
		`REVOKE SELECT ON filing.source_checkpoint FROM civiclevy_filing_runtime`,
		`GRANT SELECT ON filing.source_checkpoint TO civiclevy_filing_runtime`)
	f6dAssertRefusalRollback(t, h, "filing.relief_hold_view",
		`REVOKE SELECT ON filing.relief_hold_view FROM civiclevy_filing_runtime`,
		`GRANT SELECT ON filing.relief_hold_view TO civiclevy_filing_runtime`)
	if err := h.daily.RunNonFilerCases(t.Context()); err != nil {
		t.Fatalf("resume RunNonFilerCases: %v", err)
	}
	if got := f6dRequestCount(t, h.st); got != 1 {
		t.Fatalf("requests after resume = %d, want 1", got)
	}
	if got := f6dEventCount(t, h.st); got != 1 {
		t.Fatalf("events after resume = %d, want 1", got)
	}
	h.clock.Set(f6dDay91().AddDate(0, 0, 1))
	h.pack.Filing.NonFilers.CaseGranularity = "invalid"
	if err := h.daily.RunNonFilerCases(t.Context()); err == nil ||
		!strings.Contains(err.Error(), "case granularity") {
		t.Fatalf("RunNonFilerCases with invalid granularity = %v, want error", err)
	}
	var nilDaily *filing.Daily
	if err := nilDaily.RunNonFilerCases(t.Context()); err == nil {
		t.Fatal("nil Daily RunNonFilerCases succeeded")
	}
}

func f6dAssertRefusalRollback(t *testing.T, h f6dHarness,
	table, revoke, restore string,
) {
	t.Helper()
	execAdmin(t, h.base, revoke)
	assertF6dRunError(t, h, "permission denied")
	execAdmin(t, h.base, restore)
	if got := f6dRequestCount(t, h.st); got != 0 {
		t.Fatalf("%s refusal left %d requests", table, got)
	}
	if got := f6dEventCount(t, h.st); got != 0 {
		t.Fatalf("%s refusal left %d events", table, got)
	}
	if got := f6dSkipCount(t, h.st); got != 0 {
		t.Fatalf("%s refusal left %d skip rows", table, got)
	}
}

func assertF6dRunError(t *testing.T, h f6dHarness, want string) {
	t.Helper()
	err := h.daily.RunNonFilerCases(t.Context())
	if err == nil || !strings.Contains(err.Error(), want) {
		t.Fatalf("RunNonFilerCases = %v, want error containing %q", err, want)
	}
}

func TestF6dCrashMidRunRerunCreatesNoSecondCase(t *testing.T) {
	t.Parallel()
	h := f6dPrepare(t, "typereg-1", "typereg-2")
	f6dMakeFresh(t, h, f6dDay91())
	execAdmin(t, h.base, `CREATE FUNCTION filing.filing_test_fail_case() RETURNS trigger
		LANGUAGE plpgsql AS $$
		BEGIN
			IF NEW.registration_reference = 'typereg-2' THEN
				RAISE EXCEPTION 'injected case failure';
			END IF;
			RETURN NEW;
		END
		$$`)
	execAdmin(t, h.base, `CREATE TRIGGER filing_test_fail_case_trigger
		BEFORE INSERT ON filing.non_filer_case_request FOR EACH ROW
		EXECUTE FUNCTION filing.filing_test_fail_case()`)
	assertF6dRunError(t, h, "injected case failure")
	if got := f6dRequestCount(t, h.st); got != 1 {
		t.Fatalf("requests after mid-run crash = %d, want 1", got)
	}
	execAdmin(t, h.base, `DROP TRIGGER filing_test_fail_case_trigger ON filing.non_filer_case_request`)
	execAdmin(t, h.base, `DROP FUNCTION filing.filing_test_fail_case()`)
	if err := h.daily.RunNonFilerCases(t.Context()); err != nil {
		t.Fatalf("resume RunNonFilerCases after crash: %v", err)
	}
	if got := f6dRequestCount(t, h.st); got != 2 {
		t.Fatalf("requests after resumed run = %d, want 2", got)
	}
	if got := f6dEventCount(t, h.st); got != 2 {
		t.Fatalf("events after resumed run = %d, want 2", got)
	}
	for _, ref := range []string{"typereg-1", "typereg-2"} {
		if got := len(f6dRequests(t, h.st, ref)); got != 1 {
			t.Fatalf("requests for %s after resume = %d, want 1", ref, got)
		}
	}
}
