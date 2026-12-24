package filing_test

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"
	"time"

	"github.com/mtjikuzu/civiclevy/internal/auth"
	"github.com/mtjikuzu/civiclevy/internal/clock"
	"github.com/mtjikuzu/civiclevy/internal/domain"
	"github.com/mtjikuzu/civiclevy/internal/filing"
	"github.com/mtjikuzu/civiclevy/internal/store"
)

type storedComparison struct {
	kind, reference, registration, result string
	instruction, derived                  []filing.ComparisonPeriod
}

func readStoredComparisons(t *testing.T, st *store.Store) []storedComparison {
	t.Helper()
	rows, err := st.Query(t.Context(),
		`SELECT instruction_kind, instruction_reference, registration_reference,
		        instruction_periods, derived_periods, result
		 FROM derivation_comparison
		 ORDER BY instruction_kind, instruction_reference`)
	if err != nil {
		t.Fatalf("query derivation comparisons: %v", err)
	}
	defer rows.Close()
	out := make([]storedComparison, 0)
	for rows.Next() {
		var row storedComparison
		var instructionJSON, derivedJSON []byte
		if err := rows.Scan(&row.kind, &row.reference, &row.registration,
			&instructionJSON, &derivedJSON, &row.result); err != nil {
			t.Fatalf("scan derivation comparison: %v", err)
		}
		if err := json.Unmarshal(instructionJSON, &row.instruction); err != nil {
			t.Fatalf("decode instruction periods: %v", err)
		}
		if err := json.Unmarshal(derivedJSON, &row.derived); err != nil {
			t.Fatalf("decode derived periods: %v", err)
		}
		out = append(out, row)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("iterate derivation comparisons: %v", err)
	}
	return out
}

func comparisonCount(t *testing.T, st *store.Store) int {
	t.Helper()
	var count int
	if err := st.QueryRow(t.Context(), `SELECT count(*) FROM derivation_comparison`).Scan(&count); err != nil {
		t.Fatalf("count derivation comparisons: %v", err)
	}
	return count
}

func assertAuthoritiesStartOnInstruction(t *testing.T, st *store.Store) {
	t.Helper()
	rows, err := st.Query(t.Context(),
		`SELECT instruction_kind, authority FROM derivation_authority ORDER BY instruction_kind`)
	if err != nil {
		t.Fatalf("query derivation authority: %v", err)
	}
	defer rows.Close()
	var kinds []string
	for rows.Next() {
		var kind, authority string
		if err := rows.Scan(&kind, &authority); err != nil {
			t.Fatalf("scan derivation authority: %v", err)
		}
		if authority != filing.AuthorityInstruction {
			t.Fatalf("authority for %s = %q, want instruction", kind, authority)
		}
		kinds = append(kinds, kind)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("iterate derivation authority: %v", err)
	}
	want := slices.Clone(filing.InstructionKinds)
	slices.Sort(want)
	if !slices.Equal(kinds, want) {
		t.Fatalf("authority kinds = %v, want %v", kinds, want)
	}
}

func TestF3aStartInstructionAndFactsRecordAgreement(t *testing.T) {
	t.Parallel()
	pack := f1dReferencePack(t)
	reader := &fakeSnapshotReader{responses: map[string]snapshotResponse{
		"typereg-1": {snapshot: monthlySnapshot("typereg-1")},
	}}
	st, receiver := newF1dReceiver(t, reader, pack)
	start := viewStartEvent(t, "evt-f3a-agree", "typereg-1")
	if err := receiver.Receive(t.Context(), filing.Destination, start); err != nil {
		t.Fatalf("receive start instruction: %v", err)
	}
	comparisons := readStoredComparisons(t, st)
	if len(comparisons) != 1 {
		t.Fatalf("comparisons = %+v, want exactly 1", comparisons)
	}
	got := comparisons[0]
	if got.kind != filing.InstructionStart || got.reference != "evt-f3a-agree" ||
		got.registration != "typereg-1" || got.result != filing.ComparisonAgree {
		t.Fatalf("comparison = %+v, want start agree", got)
	}
	if len(got.instruction) != 12 || !slices.Equal(got.instruction, got.derived) {
		t.Fatalf("instruction periods = %+v, derived = %+v; want 12 equal periods", got.instruction, got.derived)
	}
	first := got.derived[0]
	if first.Start != "2026-12-15" || first.End != "2027-01-01" {
		t.Fatalf("first derived period = %+v, want 2026-12-15 to 2027-01-01", first)
	}
	assertAuthoritiesStartOnInstruction(t, st)
	if err := receiver.Receive(t.Context(), filing.Destination, start); err != nil {
		t.Fatalf("redeliver start instruction: %v", err)
	}
	if count := comparisonCount(t, st); count != 1 {
		t.Fatalf("comparisons after redelivery = %d, want 1", count)
	}
}

