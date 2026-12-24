package filing_test

import (
	"context"
	"encoding/json"
	"errors"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/clock"
	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/domain"
	"github.com/mtjikuzu/civiclevy/internal/filing"
	"github.com/mtjikuzu/civiclevy/internal/store"
)

const f3iIncomeRegistration = "typereg-income"

func f3iIncomeSnapshot(oldYearEnd, effectiveStart string) filing.Snapshot {
	snap := monthlySnapshot(f3iIncomeRegistration)
	snap.FiscalYearEnd = oldYearEnd
	snap.Facts.TaxType = "income_tax"
	snap.Facts.Frequency = "annual"
	snap.Facts.EffectiveStart = effectiveStart
	return snap
}

func f3iStartView(t *testing.T, reader *fakeSnapshotReader, pack *countrypack.Pack) (*store.Store, *filing.ViewReceiver) {
	t.Helper()
	st, receiver := newF1dReceiver(t, reader, pack)
	event := viewStartEvent(t, "evt-f3i-start", f3iIncomeRegistration)
	payload := validInboxPayload(filing.EventTypeFilingRegistrationStart, map[string]any{
		"registration_reference": f3iIncomeRegistration, "taxpayer_reference": "taxpayer-1",
		"tax_type": "income_tax", "effective_date": "2026-01-01",
	})
	event.Data = inboxPayload(t, payload)
	if err := receiver.Receive(t.Context(), filing.Destination, event); err != nil {
		t.Fatalf("receive start event: %v", err)
	}
	return st, receiver
}

func f3iFactEvent(t *testing.T, id, reg, previous, next string) filing.Event {
	t.Helper()
	raw, err := json.Marshal(map[string]any{
		"schema_id": "TransitionData", "schema_version": 1, "action": "year_end_change",
		"target": "taxpayer-1", "target_kind": "taxpayer", "revision": 2,
		"previous_state": "active", "next_state": "active",
		"changed_fields":         []string{"/profile/financial_year_end"},
		"registration_reference": reg,
		"taxpayer_reference":     "taxpayer-1",
		"previous_year_end":      previous,
		"new_year_end":           next,
		"effective_date":         "2026-12-15",
		"taxpayer_revision":      2,
	})
	if err != nil {
		t.Fatal(err)
	}
	return filing.Event{
		ID: id, Source: "urn:civiclevy:registry",
		Type: filing.EventTypeYearEndChange, Subject: "taxpayer:taxpayer-1",
		Time: inboxInstant, Data: raw,
	}
}

type f3iObligation struct {
	reference, returnType, start, end, opens, state, cancelReason string
	revision                                                      int
}

func f3iReadObligations(t *testing.T, st *store.Store) []f3iObligation {
	t.Helper()
	rows, err := st.Query(t.Context(),
		`SELECT reference, return_type, period_start, period_end, opens_on, state, cancel_reason, revision
		 FROM obligation WHERE registration_reference = $1 ORDER BY period_start`, f3iIncomeRegistration)
	if err != nil {
		t.Fatalf("read obligations: %v", err)
	}
	defer rows.Close()
	var out []f3iObligation
	for rows.Next() {
		var o f3iObligation
		if err := rows.Scan(&o.reference, &o.returnType, &o.start, &o.end, &o.opens,
			&o.state, &o.cancelReason, &o.revision); err != nil {
			t.Fatalf("scan obligation: %v", err)
		}
		out = append(out, o)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("iterate obligations: %v", err)
	}
	return out
}

func f3iAssertInitialYears(t *testing.T, initial []f3iObligation) {
	t.Helper()
	if len(initial) != 2 || initial[0].start != "2026-01-01" || initial[1].start != "2027-01-01" {
		t.Fatalf("initial obligations = %+v, want calendar years 2026 and 2027", initial)
	}
}

