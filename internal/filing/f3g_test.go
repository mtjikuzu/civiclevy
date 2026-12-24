package filing_test

import (
	"strconv"
	"testing"
	"time"

	"github.com/mtjikuzu/civiclevy/internal/clock"
	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/filing"
	"github.com/mtjikuzu/civiclevy/internal/store"
)

var f3gInstant = time.Date(2026, time.October, 10, 9, 0, 0, 0, time.UTC)

func f3gView() filing.RegistrationView {
	view := f1dActiveView()
	view.RegistrationReference = "typereg-f3g"
	view.EffectiveStart = "2026-07-01"
	view.LearnedAt = f3gInstant
	return view
}

func f3gSnapshot(ref string) filing.Snapshot {
	snap := monthlySnapshot(ref)
	snap.Date = "2026-10-10"
	snap.Cutoff = f3gInstant
	snap.Facts.EffectiveStart = "2026-07-01"
	return snap
}

func f3gStartEvent(t *testing.T, id, registration string) filing.Event {
	t.Helper()
	event := viewStartEvent(t, id, registration)
	event.Time = f3gInstant
	event.Data = inboxPayload(t, validInboxPayload(filing.EventTypeFilingRegistrationStart, map[string]any{
		"registration_reference": registration,
		"taxpayer_reference":     "taxpayer-1",
		"tax_type":               "vat",
		"effective_date":         "2026-07-01",
	}))
	return event
}

func f3gWithGrace(pack *countrypack.Pack, grace int) *countrypack.Pack {
	local := *pack
	local.Filing.ReturnTypes = append([]countrypack.ReturnType(nil), pack.Filing.ReturnTypes...)
	for i := range local.Filing.ReturnTypes {
		if local.Filing.ReturnTypes[i].Code == "vat_monthly" {
			local.Filing.ReturnTypes[i].BackPeriodGraceDays = grace
		}
	}
	return &local
}

func TestF3gDeriveBackPeriodsOpenAtOnceWithGraceDueDate(t *testing.T) {
	t.Parallel()
	pack := f1dReferencePack(t)
	got, err := filing.DeriveObligations(f3gView(), pack, "2026-10-10")
	if err != nil {
		t.Fatalf("DeriveObligations: %v", err)
	}
	assertF3gBackAndNormalPeriods(t, got, 1)
}

func assertF3gBackAndNormalPeriods(t *testing.T, got []filing.Obligation, revision int) {
	t.Helper()
	if len(got) < 4 {
		t.Fatalf("derived obligations = %d, want at least July through October", len(got))
	}
	want := []filing.Obligation{
		{PeriodStart: "2026-07-01", PeriodEnd: "2026-08-01", OpensOn: "2026-08-01",
			StatutoryDueDate: "2026-08-20", EffectiveDueDate: "2026-11-09", State: filing.ObligationOpen},
		{PeriodStart: "2026-08-01", PeriodEnd: "2026-09-01", OpensOn: "2026-09-01",
			StatutoryDueDate: "2026-09-20", EffectiveDueDate: "2026-11-09", State: filing.ObligationOpen},
		{PeriodStart: "2026-09-01", PeriodEnd: "2026-10-01", OpensOn: "2026-10-01",
			StatutoryDueDate: "2026-10-20", EffectiveDueDate: "2026-11-09", State: filing.ObligationOpen},
		{PeriodStart: "2026-10-01", PeriodEnd: "2026-11-01", OpensOn: "2026-11-01",
			StatutoryDueDate: "2026-11-20", EffectiveDueDate: "2026-11-20", State: filing.ObligationScheduled},
	}
	for i, wantObligation := range want {
		wantRevision := revision
		if i >= 3 {
			wantRevision = 1
		}
		assertF3gObligation(t, i, got[i], wantObligation, wantRevision)
	}
}

func assertF3gObligation(t *testing.T, index int, got, want filing.Obligation, revision int) {
	t.Helper()
	if got.PeriodStart != want.PeriodStart || got.PeriodEnd != want.PeriodEnd ||
		got.OpensOn != want.OpensOn || got.StatutoryDueDate != want.StatutoryDueDate ||
		got.EffectiveDueDate != want.EffectiveDueDate || got.State != want.State ||
		got.ReturnType != "vat_monthly" || got.Revision != revision {
		t.Fatalf("obligation %d = %+v, want period %+v with vat_monthly revision %d",
			index, got, want, revision)
	}
}

func TestF3gBackPeriodDueStaysAtTheLaterStatutoryDate(t *testing.T) {
	t.Parallel()
	pack := f3gWithGrace(f1dReferencePack(t), 5)
	got, err := filing.DeriveObligations(f3gView(), pack, "2026-10-10")
	if err != nil {
		t.Fatalf("DeriveObligations: %v", err)
	}
	if len(got) == 0 || got[0].State != filing.ObligationOpen ||
		got[0].EffectiveDueDate != "2026-10-15" || got[0].StatutoryDueDate != "2026-08-20" {
		t.Fatalf("July back period = %+v, want open due 2026-10-15 with statutory 2026-08-20", got[0])
	}
	if got[2].State != filing.ObligationOpen || got[2].EffectiveDueDate != "2026-10-20" ||
		got[2].StatutoryDueDate != "2026-10-20" {
		t.Fatalf("September back period = %+v, want statutory due 2026-10-20", got[2])
	}
}

