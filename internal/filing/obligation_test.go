package filing_test

import (
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/mtjikuzu/civiclevy/internal/clock"
	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/domain"
	"github.com/mtjikuzu/civiclevy/internal/filing"
	"github.com/mtjikuzu/civiclevy/internal/store"
	"github.com/mtjikuzu/civiclevy/internal/testpack"
)

func f1dReferencePack(t *testing.T) *countrypack.Pack {
	t.Helper()
	pack, err := testpack.Default(clock.NewFixedClock(inboxInstant))
	if err != nil {
		t.Fatalf("load reference pack: %v", err)
	}
	return pack
}

func f1dActiveView() filing.RegistrationView {
	return filing.RegistrationView{
		RegistrationReference: "typereg-vat",
		TaxpayerReference:     "taxpayer-1",
		TIN:                   "000000001",
		TaxType:               "vat",
		BranchReference:       "branch-1",
		FIN:                   "FIN-1",
		Office:                "B",
		Segment:               "large",
		OwnerPrincipal:        "principal-owner",
		ParentState:           "active",
		State:                 "active",
		EffectiveStart:        "2026-07-01",
		Frequency:             "monthly",
		FiscalYearEnd:         "12-31",
		ViewState:             filing.ViewReady,
		Revision:              1,
	}
}

func TestF1dDerivesMonthlyVATForThirteenMonthHorizon(t *testing.T) {
	t.Parallel()
	pack := f1dReferencePack(t)
	pack.Filing.ObligationHorizonMonths = 13
	view := f1dActiveView()

	got, err := filing.DeriveObligations(view, pack, "2026-07-01")
	if err != nil {
		t.Fatalf("DeriveObligations: %v", err)
	}
	if len(got) != 13 {
		t.Fatalf("obligations = %d, want 13 monthly periods from July", len(got))
	}
	for i, obligation := range got {
		month := time.Date(2026, time.July+time.Month(i), 1, 0, 0, 0, 0, time.UTC)
		wantStart := month.Format(time.DateOnly)
		wantEnd := month.AddDate(0, 1, 0).Format(time.DateOnly)
		wantDue := month.AddDate(0, 1, 0).Format("2006-01") + "-20"
		if obligation.PeriodStart != wantStart || obligation.PeriodEnd != wantEnd {
			t.Fatalf("obligation %d period = %s..%s, want %s..%s",
				i, obligation.PeriodStart, obligation.PeriodEnd, wantStart, wantEnd)
		}
		if obligation.ReturnType != "vat_monthly" ||
			obligation.StatutoryDueDate != wantDue ||
			obligation.OpensOn != wantEnd {
			t.Fatalf("obligation %d = %+v, want vat_monthly due %s opening %s",
				i, obligation, wantDue, wantEnd)
		}
		if obligation.EffectiveDueDate != f1dEffectiveDue(t, pack, wantDue) {
			t.Fatalf("obligation %d effective due = %s, want shift of %s",
				i, obligation.EffectiveDueDate, wantDue)
		}
		if obligation.State != filing.ObligationScheduled || obligation.Revision != 1 ||
			obligation.Reference != filing.ObligationReference("typereg-vat", "vat_monthly", wantStart) {
			t.Fatalf("obligation %d identity/state = %+v", i, obligation)
		}
	}
}

func f1dEffectiveDue(t *testing.T, pack *countrypack.Pack, statutory string) string {
	t.Helper()
	day, err := time.Parse(time.DateOnly, statutory)
	if err != nil {
		t.Fatalf("parse statutory day %q: %v", statutory, err)
	}
	shifted, err := pack.Calendar.ShiftToBusinessDay(day, pack.Calendar.ShiftDirection)
	if err != nil {
		t.Fatalf("shift due day %s: %v", statutory, err)
	}
	return shifted.Format(time.DateOnly)
}