func TestF3aInstructionPeriodOneDayApartRecordsDifferAndListsBoth(t *testing.T) {
	t.Parallel()
	pack := f1dReferencePack(t)
	reader := &fakeSnapshotReader{responses: map[string]snapshotResponse{
		"typereg-1": {snapshot: monthlySnapshot("typereg-1")},
	}}
	st, receiver := newF1dReceiver(t, reader, pack)
	start := viewStartEvent(t, "evt-f3a-differ", "typereg-1")
	payload := validInboxPayload(filing.EventTypeFilingRegistrationStart, map[string]any{
		"registration_reference": "typereg-1",
		"taxpayer_reference":     "taxpayer-1",
		"tax_type":               "vat",
		"effective_date":         "2026-12-16",
	})
	start.Data = inboxPayload(t, payload)
	if err := receiver.Receive(t.Context(), filing.Destination, start); err != nil {
		t.Fatalf("receive differing start instruction: %v", err)
	}
	comparisons := readStoredComparisons(t, st)
	if len(comparisons) != 1 || comparisons[0].result != filing.ComparisonDiffer {
		t.Fatalf("comparisons = %+v, want one differ row", comparisons)
	}
	got := comparisons[0]
	if len(got.instruction) == 0 || len(got.derived) == 0 ||
		got.instruction[0].Start != "2026-12-16" || got.derived[0].Start != "2026-12-15" {
		t.Fatalf("differ comparison periods = instruction %+v derived %+v, want both listed",
			got.instruction, got.derived)
	}
}

func TestF3aUnknownInstructionKindRefusedAsUnknownVersionWithoutRecord(t *testing.T) {
	t.Parallel()
	pack := f1dReferencePack(t)
	st := openFilingTestStore(t)
	receiver := filing.NewInstructionReceiver(st, clock.NewFixedClock(inboxInstant), pack)
	cases := []struct {
		name  string
		event filing.Event
	}{
		{
			name: "unknown instruction kind",
			event: filing.Event{
				ID: "evt-future-kind", Source: "urn:civiclevy:registry",
				Type: "io.civiclevy.registry.future_instruction", Subject: "typereg-1",
				Time: inboxInstant,
				Data: json.RawMessage(`{"schema_id":"FutureInstruction","schema_version":1,"instruction":"reindex"}`),
			},
		},
		{
			name: "unknown instruction version",
			event: filing.Event{
				ID: "evt-future-version", Source: "urn:civiclevy:registry",
				Type: filing.EventTypePause, Subject: "typereg-1", Time: inboxInstant,
				Data: json.RawMessage(`{"schema_id":"Pause","schema_version":99,"instruction":"pause","reference":"pause-99"}`),
			},
		},
	}
	for _, tc := range cases {
		err := receiver.Receive(t.Context(), filing.Destination, tc.event)
		if !errors.Is(err, domain.ErrUnknownVersion) {
			t.Fatalf("%s: Receive error = %v, want unknown-version", tc.name, err)
		}
		if count := comparisonCount(t, st); count != 0 {
			t.Fatalf("%s: comparisons recorded = %d, want 0", tc.name, count)
		}
		assertAuthoritiesStartOnInstruction(t, st)
	}
}