func f3iAssertYearEndObligations(t *testing.T, got []f3iObligation, oldReference string) {
	t.Helper()
	if len(got) != 3 {
		t.Fatalf("obligations after year end = %+v, want transitional, cancelled and normal", got)
	}
	transitional, cancelled, normal := got[0], got[1], got[2]
	if transitional.reference != oldReference || transitional.start != "2026-01-01" ||
		transitional.end != "2027-04-01" || transitional.opens != "2027-04-01" ||
		transitional.state != filing.ObligationScheduled || transitional.revision != 2 {
		t.Fatalf("transitional obligation = %+v, want 2026-01-01 to 2027-04-01", transitional)
	}
	if cancelled.start != "2027-01-01" || cancelled.end != "2028-01-01" ||
		cancelled.state != filing.ObligationCancelled || cancelled.cancelReason != "year_end" ||
		cancelled.revision != 2 {
		t.Fatalf("cancelled old obligation = %+v, want 2027 year cancelled for year_end", cancelled)
	}
	if normal.start != "2027-04-01" || normal.end != "2028-04-01" ||
		normal.state != filing.ObligationScheduled || normal.revision != 1 {
		t.Fatalf("normal year after transition = %+v, want 2027-04-01 to 2028-04-01", normal)
	}
}

func f3iAssertYearEndFactsAndHistory(t *testing.T, st *store.Store) {
	t.Helper()
	view := readStoredView(t, st, f3iIncomeRegistration)
	if view.yearEnd != "03-31" || view.revision != 2 {
		t.Fatalf("view after year end = %+v, want 03-31 revision 2", view)
	}
	var yearEndFacts int
	var factValue string
	if err := st.QueryRow(t.Context(),
		`SELECT count(*), COALESCE((SELECT value->>'fiscal_year_end' FROM registration_view_fact
		  WHERE registration_reference = $1 AND kind = 'year_end' ORDER BY id DESC LIMIT 1), '')
		 FROM registration_view_fact WHERE registration_reference = $1 AND kind = 'year_end'`,
		f3iIncomeRegistration).Scan(&yearEndFacts, &factValue); err != nil {
		t.Fatalf("read year end facts: %v", err)
	}
	if yearEndFacts != 2 || factValue != "03-31" {
		t.Fatalf("year end facts = %d value %q, want 2 facts ending in 03-31", yearEndFacts, factValue)
	}
	var history int
	if err := st.QueryRow(t.Context(),
		`SELECT count(*) FROM obligation_history h
		 JOIN obligation o ON o.reference = h.obligation
		 WHERE o.registration_reference = $1 AND h.cause = 'year_end'`, f3iIncomeRegistration).Scan(&history); err != nil {
		t.Fatalf("count year end history: %v", err)
	}
	if history != 2 {
		t.Fatalf("year_end history rows = %d, want 2", history)
	}
}

func f3iAssertReconcileDoesNotOverlap(t *testing.T, st *store.Store, pack *countrypack.Pack) {
	t.Helper()
	before := f3iReadObligations(t, st)
	err := st.WithTx(t.Context(), func(ctx context.Context, tx pgx.Tx) error {
		return filing.ReconcileObligations(ctx, tx, filing.ReconcileInput{
			View: filing.RegistrationView{
				RegistrationReference: f3iIncomeRegistration, TaxpayerReference: "taxpayer-1",
				TaxType: "income_tax", Frequency: "annual", EffectiveStart: "2026-01-01",
				FiscalYearEnd: "03-31", State: "active", ParentState: "active",
				ViewState: filing.ViewReady, Revision: 2,
			},
			Pack: pack, AsOf: "2026-12-15", SourceEvent: "evt-daily-after-year-end",
			Actor: "daily", Now: inboxInstant,
		})
	})
	if err != nil {
		t.Fatalf("reconcile after year end: %v", err)
	}
	if after := f3iReadObligations(t, st); len(after) != len(before) {
		t.Fatalf("daily reconcile after year end created overlapping periods: %+v", after)
	}
}