func TestF1dDerivesMidMonthStartClippedToEffectiveStart(t *testing.T) {
	t.Parallel()
	pack := f1dReferencePack(t)
	view := f1dActiveView()
	view.EffectiveStart = "2026-06-18"

	got, err := filing.DeriveObligations(view, pack, "2026-06-18")
	if err != nil {
		t.Fatalf("DeriveObligations: %v", err)
	}
	if len(got) != 12 {
		t.Fatalf("obligations = %d, want 12 from June through May", len(got))
	}
	first := got[0]
	if first.PeriodStart != "2026-06-18" || first.PeriodEnd != "2026-07-01" ||
		first.StatutoryDueDate != "2026-07-20" || first.OpensOn != "2026-07-01" {
		t.Fatalf("first obligation = %+v, want 18 June to 1 July with due date 20 July", first)
	}
}

func TestF1dDeriveRefusesInvalidInputsAndSkipsIneligibleKinds(t *testing.T) {
	t.Parallel()
	pack := f1dReferencePack(t)
	cases := []struct {
		name   string
		mutate func(*filing.RegistrationView, *countrypack.Pack)
		day    string
		want   int
		failed bool
	}{
		{name: "view not ready", mutate: func(v *filing.RegistrationView, _ *countrypack.Pack) {
			v.ViewState = filing.ViewStale
		}, failed: true},
		{name: "missing registration reference", mutate: func(v *filing.RegistrationView, _ *countrypack.Pack) {
			v.RegistrationReference = ""
		}, failed: true},
		{name: "missing pack", mutate: func(_ *filing.RegistrationView, p *countrypack.Pack) {
			*p = countrypack.Pack{}
		}, day: "2026-07-01", failed: true},
		{name: "unknown tax type", mutate: func(v *filing.RegistrationView, _ *countrypack.Pack) {
			v.TaxType = "unknown"
		}},
		{name: "unscheduled tax type", mutate: func(v *filing.RegistrationView, _ *countrypack.Pack) {
			v.TaxType = "customs_excise"
		}},
		{name: "no return type for cadence", mutate: func(v *filing.RegistrationView, _ *countrypack.Pack) {
			v.Frequency = "semi_annual"
		}},
		{name: "invalid horizon", mutate: func(_ *filing.RegistrationView, p *countrypack.Pack) {
			p.Filing.ObligationHorizonMonths = 0
		}, day: "2026-07-01", failed: true},
		{name: "invalid day", mutate: func(*filing.RegistrationView, *countrypack.Pack) {}, day: "not-a-day", failed: true},
		{name: "invalid effective start", mutate: func(v *filing.RegistrationView, _ *countrypack.Pack) {
			v.EffectiveStart = "not-a-day"
		}, day: "2026-07-01", failed: true},
		{name: "missing fiscal year end uses pack", mutate: func(v *filing.RegistrationView, _ *countrypack.Pack) {
			v.FiscalYearEnd = ""
		}, day: "2026-07-01", want: 12},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			view := f1dActiveView()
			localPack := *pack
			tc.mutate(&view, &localPack)
			day := tc.day
			if day == "" {
				day = "2026-07-01"
			}
			packArg := &localPack
			if tc.name == "missing pack" {
				packArg = nil
			}
			got, err := filing.DeriveObligations(view, packArg, day)
			if tc.failed {
				if err == nil {
					t.Fatalf("DeriveObligations = %d periods, nil; want error", len(got))
				}
				return
			}
			if err != nil || len(got) != tc.want {
				t.Fatalf("DeriveObligations = %d periods, err=%v; want %d and nil", len(got), err, tc.want)
			}
		})
	}
}

func TestF1dDormantExemptOrInactiveRegistrationOwesNoPeriods(t *testing.T) {
	t.Parallel()
	pack := f1dReferencePack(t)
	for _, tc := range []struct {
		name   string
		mutate func(*filing.RegistrationView)
	}{
		{name: "dormant", mutate: func(v *filing.RegistrationView) { v.Dormant = true }},
		{name: "exempt", mutate: func(v *filing.RegistrationView) { v.Exempt = true }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			view := f1dActiveView()
			tc.mutate(&view)
			got, err := filing.DeriveObligations(view, pack, "2026-07-01")
			if err != nil || len(got) != 0 {
				t.Fatalf("DeriveObligations(%s) = %d periods, err=%v; want none", tc.name, len(got), err)
			}
		})
	}

	inactive := f1dActiveView()
	inactive.State = "suspended"
	got, err := filing.DeriveObligations(inactive, pack, "2026-07-01")
	if got != nil || !errors.Is(err, domain.ErrConflict) {
		t.Fatalf("inactive derivation = %v, %v; want conflict refusal", got, err)
	}
	var conflict domain.ConflictError
	if !errors.As(err, &conflict) ||
		conflict.Conflict().Reason != domain.ReasonRegistrationNotEligible {
		t.Fatalf("inactive derivation conflict = %v, want registration_not_eligible", err)
	}
}