func TestF3aSubscribesToAllInstructionKinds(t *testing.T) {
	t.Parallel()
	pack := f1dReferencePack(t)
	cases := []struct {
		name      string
		view      filing.RegistrationView
		factState string
		factDay   string
		event     filing.Event
		wantKinds []string
	}{
		{
			name: "pause", view: comparisonView("typereg-pause", "vat", "monthly", "2026-12-15"),
			event: instructionEvent("pause-1", filing.EventTypePause, map[string]any{
				"schema_id": "Pause", "schema_version": 1, "reference": "pause-1",
				"case_reference": "case-1", "registration": "typereg-pause",
				"taxpayer": "taxpayer-1", "tax_type": "vat", "instruction": "pause",
				"created_at": "2027-01-15T12:00:00Z",
			}),
			wantKinds: []string{filing.InstructionPause},
		},
		{
			name: "resume", view: comparisonView("typereg-resume", "vat", "monthly", "2026-12-15"),
			factState: "active", factDay: "2026-12-15",
			event: instructionEvent("resume-1", filing.EventTypeFilingResumption, map[string]any{
				"schema_id": "TransitionData", "schema_version": 1, "action": "filing_resumption",
				"registration_reference": "typereg-resume", "tax_type": "vat",
				"effective_date": "2026-12-15",
			}),
			wantKinds: []string{filing.InstructionResume},
		},
		{
			name: "truncate", view: comparisonView("typereg-trunc", "vat", "monthly", "2026-12-15"),
			event: instructionEvent("truncate-1", filing.EventTypeTruncate, map[string]any{
				"schema_id": "FinalPeriod", "schema_version": 1, "reference": "truncate-1",
				"case_reference": "case-1", "taxpayer": "taxpayer-1",
				"effective_date": "2027-01-15", "due_interval_days": 30,
				"instruction": "truncate", "created_at": "2027-01-15T12:00:00Z",
				"targets": []any{map[string]any{
					"registration": "typereg-trunc", "tax_type": "vat", "frequency": "monthly",
					"obligation": "vat-2027-01", "final_period_start": "2027-01-01",
					"original_period_end": "2027-01-31", "final_period_end": "2027-01-15",
					"due_date": "2027-02-14", "cancelled_from": "2027-02-01", "missing_returns": nil,
				}},
			}),
			wantKinds: []string{filing.InstructionTruncate},
		},
		{
			name: "restore", view: comparisonView("typereg-restore", "vat", "monthly", "2026-12-15"),
			event: instructionEvent("restore-1", filing.EventTypeRestore, map[string]any{
				"schema_id": "Restore", "schema_version": 1, "reference": "restore-1",
				"case_reference": "case-1", "taxpayer": "taxpayer-1", "effective_date": "2027-02-01",
				"instruction": "restore", "created_at": "2027-01-20T12:00:00Z",
				"targets": []any{map[string]any{
					"registration": "typereg-restore", "tax_type": "vat", "frequency": "monthly",
					"obligation": "vat-2027-01", "period_start": "2027-01-01", "period_end": "2027-01-31",
				}},
			}),
			wantKinds: []string{filing.InstructionRestore},
		},
		{
			name: "year end and stub", view: comparisonView("typereg-income", "income_tax", "annual", "2026-01-01"),
			event: instructionEvent("evt-year-end-1", filing.EventTypeYearEndChange, map[string]any{
				"schema_id": "TransitionData", "schema_version": 1, "action": "year_end_change",
				"taxpayer_reference": "taxpayer-1", "previous_year_end": "12-31",
				"new_year_end": "06-30",
				"transitional_period": map[string]any{
					"start": "2027-01-01", "end": "2027-06-30", "months": 6,
				},
			}),
			wantKinds: []string{filing.InstructionStub, filing.InstructionYearEnd},
		},
		{
			name: "stub instruction", view: comparisonView("typereg-income", "income_tax", "annual", "2026-01-01"),
			event: instructionEvent("stub-1", filing.EventTypeStubPeriod, map[string]any{
				"schema_id": "StubPeriod", "schema_version": 1, "reference": "stub-1",
				"event_id": "evt-year-end-1", "amendment": "app-1", "taxpayer": "taxpayer-1",
				"previous_year_end": "12-31", "new_year_end": "06-30", "taxpayer_revision": 2,
				"instruction": "stub_period", "created_at": "2026-12-15T12:00:00Z",
				"transitional_period": map[string]any{
					"start": "2027-01-01", "end": "2027-06-30", "months": 6,
				},
			}),
			wantKinds: []string{filing.InstructionStub},
		},
	}
	st := openFilingTestStore(t)
	receiver := filing.NewInstructionReceiver(st, clock.NewFixedClock(inboxInstant), pack)
	for _, tc := range cases {
		insertComparisonView(t, st, tc.view)
		if tc.factState != "" {
			insertStateFact(t, st, tc.view.RegistrationReference, tc.factState, tc.factDay)
		}
		if err := receiver.Receive(t.Context(), filing.Destination, tc.event); err != nil {
			t.Fatalf("%s: Receive: %v", tc.name, err)
		}
		comparisons := readStoredComparisons(t, st)
		var kinds []string
		for _, comparison := range comparisons {
			if comparison.reference != tc.event.ID {
				continue
			}
			kinds = append(kinds, comparison.kind)
			if comparison.result != filing.ComparisonAgree {
				t.Fatalf("%s: %s comparison = %+v, want agree", tc.name, comparison.kind, comparison)
			}
		}
		slices.Sort(kinds)
		if !slices.Equal(kinds, tc.wantKinds) {
			t.Fatalf("%s: comparison kinds = %v, want %v", tc.name, kinds, tc.wantKinds)
		}
	}
}