func TestF3gCompulsoryStartStoresBackPeriodsAndComparesAgree(t *testing.T) {
	t.Parallel()
	pack := f1dReferencePack(t)
	const ref = "typereg-f3g"
	reader := &fakeSnapshotReader{responses: map[string]snapshotResponse{
		ref: {snapshot: f3gSnapshot(ref)},
	}}
	st := openFilingTestStore(t)
	c := clock.NewFixedClock(f3gInstant)
	projector := filing.NewViewProjector(reader, c, pack)
	inbox := filing.NewInbox(st, c, filing.WithInboxApply(projector.Apply))
	receiver := filing.NewViewReceiver(inbox)
	event := f3gStartEvent(t, "evt-f3g-start", ref)
	if err := receiver.Receive(t.Context(), filing.Destination, event); err != nil {
		t.Fatalf("receive compulsory start: %v", err)
	}
	obligations := readF3gObligations(t, st, ref)
	assertF3gBackAndNormalPeriods(t, obligations, 2)
	assertF3gOpenHistory(t, st, obligations[0].Reference, event.ID)
	assertF3gComparisonAgrees(t, st)
	before := f3gFootprint(t, st, ref)
	if err := receiver.Receive(t.Context(), filing.Destination, event); err != nil {
		t.Fatalf("redeliver compulsory start: %v", err)
	}
	if got := f3gFootprint(t, st, ref); got != before {
		t.Fatalf("redelivery changed compulsory obligations:\nbefore=%s\nafter=%s", before, got)
	}
}

func readF3gObligations(t *testing.T, st *store.Store, ref string) []filing.Obligation {
	t.Helper()
	rows, err := st.Query(t.Context(),
		`SELECT reference, registration_reference, return_type, period_start, period_end,
		        opens_on, statutory_due_date, effective_due_date, state, revision
		 FROM obligation WHERE registration_reference = $1 ORDER BY period_start`, ref)
	if err != nil {
		t.Fatalf("query obligations for %s: %v", ref, err)
	}
	defer rows.Close()
	var out []filing.Obligation
	for rows.Next() {
		var o filing.Obligation
		if err := rows.Scan(&o.Reference, &o.RegistrationReference, &o.ReturnType,
			&o.PeriodStart, &o.PeriodEnd, &o.OpensOn, &o.StatutoryDueDate,
			&o.EffectiveDueDate, &o.State, &o.Revision); err != nil {
			t.Fatalf("scan obligation for %s: %v", ref, err)
		}
		out = append(out, o)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("iterate obligations for %s: %v", ref, err)
	}
	return out
}

func assertF3gOpenHistory(t *testing.T, st *store.Store, reference, sourceEvent string) {
	t.Helper()
	rows, err := st.Query(t.Context(),
		`SELECT sequence, from_state, to_state, cause, source_event
		 FROM obligation_history WHERE obligation = $1 ORDER BY sequence`, reference)
	if err != nil {
		t.Fatalf("query history for %s: %v", reference, err)
	}
	defer rows.Close()
	var sequences []int
	var fromStates, toStates, causes, sources []string
	for rows.Next() {
		var sequence int
		var from, to, cause, source string
		if err := rows.Scan(&sequence, &from, &to, &cause, &source); err != nil {
			t.Fatalf("scan history for %s: %v", reference, err)
		}
		sequences = append(sequences, sequence)
		fromStates = append(fromStates, from)
		toStates = append(toStates, to)
		causes = append(causes, cause)
		sources = append(sources, source)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("iterate history for %s: %v", reference, err)
	}
	if len(sequences) != 2 || sequences[0] != 1 || sequences[1] != 2 ||
		fromStates[0] != "" || toStates[0] != filing.ObligationScheduled || causes[0] != "derived" ||
		fromStates[1] != filing.ObligationScheduled || toStates[1] != filing.ObligationOpen ||
		causes[1] != "opened" || sources[0] != sourceEvent || sources[1] != sourceEvent {
		t.Fatalf("back period history = %v/%v/%v/%v/%v, want derived then opened from %s",
			sequences, fromStates, toStates, causes, sources, sourceEvent)
	}
}

func assertF3gComparisonAgrees(t *testing.T, st *store.Store) {
	t.Helper()
	comparisons := readStoredComparisons(t, st)
	if len(comparisons) != 1 || comparisons[0].result != filing.ComparisonAgree {
		t.Fatalf("comparisons = %+v, want one agree row", comparisons)
	}
	got := comparisons[0]
	if len(got.derived) < 4 || len(got.instruction) != len(got.derived) {
		t.Fatalf("comparison periods instruction=%d derived=%d, want matching period lists",
			len(got.instruction), len(got.derived))
	}
	for i := 0; i < 3; i++ {
		period := got.derived[i]
		if period.DueDate != "2026-11-09" || got.instruction[i] != period {
			t.Fatalf("back period %d derived=%+v instruction=%+v, want both due 2026-11-09",
				i, period, got.instruction[i])
		}
	}
}

func f3gFootprint(t *testing.T, st *store.Store, ref string) string {
	t.Helper()
	var footprint string
	if err := st.QueryRow(t.Context(),
		`SELECT COALESCE(string_agg(concat_ws(':', reference, period_start, period_end,
		            opens_on, statutory_due_date, effective_due_date, state, revision), ','
		            ORDER BY reference), '') FROM obligation WHERE registration_reference = $1`,
		ref).Scan(&footprint); err != nil {
		t.Fatalf("read obligation footprint for %s: %v", ref, err)
	}
	var history, events int
	if err := st.QueryRow(t.Context(),
		`SELECT (SELECT count(*) FROM obligation_history),
		        (SELECT count(*) FROM outbox WHERE event_type = $1)`,
		filing.EventType(filing.ActionObligationCreated)).Scan(&history, &events); err != nil {
		t.Fatalf("count history and events: %v", err)
	}
	return footprint + "|history=" + strconv.Itoa(history) + "|events=" + strconv.Itoa(events)
}