func TestF1dDerivesAndReconcilesObligationsOnce(t *testing.T) {
	t.Parallel()
	pack := f1dReferencePack(t)
	reader := &fakeSnapshotReader{responses: map[string]snapshotResponse{
		"typereg-1": {snapshot: monthlySnapshot("typereg-1")},
	}}
	st, receiver := newF1dReceiver(t, reader, pack)
	start := viewStartEvent(t, "evt-start-1", "typereg-1")
	if err := receiver.Receive(t.Context(), filing.Destination, start); err != nil {
		t.Fatalf("receive start event: %v", err)
	}

	assertF1dObligations(t, st, "typereg-1", 12, "evt-start-1")
	before := readObligationFootprint(t, st)

	if err := receiver.Receive(t.Context(), filing.Destination, start); err != nil {
		t.Fatalf("redeliver start event: %v", err)
	}
	if got := readObligationFootprint(t, st); got != before {
		t.Fatalf("redelivery changed obligation state:\nbefore=%s\nafter=%s", before, got)
	}
	if err := receiver.Receive(t.Context(), filing.Destination,
		f1dActivationEvent(t, "evt-activated-1", "typereg-1")); err != nil {
		t.Fatalf("receive activation event: %v", err)
	}
	if got := readObligationFootprint(t, st); got != before {
		t.Fatalf("second derivation path changed obligation state:\nbefore=%s\nafter=%s", before, got)
	}

	if _, err := st.Exec(t.Context(),
		`UPDATE obligation_history SET cause = 'changed' WHERE obligation LIKE 'obligation-%'`); err == nil {
		t.Fatal("obligation_history accepted update")
	}
	if _, err := st.Exec(t.Context(),
		`DELETE FROM obligation_history WHERE obligation LIKE 'obligation-%'`); err == nil {
		t.Fatal("obligation_history accepted delete")
	}
	if _, err := st.Exec(t.Context(),
		`INSERT INTO obligation (reference, registration_reference, return_type, period_start,
		 period_end, opens_on, statutory_due_date, effective_due_date)
		 VALUES ('obligation-duplicate', 'typereg-1', 'vat_monthly', '2026-12-15',
		 '2027-01-01', '2027-01-01', '2027-01-20', '2027-01-20')`); err == nil {
		t.Fatal("obligation accepted a second row for the same registration, return type and period start")
	}
}

func f1dActivationEvent(t *testing.T, id, registration string) filing.Event {
	t.Helper()
	payload := validInboxPayload(filing.EventTypeTypeRegistrationActivated, map[string]any{
		"target": registration, "target_kind": "type-registration",
		"changed_fields": []string{"state"},
	})
	return filing.Event{
		ID: id, Source: "urn:civiclevy:registry", Type: filing.EventTypeTypeRegistrationActivated,
		Subject: registration, Time: inboxInstant, Data: inboxPayload(t, payload),
	}
}

func newF1dReceiver(t *testing.T, reader filing.SnapshotReader, pack *countrypack.Pack) (*store.Store, *filing.ViewReceiver) {
	t.Helper()
	st := openFilingTestStore(t)
	c := clock.NewFixedClock(inboxInstant)
	projector := filing.NewViewProjector(reader, c, pack)
	inbox := filing.NewInbox(st, c, filing.WithInboxApply(projector.Apply))
	return st, filing.NewViewReceiver(inbox)
}