func TestF3aInstructionReceiverAcceptsStartAndRefusesMalformed(t *testing.T) {
	t.Parallel()
	pack := f1dReferencePack(t)
	st := openFilingTestStore(t)
	insertComparisonView(t, st, comparisonView("typereg-1", "vat", "monthly", "2026-12-15"))
	if _, err := st.Exec(t.Context(),
		`INSERT INTO registration_view_fact
		 (registration_reference, kind, effective_from, value, recorded_at, source_event)
		 VALUES ('typereg-1', 'state', '2026-12-15',
		         '{"parent_state":"active","state":"active"}'::jsonb, $1, 'evt-start-direct')`,
		inboxInstant); err != nil {
		t.Fatalf("insert state fact: %v", err)
	}
	receiver := filing.NewInstructionReceiver(st, clock.NewFixedClock(inboxInstant), pack)
	start := instructionEvent("evt-start-direct", filing.EventTypeFilingRegistrationStart, map[string]any{
		"schema_id": "TransitionData", "schema_version": 1, "action": "filing_registration_start",
		"registration_reference": "typereg-1", "taxpayer_reference": "taxpayer-1",
		"tax_type": "vat", "effective_date": "2026-12-15", "filing_cadence": "monthly",
	})
	if err := receiver.Receive(t.Context(), filing.Destination, start); err != nil {
		t.Fatalf("Receive start instruction: %v", err)
	}
	comparisons := readStoredComparisons(t, st)
	if len(comparisons) != 1 || comparisons[0].result != filing.ComparisonAgree ||
		comparisons[0].kind != filing.InstructionStart || comparisons[0].reference != "evt-start-direct" {
		t.Fatalf("start comparisons = %+v, want one agree row", comparisons)
	}
	malformedPause := instructionEvent("pause-malformed", filing.EventTypePause, map[string]any{
		"schema_id": "Pause", "schema_version": 1, "instruction": "pause",
	})
	if err := receiver.Receive(t.Context(), filing.Destination, malformedPause); !errors.Is(err, domain.ErrMalformedPayload) {
		t.Fatalf("malformed pause error = %v, want malformed-payload", err)
	}
	badSchema := instructionEvent("pause-bad-schema", filing.EventTypePause, map[string]any{
		"schema_id": "StubPeriod", "schema_version": 1, "instruction": "pause",
	})
	if err := receiver.Receive(t.Context(), filing.Destination, badSchema); !errors.Is(err, domain.ErrUnknownVersion) {
		t.Fatalf("bad schema error = %v, want unknown-version", err)
	}
	if count := comparisonCount(t, st); count != 1 {
		t.Fatalf("comparisons after refusals = %d, want 1", count)
	}
	if err := receiver.Receive(t.Context(), "elsewhere", start); err == nil {
		t.Fatal("Receive for another destination = nil, want error")
	}
	if err := filing.NewInstructionReceiver(nil, nil, pack).Receive(t.Context(), "", start); err == nil {
		t.Fatal("Receive with nil store = nil, want error")
	}
}