func TestF3iYearEndChangeDerivesFifteenMonthTransitionalObligation(t *testing.T) {
	t.Parallel()
	pack := f1dReferencePack(t)
	reader := &fakeSnapshotReader{responses: map[string]snapshotResponse{
		f3iIncomeRegistration: {snapshot: f3iIncomeSnapshot("12-31", "2026-01-01")},
	}}
	st, receiver := f3iStartView(t, reader, pack)
	initial := f3iReadObligations(t, st)
	f3iAssertInitialYears(t, initial)
	event := f3iFactEvent(t, "evt-f3i-yearend", f3iIncomeRegistration, "12-31", "03-31")
	for attempt := range 2 {
		if err := receiver.Receive(t.Context(), filing.Destination, event); err != nil {
			t.Fatalf("receive year end attempt %d: %v", attempt, err)
		}
	}
	f3iAssertYearEndObligations(t, f3iReadObligations(t, st), initial[0].reference)
	f3iAssertYearEndFactsAndHistory(t, st)
	f3iAssertReconcileDoesNotOverlap(t, st, pack)
}

func TestF3iYearEndChangeCreatesMissingTransitionalObligation(t *testing.T) {
	t.Parallel()
	pack := f1dReferencePack(t)
	reader := &fakeSnapshotReader{responses: map[string]snapshotResponse{}}
	st, receiver := newF1dReceiver(t, reader, pack)
	insertComparisonView(t, st, comparisonView(f3iIncomeRegistration, "income_tax", "annual", "2026-01-01"))
	if err := receiver.Receive(t.Context(), filing.Destination,
		f3iFactEvent(t, "evt-f3i-missing-row", f3iIncomeRegistration, "12-31", "03-31")); err != nil {
		t.Fatalf("receive year end without old obligations: %v", err)
	}
	got := f3iReadObligations(t, st)
	if len(got) != 2 || got[0].start != "2026-01-01" || got[0].end != "2027-04-01" ||
		got[0].state != filing.ObligationScheduled || got[1].start != "2027-04-01" ||
		got[1].end != "2028-04-01" || got[1].state != filing.ObligationScheduled {
		t.Fatalf("obligations created from year end without old rows = %+v", got)
	}
	var cause string
	if err := st.QueryRow(t.Context(),
		`SELECT cause FROM obligation_history WHERE obligation = $1 ORDER BY sequence LIMIT 1`,
		got[0].reference).Scan(&cause); err != nil {
		t.Fatalf("read transitional history cause: %v", err)
	}
	if cause != "year_end" {
		t.Fatalf("transitional history cause = %q, want year_end", cause)
	}
}

func TestF3iYearEndChangeKeepsFiledYearAndRebuildsAfterIt(t *testing.T) {
	t.Parallel()
	pack := f1dReferencePack(t)
	reader := &fakeSnapshotReader{responses: map[string]snapshotResponse{
		f3iIncomeRegistration: {snapshot: f3iIncomeSnapshot("12-31", "2026-01-01")},
	}}
	st, receiver := f3iStartView(t, reader, pack)
	initial := f3iReadObligations(t, st)
	if _, err := st.Exec(t.Context(),
		`UPDATE obligation SET state = 'filed', filed_return = 'return-filed' WHERE reference = $1`,
		initial[0].reference); err != nil {
		t.Fatalf("mark 2026 filed: %v", err)
	}
	beforeFiled := f3iReadObligations(t, st)[0]
	insertComparisonView(t, st, comparisonView("typereg-vat-sibling", "vat", "monthly", "2026-01-01"))
	if err := receiver.Receive(t.Context(), filing.Destination,
		f3iFactEvent(t, "evt-f3i-filed", "", "12-31", "03-31")); err != nil {
		t.Fatalf("receive year end after filing: %v", err)
	}
	got := f3iReadObligations(t, st)
	if len(got) != 3 {
		t.Fatalf("obligations with a filed year = %+v, want filed, transitional and normal", got)
	}
	if got[0] != beforeFiled {
		t.Fatalf("filed obligation changed: before=%+v after=%+v", beforeFiled, got[0])
	}
	if got[1].start != "2027-01-01" || got[1].end != "2027-04-01" ||
		got[1].state != filing.ObligationScheduled || got[1].revision != 2 {
		t.Fatalf("transitional after filed year = %+v, want 2027-01-01 to 2027-04-01", got[1])
	}
	if got[2].start != "2027-04-01" || got[2].end != "2028-04-01" {
		t.Fatalf("normal year after filed transition = %+v, want 2027-04-01 to 2028-04-01", got[2])
	}
}