func assertF1dObligations(t *testing.T, st *store.Store, ref string, want int, sourceEvent string) {
	t.Helper()
	rows, err := st.Query(t.Context(),
		`SELECT reference, registration_reference, return_type, period_start, period_end,
		        opens_on, statutory_due_date, effective_due_date, state, revision
		 FROM obligation WHERE registration_reference = $1
		 ORDER BY period_start`, ref)
	if err != nil {
		t.Fatalf("query obligations for %s: %v", ref, err)
	}
	defer rows.Close()
	var obligations []filing.Obligation
	for rows.Next() {
		var o filing.Obligation
		if err := rows.Scan(&o.Reference, &o.RegistrationReference, &o.ReturnType,
			&o.PeriodStart, &o.PeriodEnd, &o.OpensOn, &o.StatutoryDueDate,
			&o.EffectiveDueDate, &o.State, &o.Revision); err != nil {
			t.Fatalf("scan obligation: %v", err)
		}
		obligations = append(obligations, o)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("iterate obligations: %v", err)
	}
	if len(obligations) != want {
		t.Fatalf("obligations for %s = %d, want %d", ref, len(obligations), want)
	}
	first := obligations[0]
	if first.PeriodStart != "2026-12-15" || first.PeriodEnd != "2027-01-01" ||
		first.OpensOn != "2027-01-01" || first.StatutoryDueDate != "2027-01-20" ||
		first.EffectiveDueDate != "2027-01-20" || first.State != filing.ObligationScheduled ||
		first.ReturnType != "vat_monthly" || first.Revision != 1 {
		t.Fatalf("first obligation = %+v", first)
	}
	if last := obligations[len(obligations)-1]; last.PeriodStart != "2027-11-01" ||
		last.PeriodEnd != "2027-12-01" {
		t.Fatalf("last obligation = %+v, want period starting 2027-11-01", last)
	}
	assertF1dHistory(t, st, ref, want, sourceEvent)
	assertF1dEvents(t, st, ref, obligations)
}

func assertF1dHistory(t *testing.T, st *store.Store, ref string, want int, sourceEvent string) {
	t.Helper()
	var count int
	if err := st.QueryRow(t.Context(),
		`SELECT count(*) FROM obligation_history h JOIN obligation o ON o.reference = h.obligation
		 WHERE o.registration_reference = $1 AND h.sequence = 1 AND h.from_state = ''
		   AND h.to_state = 'scheduled' AND h.cause = 'derived' AND h.source_event = $2`,
		ref, sourceEvent).Scan(&count); err != nil {
		t.Fatalf("count obligation history: %v", err)
	}
	if count != want {
		t.Fatalf("derivation history rows = %d, want %d", count, want)
	}
}

func assertF1dEvents(t *testing.T, st *store.Store, ref string, obligations []filing.Obligation) {
	t.Helper()
	rows, err := st.Query(t.Context(),
		`SELECT event_id, event_type, source, subject, revision, sequence, data
		 FROM outbox WHERE subject = $1 ORDER BY sequence`, ref)
	if err != nil {
		t.Fatalf("query Filing outbox: %v", err)
	}
	defer rows.Close()
	byObligation := make(map[string]filing.Obligation, len(obligations))
	for _, obligation := range obligations {
		byObligation[obligation.Reference] = obligation
	}
	seen := make(map[string]bool)
	sequence := 0
	for rows.Next() {
		sequence++
		eventID, err := assertF1dEventRow(rows, ref, sequence, byObligation, seen)
		if err != nil {
			t.Fatal(err)
		}
		seen[eventID] = true
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("iterate Filing outbox: %v", err)
	}
	if len(seen) != len(obligations) {
		t.Fatalf("obligation_created events = %d, want %d", len(seen), len(obligations))
	}
}

func assertF1dEventRow(rows interface{ Scan(...any) error },
	ref string, sequence int, byObligation map[string]filing.Obligation, seen map[string]bool,
) (string, error) {
	var id, eventType, source, subject string
	var revision, seq int
	var raw []byte
	if err := rows.Scan(&id, &eventType, &source, &subject, &revision, &seq, &raw); err != nil {
		return "", fmt.Errorf("scan Filing outbox event: %w", err)
	}
	if eventType != filing.EventType(filing.ActionObligationCreated) ||
		source != filing.Source || subject != ref || revision != 1 || seq != sequence {
		return "", fmt.Errorf("obligation_created envelope = %s/%s/%s rev=%d seq=%d, want sequence %d",
			eventType, source, subject, revision, seq, sequence)
	}
	return assertF1dEventPayload(id, ref, raw, byObligation, seen)
}