func TestF3aInstructionValidationAndEdgeCases(t *testing.T) {
	t.Parallel()
	pack := f1dReferencePack(t)
	st := openFilingTestStore(t)
	receiver := filing.NewInstructionReceiver(st, clock.NewFixedClock(inboxInstant), pack)
	invalid := []struct {
		name  string
		event filing.Event
		want  error
	}{
		{name: "empty payload", event: filing.Event{ID: "bad-1", Type: filing.EventTypePause}, want: domain.ErrMalformedPayload},
		{name: "invalid JSON", event: filing.Event{ID: "bad-2", Type: filing.EventTypePause,
			Data: json.RawMessage(`{`)}, want: domain.ErrMalformedPayload},
		{name: "partial version marker", event: instructionEvent("bad-3", filing.EventTypePause,
			map[string]any{"schema_version": 1}), want: domain.ErrMalformedPayload},
		{name: "partial schema marker", event: instructionEvent("bad-4", filing.EventTypePause,
			map[string]any{"schema_id": "Pause"}), want: domain.ErrMalformedPayload},
		{name: "unknown schema for kind", event: instructionEvent("bad-5", filing.EventTypePause,
			map[string]any{"schema_id": "Unknown", "schema_version": 1, "instruction": "pause"}),
			want: domain.ErrUnknownVersion},
		{name: "start missing fields", event: instructionEvent("bad-6", filing.EventTypeFilingRegistrationStart,
			map[string]any{"schema_id": "TransitionData", "schema_version": 1, "action": "filing_registration_start"}),
			want: domain.ErrMalformedPayload},
		{name: "start invalid date", event: instructionEvent("bad-7", filing.EventTypeFilingRegistrationStart,
			map[string]any{"schema_id": "TransitionData", "schema_version": 1, "action": "filing_registration_start",
				"registration_reference": "typereg-1", "tax_type": "vat", "effective_date": "not-a-day"}),
			want: domain.ErrMalformedPayload},
		{name: "pause missing fields", event: instructionEvent("bad-8", filing.EventTypePause,
			map[string]any{"schema_id": "Pause", "schema_version": 1, "instruction": "pause"}),
			want: domain.ErrMalformedPayload},
		{name: "pause invalid date", event: instructionEvent("bad-9", filing.EventTypePause,
			map[string]any{"schema_id": "Pause", "schema_version": 1, "instruction": "pause",
				"reference": "r", "case_reference": "c", "registration": "g", "taxpayer": "t",
				"tax_type": "vat", "effective_date": "bad", "created_at": "2027-01-01T00:00:00Z"}),
			want: domain.ErrMalformedPayload},
		{name: "resume missing fields", event: instructionEvent("bad-10", filing.EventTypeFilingResumption,
			map[string]any{"schema_id": "TransitionData", "schema_version": 1, "action": "filing_resumption"}),
			want: domain.ErrMalformedPayload},
		{name: "truncate missing targets", event: instructionEvent("bad-11", filing.EventTypeTruncate,
			map[string]any{"schema_id": "FinalPeriod", "schema_version": 1, "instruction": "truncate",
				"reference": "r", "case_reference": "c", "taxpayer": "t", "effective_date": "2027-01-15",
				"created_at": "2027-01-15T00:00:00Z"}),
			want: domain.ErrMalformedPayload},
		{name: "truncate invalid target", event: instructionEvent("bad-12", filing.EventTypeTruncate,
			map[string]any{"schema_id": "FinalPeriod", "schema_version": 1, "instruction": "truncate",
				"reference": "r", "case_reference": "c", "taxpayer": "t", "effective_date": "2027-01-15",
				"created_at": "2027-01-15T00:00:00Z", "targets": []any{map[string]any{
					"registration": "typereg-1", "tax_type": "vat", "final_period_start": "2027-01-01",
					"final_period_end": "2027-01-15", "due_date": "bad"}}}),
			want: domain.ErrMalformedPayload},
		{name: "truncate invalid original end", event: instructionEvent("bad-13", filing.EventTypeTruncate,
			map[string]any{"schema_id": "FinalPeriod", "schema_version": 1, "instruction": "truncate",
				"reference": "r", "case_reference": "c", "taxpayer": "t", "effective_date": "2027-01-15",
				"created_at": "2027-01-15T00:00:00Z", "targets": []any{map[string]any{
					"registration": "typereg-1", "tax_type": "vat", "final_period_start": "2027-01-01",
					"final_period_end": "2027-01-15", "due_date": "2027-02-14",
					"original_period_end": "bad"}}}),
			want: domain.ErrMalformedPayload},
		{name: "restore missing targets", event: instructionEvent("bad-14", filing.EventTypeRestore,
			map[string]any{"schema_id": "Restore", "schema_version": 1, "instruction": "restore",
				"reference": "r", "case_reference": "c", "taxpayer": "t", "effective_date": "2027-01-15",
				"created_at": "2027-01-15T00:00:00Z"}),
			want: domain.ErrMalformedPayload},
		{name: "restore invalid target", event: instructionEvent("bad-15", filing.EventTypeRestore,
			map[string]any{"schema_id": "Restore", "schema_version": 1, "instruction": "restore",
				"reference": "r", "case_reference": "c", "taxpayer": "t", "effective_date": "2027-01-15",
				"created_at": "2027-01-15T00:00:00Z", "targets": []any{map[string]any{
					"registration": "typereg-1", "tax_type": "vat", "period_start": "2027-01-01", "period_end": "bad"}}}),
			want: domain.ErrMalformedPayload},
		{name: "stub missing fields", event: instructionEvent("bad-16", filing.EventTypeStubPeriod,
			map[string]any{"schema_id": "StubPeriod", "schema_version": 1, "instruction": "stub_period"}),
			want: domain.ErrMalformedPayload},
		{name: "stub invalid period", event: instructionEvent("bad-17", filing.EventTypeStubPeriod,
			map[string]any{"schema_id": "StubPeriod", "schema_version": 1, "instruction": "stub_period",
				"reference": "r", "event_id": "e", "amendment": "a", "taxpayer": "t",
				"previous_year_end": "12-31", "new_year_end": "06-30", "taxpayer_revision": 2,
				"created_at": "2026-12-15T00:00:00Z", "transitional_period": map[string]any{"start": "bad", "end": "bad"}}),
			want: domain.ErrMalformedPayload},
		{name: "year end missing fields", event: instructionEvent("bad-18", filing.EventTypeYearEndChange,
			map[string]any{"schema_id": "TransitionData", "schema_version": 1, "action": "year_end_change"}),
			want: domain.ErrMalformedPayload},
		{name: "year end invalid payload", event: instructionEvent("bad-19", filing.EventTypeYearEndChange,
			map[string]any{"schema_id": "TransitionData", "schema_version": 1, "action": "year_end_change",
				"taxpayer_reference": "t", "previous_year_end": "12-31", "new_year_end": "06-30",
				"payload": "not-an-object"}),
			want: domain.ErrMalformedPayload},
		{name: "year end invalid period", event: instructionEvent("bad-20", filing.EventTypeYearEndChange,
			map[string]any{"schema_id": "TransitionData", "schema_version": 1, "action": "year_end_change",
				"taxpayer_reference": "t", "previous_year_end": "12-31", "new_year_end": "06-30",
				"transitional_period": map[string]any{"start": "bad", "end": "bad"}}),
			want: domain.ErrMalformedPayload},
		{name: "unknown event type", event: filing.Event{
			ID: "bad-21", Type: "other.type", Data: json.RawMessage(`{"schema_id":"TransitionData","schema_version":1}`),
		}, want: domain.ErrUnknownVersion},
	}
	for _, tc := range invalid {
		err := receiver.Receive(t.Context(), filing.Destination, tc.event)
		if !errors.Is(err, tc.want) {
			t.Fatalf("%s: error = %v, want %v", tc.name, err, tc.want)
		}
	}
	if count := comparisonCount(t, st); count != 0 {
		t.Fatalf("comparisons after invalid instructions = %d, want 0", count)
	}

	edgeCases := []struct {
		name     string
		event    filing.Event
		wantKind string
		want     string
	}{
		{name: "start without view", event: instructionEvent("edge-start", filing.EventTypeFilingRegistrationStart,
			map[string]any{"schema_id": "TransitionData", "schema_version": 1, "action": "filing_registration_start",
				"registration_reference": "typereg-noview", "taxpayer_reference": "taxpayer-1",
				"tax_type": "vat", "effective_date": "2026-12-15", "filing_cadence": "monthly"}),
			wantKind: filing.InstructionStart, want: filing.ComparisonDiffer},
		{name: "pause without view", event: instructionEvent("edge-pause", filing.EventTypePause,
			map[string]any{"schema_id": "Pause", "schema_version": 1, "instruction": "pause",
				"reference": "edge-pause", "case_reference": "c", "registration": "typereg-pause-noview",
				"taxpayer": "t", "tax_type": "vat", "created_at": "2027-01-15T12:00:00Z"}),
			wantKind: filing.InstructionPause, want: filing.ComparisonAgree},
		{name: "resume without view", event: instructionEvent("edge-resume", filing.EventTypeFilingResumption,
			map[string]any{"schema_id": "TransitionData", "schema_version": 1, "action": "filing_resumption",
				"registration_reference": "typereg-resume-noview", "tax_type": "vat", "effective_date": "2026-12-15"}),
			wantKind: filing.InstructionResume, want: filing.ComparisonAgree},
		{name: "truncate without view and targets", event: instructionEvent("edge-truncate", filing.EventTypeTruncate,
			map[string]any{"schema_id": "FinalPeriod", "schema_version": 1, "instruction": "truncate",
				"reference": "edge-truncate", "case_reference": "c", "taxpayer": "t",
				"effective_date": "2027-01-15", "created_at": "2027-01-15T12:00:00Z", "targets": []any{}}),
			wantKind: filing.InstructionTruncate, want: filing.ComparisonDiffer},
		{name: "restore without view", event: instructionEvent("edge-restore", filing.EventTypeRestore,
			map[string]any{"schema_id": "Restore", "schema_version": 1, "instruction": "restore",
				"reference": "edge-restore", "case_reference": "c", "taxpayer": "t",
				"effective_date": "2027-01-15", "created_at": "2027-01-15T12:00:00Z", "targets": []any{}}),
			wantKind: filing.InstructionRestore, want: filing.ComparisonAgree},
	}
	for _, tc := range edgeCases {
		if err := receiver.Receive(t.Context(), filing.Destination, tc.event); err != nil {
			t.Fatalf("%s: Receive: %v", tc.name, err)
		}
	}
	insertComparisonView(t, st, comparisonView("typereg-income", "income_tax", "annual", "2026-01-01"))
	yearEnd := instructionEvent("edge-year-end", filing.EventTypeYearEndChange, map[string]any{
		"schema_id": "TransitionData", "schema_version": 1, "action": "year_end_change",
		"taxpayer_reference": "taxpayer-1", "previous_year_end": "12-31", "new_year_end": "06-30",
	})
	yearEnd.Time = time.Time{}
	if err := receiver.Receive(t.Context(), filing.Destination, yearEnd); err != nil {
		t.Fatalf("year end without transitional period: %v", err)
	}
	comparisons := readStoredComparisons(t, st)
	byRef := make(map[string]storedComparison, len(comparisons))
	for _, comparison := range comparisons {
		byRef[comparison.reference] = comparison
	}
	for _, tc := range edgeCases {
		got, ok := byRef[tc.event.ID]
		if !ok || got.kind != tc.wantKind || got.result != tc.want {
			t.Fatalf("%s: comparison = %+v found=%v, want %s %s", tc.name, got, ok, tc.wantKind, tc.want)
		}
	}
	if got := byRef["edge-year-end"]; got.result != filing.ComparisonAgree {
		t.Fatalf("year end without transitional period = %+v, want agree", got)
	}
	if err := filing.NewInstructionReceiver(st, clock.NewFixedClock(inboxInstant), nil).Receive(
		t.Context(), filing.Destination, edgeCases[1].event); err == nil {
		t.Fatal("Receive with nil pack = nil, want error")
	}
}