func TestF3iYearEndChangeRefusesPeriodOverPackCapAndMarksViewStale(t *testing.T) {
	t.Parallel()
	pack := f1dReferencePack(t)
	reader := &fakeSnapshotReader{responses: map[string]snapshotResponse{
		f3iIncomeRegistration: {snapshot: f3iIncomeSnapshot("02-28", "2026-03-01")},
	}}
	st, receiver := f3iStartView(t, reader, pack)
	beforeObligations := f3iReadObligations(t, st)
	if len(beforeObligations) != 2 {
		t.Fatalf("initial obligations = %+v, want 2", beforeObligations)
	}
	beforeHistory := readObligationFootprint(t, st)
	err := receiver.Receive(t.Context(), filing.Destination,
		f3iFactEvent(t, "evt-f3i-too-long", f3iIncomeRegistration, "02-28", "10-31"))
	if !errors.Is(err, filing.ErrYearEndPeriodTooLong) {
		t.Fatalf("receive 20-month year end error = %v, want %v", err, filing.ErrYearEndPeriodTooLong)
	}
	view := readStoredView(t, st, f3iIncomeRegistration)
	if view.viewState != filing.ViewStale {
		t.Fatalf("view state after refusal = %q, want stale", view.viewState)
	}
	afterObligations := f3iReadObligations(t, st)
	if len(afterObligations) != len(beforeObligations) {
		t.Fatalf("obligations after refused year end = %+v, want unchanged", afterObligations)
	}
	for i := range beforeObligations {
		if afterObligations[i] != beforeObligations[i] {
			t.Fatalf("obligation %d changed on refusal: before=%+v after=%+v", i, beforeObligations[i], afterObligations[i])
		}
	}
	if got := readObligationFootprint(t, st); got != beforeHistory {
		t.Fatalf("refused year end changed history/events: before=%s after=%s", beforeHistory, got)
	}
	var inboxCount, facts int
	if err := st.QueryRow(t.Context(),
		`SELECT (SELECT count(*) FROM inbox_event), (SELECT count(*) FROM registration_view_fact
		 WHERE registration_reference = $1 AND kind = 'year_end')`, f3iIncomeRegistration).Scan(&inboxCount, &facts); err != nil {
		t.Fatalf("count refusal state: %v", err)
	}
	if inboxCount != 1 || facts != 1 {
		t.Fatalf("after refusal inbox=%d year_end facts=%d, want 1 and 1", inboxCount, facts)
	}
}