func assertF1dEventPayload(id, ref string, raw []byte,
	byObligation map[string]filing.Obligation, seen map[string]bool,
) (string, error) {
	var payload filing.ObligationCreatedPayload
	if err := json.Unmarshal(raw, &payload); err != nil {
		return "", fmt.Errorf("decode obligation_created payload: %w", err)
	}
	var marker struct {
		SchemaID      string `json:"schema_id"`
		SchemaVersion int    `json:"schema_version"`
	}
	if err := json.Unmarshal(raw, &marker); err != nil {
		return "", fmt.Errorf("decode obligation_created schema marker: %w", err)
	}
	if marker.SchemaID != "ObligationCreated" || marker.SchemaVersion != 1 {
		return "", fmt.Errorf("obligation_created schema marker = %+v", marker)
	}
	obligation, found := byObligation[payload.Obligation]
	if !found || seen[payload.Obligation] {
		return "", fmt.Errorf("obligation_created payload names obligation %q unexpectedly", payload.Obligation)
	}
	if payload.RegistrationReference != ref || payload.ReturnType != obligation.ReturnType ||
		payload.PeriodStart != obligation.PeriodStart || payload.PeriodEnd != obligation.PeriodEnd ||
		payload.OpensOn != obligation.OpensOn || payload.StatutoryDueDate != obligation.StatutoryDueDate ||
		payload.EffectiveDueDate != obligation.EffectiveDueDate || id == "" {
		return "", fmt.Errorf("obligation_created payload = %+v, want fields of %+v", payload, obligation)
	}
	return payload.Obligation, nil
}

func readObligationFootprint(t *testing.T, st *store.Store) string {
	t.Helper()
	const ref = "typereg-1"
	var footprint string
	if err := st.QueryRow(t.Context(),
		`SELECT COALESCE(string_agg(concat_ws(':', reference, period_start, period_end,
		            opens_on, statutory_due_date, effective_due_date, state, revision), ','
		            ORDER BY reference), '') FROM obligation WHERE registration_reference = $1`,
		ref).Scan(&footprint); err != nil {
		t.Fatalf("read obligation footprint: %v", err)
	}
	var history, events int
	if err := st.QueryRow(t.Context(),
		`SELECT (SELECT count(*) FROM obligation_history),
		        (SELECT count(*) FROM outbox WHERE event_type = $1)`,
		filing.EventType(filing.ActionObligationCreated)).Scan(&history, &events); err != nil {
		t.Fatalf("count history and outbox rows: %v", err)
	}
	return footprint + "|history=" + strconv.Itoa(history) + "|events=" + strconv.Itoa(events)
}

func TestF1dDormantOrExemptViewCreatesNoObligations(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		make func() filing.Snapshot
	}{
		{name: "dormant", make: func() filing.Snapshot {
			snap := monthlySnapshot("typereg-1")
			snap.Facts.Dormant = true
			return snap
		}},
		{name: "exempt", make: func() filing.Snapshot {
			snap := monthlySnapshot("typereg-1")
			snap.Facts.Exempt = true
			return snap
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			pack := f1dReferencePack(t)
			reader := &fakeSnapshotReader{responses: map[string]snapshotResponse{
				"typereg-1": {snapshot: tc.make()},
			}}
			st, receiver := newF1dReceiver(t, reader, pack)
			if err := receiver.Receive(t.Context(), filing.Destination,
				viewStartEvent(t, "evt-start-"+tc.name, "typereg-1")); err != nil {
				t.Fatalf("receive %s start: %v", tc.name, err)
			}
			var obligations, history, events int
			if err := st.QueryRow(t.Context(),
				`SELECT (SELECT count(*) FROM obligation),
				        (SELECT count(*) FROM obligation_history),
				        (SELECT count(*) FROM outbox WHERE event_type LIKE '%obligation_created')`).
				Scan(&obligations, &history, &events); err != nil {
				t.Fatalf("count obligations for %s: %v", tc.name, err)
			}
			if obligations != 0 || history != 0 || events != 0 {
				t.Fatalf("%s view obligations=%d history=%d events=%d, want all zero",
					tc.name, obligations, history, events)
			}
		})
	}
}