func instructionEvent(id, eventType string, data map[string]any) filing.Event {
	raw, _ := json.Marshal(data)
	return filing.Event{
		ID: id, Source: "urn:civiclevy:registry", Type: eventType,
		Subject: "typereg-1", Time: inboxInstant, Data: raw,
	}
}

func comparisonView(ref, taxType, frequency, effectiveStart string) filing.RegistrationView {
	return filing.RegistrationView{
		RegistrationReference: ref,
		TaxpayerReference:     "taxpayer-1",
		TaxType:               taxType,
		EffectiveStart:        effectiveStart,
		Frequency:             frequency,
		FiscalYearEnd:         "12-31",
		State:                 "active",
		ParentState:           "active",
		ViewState:             filing.ViewReady,
		Revision:              1,
	}
}

func insertComparisonView(t *testing.T, st *store.Store, view filing.RegistrationView) {
	t.Helper()
	_, err := st.Exec(t.Context(),
		`INSERT INTO registration_view
		 (registration_reference, taxpayer_reference, tax_type, effective_start,
		  frequency, fiscal_year_end, state, parent_state, view_state, revision)
		 VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, 1)
		 ON CONFLICT (registration_reference) DO NOTHING`,
		view.RegistrationReference, view.TaxpayerReference, view.TaxType, view.EffectiveStart,
		view.Frequency, view.FiscalYearEnd, view.State, view.ParentState, view.ViewState)
	if err != nil {
		t.Fatalf("insert registration view: %v", err)
	}
}