func TestF3iStubInstructionComparisonAgreesWithDerivedTransition(t *testing.T) {
	t.Parallel()
	pack := f1dReferencePack(t)
	reader := &fakeSnapshotReader{responses: map[string]snapshotResponse{
		f3iIncomeRegistration: {snapshot: f3iIncomeSnapshot("12-31", "2026-01-01")},
	}}
	st, _ := f3iStartView(t, reader, pack)
	receiver := filing.NewInstructionReceiver(st, clock.NewFixedClock(inboxInstant), pack)
	payload, err := json.Marshal(map[string]any{
		"schema_id": "StubPeriod", "schema_version": 1, "reference": "stub-f3i",
		"event_id": "evt-f3i-yearend", "amendment": "app-f3i", "taxpayer": "taxpayer-1",
		"previous_year_end": "12-31", "new_year_end": "03-31",
		"effective_date": "2026-12-15", "taxpayer_revision": 2,
		"instruction": "stub_period", "created_at": "2026-12-15T12:00:00Z",
		"transitional_period": map[string]any{
			"start": "2026-01-01", "end": "2027-03-31", "months": 15,
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	event := filing.Event{
		ID: "stub-f3i", Source: "urn:civiclevy:registry",
		Type: filing.EventTypeStubPeriod, Subject: "taxpayer:taxpayer-1",
		Time: inboxInstant, Data: payload,
	}
	if err := receiver.Receive(t.Context(), filing.Destination, event); err != nil {
		t.Fatalf("receive stub instruction: %v", err)
	}
	comparisons := readStoredComparisons(t, st)
	var stub *storedComparison
	for i := range comparisons {
		if comparisons[i].kind == filing.InstructionStub {
			stub = &comparisons[i]
		}
	}
	if stub == nil || stub.result != filing.ComparisonAgree ||
		len(stub.instruction) != 1 || len(stub.derived) != 1 ||
		stub.instruction[0].Start != "2026-01-01" || stub.instruction[0].End != "2027-04-01" ||
		stub.derived[0] != stub.instruction[0] {
		t.Fatalf("stub comparison = %+v, want agree 2026-01-01 to 2027-04-01", comparisons)
	}
}

func TestF3iYearEndChangeRejectsMalformedFact(t *testing.T) {
	t.Parallel()
	pack := f1dReferencePack(t)
	reader := &fakeSnapshotReader{responses: map[string]snapshotResponse{
		f3iIncomeRegistration: {snapshot: f3iIncomeSnapshot("12-31", "2026-01-01")},
	}}
	st, receiver := f3iStartView(t, reader, pack)
	valid := map[string]any{
		"schema_id": "TransitionData", "schema_version": 1, "action": "year_end_change",
		"target": "taxpayer-1", "target_kind": "taxpayer", "revision": 2,
		"previous_state": "active", "next_state": "active",
		"changed_fields":         []string{"/profile/financial_year_end"},
		"registration_reference": f3iIncomeRegistration,
		"taxpayer_reference":     "taxpayer-1",
		"previous_year_end":      "12-31",
		"new_year_end":           "03-31",
		"effective_date":         "2026-12-15",
		"taxpayer_revision":      2,
	}
	cases := []struct {
		name   string
		mutate func(map[string]any)
	}{
		{name: "missing taxpayer reference", mutate: func(m map[string]any) { m["taxpayer_reference"] = "" }},
		{name: "invalid year end", mutate: func(m map[string]any) { m["new_year_end"] = "" }},
		{name: "invalid effective date", mutate: func(m map[string]any) { m["effective_date"] = "2026-02-30" }},
		{name: "negative taxpayer revision", mutate: func(m map[string]any) { m["taxpayer_revision"] = -1 }},
	}
	for i, tc := range cases {
		payload := map[string]any{}
		for key, value := range valid {
			payload[key] = value
		}
		tc.mutate(payload)
		raw, err := json.Marshal(payload)
		if err != nil {
			t.Fatal(err)
		}
		event := filing.Event{
			ID: "evt-f3i-bad-" + tc.name, Source: "urn:civiclevy:registry",
			Type: filing.EventTypeYearEndChange, Subject: "taxpayer:taxpayer-1",
			Time: inboxInstant, Data: raw,
		}
		if err := receiver.Receive(t.Context(), filing.Destination, event); !errors.Is(err, domain.ErrMalformedPayload) {
			t.Fatalf("case %d %s error = %v, want malformed-payload", i, tc.name, err)
		}
	}
	if got := readStoredView(t, st, f3iIncomeRegistration).viewState; got != filing.ViewReady {
		t.Fatalf("malformed year end view state = %q, want ready", got)
	}
	unknown := f3iFactEvent(t, "evt-f3i-unknown-view", "typereg-missing", "12-31", "03-31")
	if err := receiver.Receive(t.Context(), filing.Destination, unknown); err != nil {
		t.Fatalf("year end for unknown view = %v, want acknowledged without change", err)
	}
	if got := readStoredView(t, st, f3iIncomeRegistration).viewState; got != filing.ViewReady {
		t.Fatalf("year end for unknown view changed income view to %q", got)
	}
}