func TestF1dInactiveViewIsStoredWithoutObligations(t *testing.T) {
	t.Parallel()
	pack := f1dReferencePack(t)
	snap := monthlySnapshot("typereg-1")
	snap.Facts.State = "suspended"
	snap.Eligibility = "inactive"
	reader := &fakeSnapshotReader{responses: map[string]snapshotResponse{
		"typereg-1": {snapshot: snap},
	}}
	st, receiver := newF1dReceiver(t, reader, pack)
	if err := receiver.Receive(t.Context(), filing.Destination,
		viewStartEvent(t, "evt-start-inactive", "typereg-1")); err != nil {
		t.Fatalf("receive inactive start: %v", err)
	}
	if view := readStoredView(t, st, "typereg-1"); view.state != "suspended" ||
		view.viewState != filing.ViewReady {
		t.Fatalf("stored inactive view = %+v, want ready suspended view", view)
	}
	var obligations int
	if err := st.QueryRow(t.Context(), `SELECT count(*) FROM obligation`).Scan(&obligations); err != nil {
		t.Fatalf("count obligations: %v", err)
	}
	if obligations != 0 {
		t.Fatalf("inactive view created %d obligations, want 0", obligations)
	}
}

func TestF1dReconciliationLeavesExistingObligationsAlone(t *testing.T) {
	t.Parallel()
	pack := f1dReferencePack(t)
	reader := &fakeSnapshotReader{responses: map[string]snapshotResponse{
		"typereg-1": {snapshot: monthlySnapshot("typereg-1")},
	}}
	st, receiver := newF1dReceiver(t, reader, pack)
	if err := receiver.Receive(t.Context(), filing.Destination,
		viewStartEvent(t, "evt-start-1", "typereg-1")); err != nil {
		t.Fatalf("receive start event: %v", err)
	}
	var reference string
	if err := st.QueryRow(t.Context(),
		`SELECT reference FROM obligation WHERE registration_reference = 'typereg-1'
		 ORDER BY period_start LIMIT 1`).Scan(&reference); err != nil {
		t.Fatalf("read first obligation reference: %v", err)
	}
	if _, err := st.Exec(t.Context(),
		`UPDATE obligation SET state = 'open', effective_due_date = '2099-01-01', revision = 7
		 WHERE reference = $1`, reference); err != nil {
		t.Fatalf("mark obligation as already advanced: %v", err)
	}
	before := readObligationFootprint(t, st)
	if err := receiver.Receive(t.Context(), filing.Destination,
		f1dActivationEvent(t, "evt-activated-1", "typereg-1")); err != nil {
		t.Fatalf("receive activation event: %v", err)
	}
	if got := readObligationFootprint(t, st); got != before {
		t.Fatalf("reconciliation changed existing obligations:\nbefore=%s\nafter=%s", before, got)
	}
	var state, effective string
	var revision int
	if err := st.QueryRow(t.Context(),
		`SELECT state, effective_due_date, revision FROM obligation WHERE reference = $1`,
		reference).Scan(&state, &effective, &revision); err != nil {
		t.Fatalf("read preserved obligation: %v", err)
	}
	if state != "open" || effective != "2099-01-01" || revision != 7 {
		t.Fatalf("preserved obligation = %s/%s/rev %d, want open/2099-01-01/rev 7",
			state, effective, revision)
	}
}

func TestF1dObligationReferenceIsStableAndDistinct(t *testing.T) {
	t.Parallel()
	first := filing.ObligationReference("typereg-1", "vat_monthly", "2026-12-15")
	if !strings.HasPrefix(first, "obligation-") || len(first) != len("obligation-")+32 {
		t.Fatalf("obligation reference = %q", first)
	}
	if again := filing.ObligationReference("typereg-1", "vat_monthly", "2026-12-15"); again != first {
		t.Fatalf("obligation reference not stable: %q vs %q", first, again)
	}
	for _, other := range []string{
		filing.ObligationReference("typereg-2", "vat_monthly", "2026-12-15"),
		filing.ObligationReference("typereg-1", "paye_monthly", "2026-12-15"),
		filing.ObligationReference("typereg-1", "vat_monthly", "2027-01-01"),
	} {
		if other == first {
			t.Fatalf("distinct obligation key reused reference %q", other)
		}
	}
}