func insertStateFact(t *testing.T, st *store.Store, registration, state, effectiveFrom string) {
	t.Helper()
	value, err := json.Marshal(map[string]string{"parent_state": "active", "state": state})
	if err != nil {
		t.Fatalf("encode state fact: %v", err)
	}
	_, err = st.Exec(t.Context(),
		`INSERT INTO registration_view_fact
		 (registration_reference, kind, effective_from, value, recorded_at, source_event)
		 VALUES ($1, $2, $3, $4::jsonb, $5, 'evt-fact')`,
		registration, filing.FactState, effectiveFrom, value, inboxInstant)
	if err != nil {
		t.Fatalf("insert state fact: %v", err)
	}
}

func TestF3aComparisonHandlerListsAndFiltersDisagreements(t *testing.T) {
	t.Parallel()
	st := openFilingTestStore(t)
	insertComparisonRows(t, st)
	handler := filing.NewComparisonHandler(st)
	checker := auth.Principal{ID: "principal-checker-a", Roles: []auth.Role{auth.RoleChecker},
		Office: "A", Offices: []auth.Office{"A"}}

	rec := comparisonRequest(t, handler, http.MethodGet, filing.DerivationComparisonsPath, checker)
	if rec.Code != http.StatusOK {
		t.Fatalf("list status = %d; body=%s", rec.Code, rec.Body.String())
	}
	var list []filing.DerivationComparison
	if err := json.Unmarshal(rec.Body.Bytes(), &list); err != nil {
		t.Fatalf("decode comparison list: %v; body=%s", err, rec.Body.String())
	}
	if len(list) != 2 || list[0].Reference != "ref-differ" || list[0].Result != filing.ComparisonDiffer ||
		list[0].InstructionPeriods[0].Start != "2027-01-01" || list[0].DerivedPeriods[0].Start != "2027-01-02" {
		t.Fatalf("comparison list = %+v, want both rows newest first with both period lists", list)
	}

	filtered := comparisonRequest(t, handler, http.MethodGet,
		filing.DerivationComparisonsPath+"?result=differ", checker)
	if filtered.Code != http.StatusOK {
		t.Fatalf("filtered status = %d; body=%s", filtered.Code, filtered.Body.String())
	}
	if err := json.Unmarshal(filtered.Body.Bytes(), &list); err != nil {
		t.Fatalf("decode filtered list: %v", err)
	}
	if len(list) != 1 || list[0].Reference != "ref-differ" || list[0].Kind != filing.InstructionTruncate {
		t.Fatalf("filtered comparisons = %+v, want only the differ row", list)
	}

	bad := comparisonRequest(t, handler, http.MethodGet,
		filing.DerivationComparisonsPath+"?result=maybe", checker)
	if bad.Code != http.StatusUnprocessableEntity {
		t.Fatalf("invalid filter status = %d, want 422; body=%s", bad.Code, bad.Body.String())
	}
	badKind := comparisonRequest(t, handler, http.MethodGet,
		filing.DerivationComparisonsPath+"?kind=unknown", checker)
	if badKind.Code != http.StatusUnprocessableEntity {
		t.Fatalf("invalid kind status = %d, want 422; body=%s", badKind.Code, badKind.Body.String())
	}
	byKind := comparisonRequest(t, handler, http.MethodGet,
		filing.DerivationComparisonsPath+"?kind=truncate", checker)
	if byKind.Code != http.StatusOK {
		t.Fatalf("kind filter status = %d; body=%s", byKind.Code, byKind.Body.String())
	}
	if err := json.Unmarshal(byKind.Body.Bytes(), &list); err != nil {
		t.Fatalf("decode kind-filtered list: %v", err)
	}
	if len(list) != 1 || list[0].Kind != filing.InstructionTruncate {
		t.Fatalf("kind-filtered comparisons = %+v, want one truncate row", list)
	}
	applicant := auth.Principal{ID: "principal-applicant-1", Roles: []auth.Role{auth.RoleApplicant}}
	if rec := comparisonRequest(t, handler, http.MethodGet, filing.DerivationComparisonsPath, applicant); rec.Code != http.StatusForbidden {
		t.Fatalf("applicant status = %d, want 403", rec.Code)
	}
	if rec := comparisonRequest(t, handler, http.MethodGet, filing.DerivationComparisonsPath, auth.Principal{}); rec.Code != http.StatusUnauthorized {
		t.Fatalf("anonymous status = %d, want 401", rec.Code)
	}
	if rec := comparisonRequest(t, handler, http.MethodPost, filing.DerivationComparisonsPath, checker); rec.Code != http.StatusMethodNotAllowed {
		t.Fatalf("POST status = %d, want 405", rec.Code)
	}
	if rec := comparisonRequest(t, handler, http.MethodGet, "/not-a-comparison-route", checker); rec.Code != http.StatusNotFound {
		t.Fatalf("unknown path status = %d, want 404", rec.Code)
	}
	missing := comparisonRequest(t, filing.NewComparisonHandler(nil), http.MethodGet,
		filing.DerivationComparisonsPath, checker)
	if missing.Code != http.StatusInternalServerError {
		t.Fatalf("nil store status = %d, want 500", missing.Code)
	}
}

func comparisonRequest(t *testing.T, handler http.Handler, method, target string,
	principal auth.Principal,
) *httptest.ResponseRecorder {
	t.Helper()
	ctx := context.Background()
	if principal.ID != "" {
		ctx = auth.WithPrincipal(ctx, principal)
	}
	req := httptest.NewRequestWithContext(ctx, method, target, http.NoBody)
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	return rec
}

func insertComparisonRows(t *testing.T, st *store.Store) {
	t.Helper()
	now := time.Date(2026, 12, 15, 12, 0, 0, 0, time.UTC)
	rows := []struct {
		kind, ref, registration, result string
		instruction, derived            string
		recorded                        time.Time
	}{
		{
			kind: filing.InstructionStart, ref: "ref-agree", registration: "typereg-1",
			result:      filing.ComparisonAgree,
			instruction: `[{"start":"2026-12-15","end":"2027-01-01"}]`,
			derived:     `[{"start":"2026-12-15","end":"2027-01-01"}]`,
			recorded:    now,
		},
		{
			kind: filing.InstructionTruncate, ref: "ref-differ", registration: "typereg-2",
			result:      filing.ComparisonDiffer,
			instruction: `[{"start":"2027-01-01","end":"2027-01-16","due_date":"2027-02-14"}]`,
			derived:     `[{"start":"2027-01-02","end":"2027-01-16","due_date":"2027-02-14"}]`,
			recorded:    now.Add(time.Minute),
		},
	}
	for _, row := range rows {
		if _, err := st.Exec(t.Context(),
			`INSERT INTO derivation_comparison
			 (instruction_kind, instruction_reference, registration_reference,
			  instruction_periods, derived_periods, result, source_event, recorded_at)
			 VALUES ($1, $2, $3, $4::jsonb, $5::jsonb, $6, 'evt-test', $7)`,
			row.kind, row.ref, row.registration, row.instruction, row.derived, row.result, row.recorded,
		); err != nil {
			t.Fatalf("insert comparison row %s: %v", row.ref, err)
		}
	}
}
