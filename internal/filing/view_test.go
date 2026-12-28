package filing_test

import (
	"context"
	"encoding/json"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/mtjikuzu/civiclevy/internal/clock"
	"github.com/mtjikuzu/civiclevy/internal/filing"
	"github.com/mtjikuzu/civiclevy/internal/store"
	"github.com/mtjikuzu/civiclevy/internal/store/storetest"
)

type snapshotResponse struct {
	snapshot filing.Snapshot
	err      error
}

type fakeSnapshotReader struct {
	mu        sync.Mutex
	responses map[string]snapshotResponse
	calls     int
	first     int
	started   chan struct{}
	release   chan struct{}
}

func (f *fakeSnapshotReader) RegistrationSnapshot(_ context.Context, ref string) (filing.Snapshot, error) {
	f.mu.Lock()
	f.calls++
	call := f.calls
	f.mu.Unlock()
	if call == f.first && f.started != nil {
		close(f.started)
		<-f.release
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	response, ok := f.responses[ref]
	if !ok {
		return filing.Snapshot{}, errors.New("snapshot not found")
	}
	return response.snapshot, response.err
}

func openFilingTestStore(t *testing.T) *store.Store {
	t.Helper()
	_, st := openFilingTestStoreWithURL(t)
	return st
}

func openFilingTestStoreWithURL(t *testing.T) (string, *store.Store) {
	t.Helper()
	return openFilingStoreAt(t, storetest.FilingURL(t))
}

func openFilingTestStoreWithAllModules(t *testing.T) (string, *store.Store) {
	t.Helper()
	return openFilingStoreAt(t, storetest.MigratedURL(t))
}

var (
	filingStoresMu sync.Mutex
	filingStores   = map[string]*store.Store{}
)

func openFilingStoreAt(t *testing.T, base string) (string, *store.Store) {
	t.Helper()
	filingStoresMu.Lock()
	st := filingStores[base]
	filingStoresMu.Unlock()
	if st != nil {
		if _, err := st.Exec(t.Context(), "SELECT 1"); err != nil {
			st.Close()
			st = nil
		}
	}
	if st == nil {
		var err error
		st, err = openFilingOnlyStore(t, base)
		if err != nil {
			t.Fatalf("open filing store: %v", err)
		}
		filingStoresMu.Lock()
		filingStores[base] = st
		filingStoresMu.Unlock()
	}
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		st.FlushTableStatistics(ctx)
	})
	return base, st
}

func openFilingTestStores(t *testing.T) (*store.Store, *store.Store) {
	t.Helper()
	base, st := openFilingTestStoreWithURL(t)
	registry, err := store.New(t.Context(), base)
	if err != nil {
		t.Fatalf("open registry store: %v", err)
	}
	t.Cleanup(registry.Close)
	return registry, st
}

func newTestViewReceiver(t *testing.T, reader filing.SnapshotReader) (*filing.ViewReceiver, *store.Store) {
	t.Helper()
	st := openFilingTestStore(t)
	c := clock.NewFixedClock(inboxInstant)
	projector := filing.NewViewProjector(reader, c)
	inbox := filing.NewInbox(st, c, filing.WithInboxApply(projector.Apply))
	return filing.NewViewReceiver(inbox), st
}

func viewStartEvent(t *testing.T, id, registration string) filing.Event {
	t.Helper()
	event := inboxStartEvent(t)
	event.ID = id
	event.Subject = "filing-registration:" + registration
	payload := validInboxPayload(filing.EventTypeFilingRegistrationStart, map[string]any{
		"registration_reference": registration,
		"taxpayer_reference":     "taxpayer-1",
		"tax_type":               "vat",
		"effective_date":         "2026-12-15",
	})
	event.Data = inboxPayload(t, payload)
	return event
}

func boundEvent(t *testing.T, id string, fields map[string]any) filing.Event {
	t.Helper()
	payload := validInboxPayload(filing.EventTypeAccountBound, map[string]any{
		"target": "party-1", "target_kind": "party",
		"previous_state": "unbound", "next_state": "bound",
		"changed_fields": []string{"owner"},
	})
	for key, value := range fields {
		payload[key] = value
	}
	return filing.Event{
		ID: id, Source: "urn:civiclevy:registry", Type: filing.EventTypeAccountBound,
		Subject: "party-1", Time: inboxInstant, Data: inboxPayload(t, payload),
	}
}

func monthlySnapshot(ref string) filing.Snapshot {
	return filing.Snapshot{
		RegistrationReference: ref,
		Date:                  "2026-12-15",
		Cutoff:                inboxInstant,
		Eligibility:           "eligible",
		TaxpayerReference:     "taxpayer-1",
		TIN:                   "000000001",
		Office:                "B",
		Segment:               "large",
		OwnerPrincipal:        "principal-owner",
		FiscalYearEnd:         "12-31",
		PartyReference:        "party-1",
		Facts: &filing.SnapshotFacts{
			ParentState:     "active",
			ParentRevision:  1,
			DetailsVersion:  3,
			TaxType:         "vat",
			State:           "active",
			EffectiveStart:  "2026-12-15",
			Frequency:       "monthly",
			Revision:        4,
			FIN:             "FIN-1",
			BranchReference: "branch-1",
			Dormant:         false,
			Exempt:          false,
		},
	}
}

type storedView struct {
	taxpayer, tin, taxType, branch, fin, office, segment, owner string
	parentState, state                                          string
	effectiveStart, effectiveEnd, frequency, yearEnd            string
	dormant, exempt                                             bool
	detailsVersion, sourceRevision, revision                    int
	cutoff                                                      time.Time
	viewState                                                   string
}

func readStoredView(t *testing.T, st *store.Store, ref string) storedView {
	t.Helper()
	var v storedView
	err := st.QueryRow(t.Context(),
		`SELECT taxpayer_reference, tin, tax_type, branch_reference, fin, office, segment,
		        owner_principal, parent_state, state, effective_start, effective_end,
		        frequency, fiscal_year_end, dormant, exempt, details_version,
		        source_revision, snapshot_cutoff, view_state, revision
		 FROM registration_view WHERE registration_reference = $1`, ref).
		Scan(&v.taxpayer, &v.tin, &v.taxType, &v.branch, &v.fin, &v.office, &v.segment,
			&v.owner, &v.parentState, &v.state, &v.effectiveStart, &v.effectiveEnd,
			&v.frequency, &v.yearEnd, &v.dormant, &v.exempt, &v.detailsVersion,
			&v.sourceRevision, &v.cutoff, &v.viewState, &v.revision)
	if err != nil {
		t.Fatalf("read stored registration view %s: %v", ref, err)
	}
	return v
}

func TestF1bRegistrationViewReadyFromSnapshot(t *testing.T) {
	t.Parallel()
	reader := &fakeSnapshotReader{responses: map[string]snapshotResponse{
		"typereg-1": {snapshot: monthlySnapshot("typereg-1")},
	}}
	receiver, st := newTestViewReceiver(t, reader)
	event := viewStartEvent(t, "evt-start-1", "typereg-1")
	if err := receiver.Receive(t.Context(), filing.Destination, event); err != nil {
		t.Fatalf("receive start event: %v", err)
	}
	view := readStoredView(t, st, "typereg-1")
	if view.taxpayer != "taxpayer-1" || view.tin != "000000001" || view.taxType != "vat" ||
		view.branch != "branch-1" || view.fin != "FIN-1" || view.office != "B" ||
		view.segment != "large" || view.owner != "principal-owner" ||
		view.parentState != "active" || view.state != "active" ||
		view.effectiveStart != "2026-12-15" || view.effectiveEnd != "" ||
		view.frequency != "monthly" || view.yearEnd != "12-31" ||
		view.dormant || view.exempt || view.detailsVersion != 3 ||
		view.sourceRevision != 4 || !view.cutoff.Equal(inboxInstant) ||
		view.viewState != filing.ViewReady || view.revision != 1 {
		t.Fatalf("stored view = %+v", view)
	}
	assertFactCount(t, st, "typereg-1", 5)
	assertFactKinds(t, st, "typereg-1", []string{
		filing.FactState, filing.FactFrequency, filing.FactYearEnd,
		filing.FactExemption, filing.FactAssignment,
	})
	var party string
	if err := st.QueryRow(t.Context(),
		`SELECT value->>'party_reference' FROM registration_view_fact
		 WHERE registration_reference = $1 AND kind = $2`, "typereg-1", filing.FactAssignment).Scan(&party); err != nil || party != "party-1" {
		t.Fatalf("assignment fact party reference = %q, %v", party, err)
	}
	if _, err := st.Exec(t.Context(),
		`UPDATE registration_view_fact SET value = '{}'::jsonb WHERE registration_reference = $1`, "typereg-1"); err == nil {
		t.Fatal("registration_view_fact accepted update")
	}
	if _, err := st.Exec(t.Context(),
		`DELETE FROM registration_view_fact WHERE registration_reference = $1`, "typereg-1"); err == nil {
		t.Fatal("registration_view_fact accepted delete")
	}
	assertFactCount(t, st, "typereg-1", 5)

	if err := receiver.Receive(t.Context(), filing.Destination, event); err != nil {
		t.Fatalf("redeliver start event: %v", err)
	}
	if got := readStoredView(t, st, "typereg-1"); got.revision != 1 {
		t.Fatalf("view revision after redelivery = %d, want 1", got.revision)
	}
	assertFactCount(t, st, "typereg-1", 5)
}

func assertFactCount(t *testing.T, st *store.Store, ref string, want int) {
	t.Helper()
	var count int
	if err := st.QueryRow(t.Context(),
		`SELECT count(*) FROM registration_view_fact WHERE registration_reference = $1`, ref).Scan(&count); err != nil {
		t.Fatalf("count registration facts for %s: %v", ref, err)
	}
	if count != want {
		t.Fatalf("registration facts for %s = %d, want %d", ref, count, want)
	}
}

func assertFactKinds(t *testing.T, st *store.Store, ref string, want []string) {
	t.Helper()
	rows, err := st.Query(t.Context(),
		`SELECT kind FROM registration_view_fact WHERE registration_reference = $1 ORDER BY id`, ref)
	if err != nil {
		t.Fatalf("query fact kinds for %s: %v", ref, err)
	}
	defer rows.Close()
	var got []string
	for rows.Next() {
		var kind string
		if err := rows.Scan(&kind); err != nil {
			t.Fatalf("scan fact kind: %v", err)
		}
		got = append(got, kind)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("iterate fact kinds: %v", err)
	}
	if len(got) != len(want) {
		t.Fatalf("fact kinds for %s = %v, want %v", ref, got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("fact kinds for %s = %v, want %v", ref, got, want)
		}
	}
}

func TestF1bMissingEvidenceStaysBootstrapping(t *testing.T) {
	t.Parallel()
	reader := &fakeSnapshotReader{responses: map[string]snapshotResponse{
		"typereg-1": {snapshot: filing.Snapshot{
			RegistrationReference: "typereg-1", Date: "2026-12-15", Cutoff: inboxInstant,
			Eligibility: filing.SnapshotMissingEvidence,
		}},
	}}
	receiver, st := newTestViewReceiver(t, reader)
	if err := receiver.Receive(t.Context(), filing.Destination,
		viewStartEvent(t, "evt-start-1", "typereg-1")); err != nil {
		t.Fatalf("receive start event: %v", err)
	}
	view := readStoredView(t, st, "typereg-1")
	if view.viewState != filing.ViewBootstrapping || view.revision != 1 {
		t.Fatalf("missing-evidence view = %+v, want bootstrapping revision 1", view)
	}
	assertFactCount(t, st, "typereg-1", 0)
}

func TestF1bBufferedChangeDuringSnapshotLoadAppliesOnce(t *testing.T) {
	t.Parallel()
	reader := &fakeSnapshotReader{
		responses: map[string]snapshotResponse{"typereg-1": {snapshot: monthlySnapshot("typereg-1")}},
		first:     1, started: make(chan struct{}), release: make(chan struct{}),
	}
	receiver, st := newTestViewReceiver(t, reader)
	startErr := make(chan error, 1)
	go func() {
		startErr <- receiver.Receive(t.Context(), filing.Destination,
			viewStartEvent(t, "evt-start-1", "typereg-1"))
	}()
	select {
	case <-reader.started:
	case <-time.After(2 * time.Second):
		t.Fatal("snapshot read did not start")
	}
	bound := boundEvent(t, "evt-bound-1", map[string]any{"actor": "principal-new"})
	if err := receiver.Receive(t.Context(), filing.Destination, bound); err != nil {
		t.Fatalf("buffered account_bound delivery: %v", err)
	}
	close(reader.release)
	if err := <-startErr; err != nil {
		t.Fatalf("start event receive: %v", err)
	}
	view := readStoredView(t, st, "typereg-1")
	if view.viewState != filing.ViewReady || view.owner != "principal-new" || view.revision != 2 {
		t.Fatalf("buffered view = %+v, want ready owner principal-new at revision 2", view)
	}
	if reader.calls != 1 {
		t.Fatalf("snapshot reads = %d, want 1", reader.calls)
	}
	var inboxRows int
	if err := st.QueryRow(t.Context(), `SELECT count(*) FROM inbox_event`).Scan(&inboxRows); err != nil || inboxRows != 2 {
		t.Fatalf("inbox_event rows = %d, %v, want 2", inboxRows, err)
	}
	if got := countFactsByKind(t, st, "typereg-1", filing.FactAssignment); got != 2 {
		t.Fatalf("assignment facts = %d, want snapshot and owner change", got)
	}
	if err := receiver.Receive(t.Context(), filing.Destination, bound); err != nil {
		t.Fatalf("redeliver account_bound: %v", err)
	}
	if got := readStoredView(t, st, "typereg-1"); got.revision != 2 || got.owner != "principal-new" {
		t.Fatalf("view after redelivery = %+v, want unchanged", got)
	}
	if got := countFactsByKind(t, st, "typereg-1", filing.FactAssignment); got != 2 {
		t.Fatalf("assignment facts after redelivery = %d, want 2", got)
	}
}

func countFactsByKind(t *testing.T, st *store.Store, ref, kind string) int {
	t.Helper()
	var count int
	if err := st.QueryRow(t.Context(),
		`SELECT count(*) FROM registration_view_fact WHERE registration_reference = $1 AND kind = $2`,
		ref, kind).Scan(&count); err != nil {
		t.Fatalf("count %s facts for %s: %v", kind, ref, err)
	}
	return count
}

func TestF1bAccountBoundUpdatesViewsAndIgnoresUnknown(t *testing.T) {
	t.Parallel()
	reader := &fakeSnapshotReader{responses: map[string]snapshotResponse{
		"typereg-1": {snapshot: monthlySnapshot("typereg-1")},
		"typereg-2": {snapshot: monthlySnapshot("typereg-2")},
	}}
	receiver, st := newTestViewReceiver(t, reader)
	for _, ref := range []string{"typereg-1", "typereg-2"} {
		if err := receiver.Receive(t.Context(), filing.Destination,
			viewStartEvent(t, "evt-start-"+ref, ref)); err != nil {
			t.Fatalf("receive start %s: %v", ref, err)
		}
	}
	byTaxpayer := boundEvent(t, "evt-bound-taxpayer", map[string]any{
		"taxpayer_reference": "taxpayer-1", "actor": "principal-two",
	})
	if err := receiver.Receive(t.Context(), filing.Destination, byTaxpayer); err != nil {
		t.Fatalf("receive taxpayer account_bound: %v", err)
	}
	for _, ref := range []string{"typereg-1", "typereg-2"} {
		if got := readStoredView(t, st, ref); got.owner != "principal-two" {
			t.Fatalf("owner for %s = %q, want principal-two", ref, got.owner)
		}
		assertFactCount(t, st, ref, 6)
		if got := countFactsByKind(t, st, ref, filing.FactAssignment); got != 2 {
			t.Fatalf("assignment facts for %s = %d, want 2", ref, got)
		}
	}
	unknown := boundEvent(t, "evt-bound-unknown", map[string]any{
		"target": "party-unknown", "actor": "principal-three",
		"changed_fields": []string{"owner"},
	})
	if err := receiver.Receive(t.Context(), filing.Destination, unknown); err != nil {
		t.Fatalf("receive unknown account_bound: %v", err)
	}
	for _, ref := range []string{"typereg-1", "typereg-2"} {
		if got := readStoredView(t, st, ref); got.owner != "principal-two" {
			t.Fatalf("owner for %s after unknown binding = %q, want principal-two", ref, got.owner)
		}
	}
}

func TestF1bSnapshotFailureRollsBackInboxRecord(t *testing.T) {
	t.Parallel()
	reader := &fakeSnapshotReader{responses: map[string]snapshotResponse{
		"typereg-1": {err: errors.New("snapshot unavailable")},
	}}
	receiver, st := newTestViewReceiver(t, reader)
	err := receiver.Receive(t.Context(), filing.Destination, viewStartEvent(t, "evt-start-1", "typereg-1"))
	if err == nil {
		t.Fatal("Receive with failing snapshot = nil")
	}
	var inboxRows, viewRows int
	if qerr := st.QueryRow(t.Context(), `SELECT count(*) FROM inbox_event`).Scan(&inboxRows); qerr != nil {
		t.Fatalf("count inbox rows: %v", qerr)
	}
	if qerr := st.QueryRow(t.Context(), `SELECT count(*) FROM registration_view`).Scan(&viewRows); qerr != nil {
		t.Fatalf("count view rows: %v", qerr)
	}
	if inboxRows != 0 || viewRows != 0 {
		t.Fatalf("after failed snapshot inbox=%d view=%d, want both 0", inboxRows, viewRows)
	}
	mismatch := &fakeSnapshotReader{responses: map[string]snapshotResponse{
		"typereg-1": {snapshot: monthlySnapshot("other")},
	}}
	receiver, st = newTestViewReceiver(t, mismatch)
	if err := receiver.Receive(t.Context(), filing.Destination,
		viewStartEvent(t, "evt-start-mismatch", "typereg-1")); err == nil {
		t.Fatal("Receive with mismatched snapshot = nil")
	}
	if err := st.QueryRow(t.Context(), `SELECT count(*) FROM inbox_event`).Scan(&inboxRows); err != nil || inboxRows != 0 {
		t.Fatalf("inbox rows after mismatch = %d, %v", inboxRows, err)
	}
}

func TestF1bMalformedBufferedEventRefusedBeforeBuffering(t *testing.T) {
	t.Parallel()
	reader := &fakeSnapshotReader{
		responses: map[string]snapshotResponse{"typereg-1": {snapshot: monthlySnapshot("typereg-1")}},
		first:     1, started: make(chan struct{}), release: make(chan struct{}),
	}
	receiver, st := newTestViewReceiver(t, reader)
	startErr := make(chan error, 1)
	go func() {
		startErr <- receiver.Receive(t.Context(), filing.Destination,
			viewStartEvent(t, "evt-start-1", "typereg-1"))
	}()
	<-reader.started
	bad := boundEvent(t, "evt-bad", map[string]any{"actor": "principal-new"})
	bad.Data = json.RawMessage(`{"schema_id":"TransitionData","schema_version":99}`)
	if err := receiver.Receive(t.Context(), filing.Destination, bad); err == nil {
		t.Fatal("malformed buffered event = nil")
	}
	close(reader.release)
	if err := <-startErr; err != nil {
		t.Fatalf("start receive: %v", err)
	}
	var inboxRows int
	if err := st.QueryRow(t.Context(), `SELECT count(*) FROM inbox_event`).Scan(&inboxRows); err != nil || inboxRows != 1 {
		t.Fatalf("inbox rows after malformed buffered event = %d, %v, want 1", inboxRows, err)
	}
}

func viewActivationEvent(t *testing.T, id, registration string) filing.Event {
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

func viewDetailsEvent(t *testing.T, id, registration string) filing.Event {
	t.Helper()
	payload := validInboxPayload(filing.EventTypeDetailsApproved, map[string]any{
		"registration_reference": registration, "ordering_key": registration,
		"detail_change": map[string]any{
			"effective_date": "2026-12-15", "version": 2, "corrects_version": 1,
		},
	})
	return filing.Event{
		ID: id, Source: "urn:civiclevy:registry", Type: filing.EventTypeDetailsApproved,
		Subject: registration, Time: inboxInstant, Data: inboxPayload(t, payload),
	}
}

func TestF1bRefreshesViewOnActivationAndChangedSnapshot(t *testing.T) {
	t.Parallel()
	reader := &fakeSnapshotReader{responses: map[string]snapshotResponse{
		"typereg-1": {snapshot: monthlySnapshot("typereg-1")},
	}}
	receiver, st := newTestViewReceiver(t, reader)
	if err := receiver.Receive(t.Context(), filing.Destination,
		viewStartEvent(t, "evt-start-1", "typereg-1")); err != nil {
		t.Fatalf("receive start: %v", err)
	}
	if err := receiver.Receive(t.Context(), filing.Destination,
		viewActivationEvent(t, "evt-activate-1", "typereg-1")); err != nil {
		t.Fatalf("receive activation with unchanged snapshot: %v", err)
	}
	if got := readStoredView(t, st, "typereg-1"); got.revision != 1 || got.frequency != "monthly" {
		t.Fatalf("view after unchanged refresh = %+v, want revision 1", got)
	}
	assertFactCount(t, st, "typereg-1", 5)

	updated := monthlySnapshot("typereg-1")
	updated.Cutoff = inboxInstant.Add(time.Minute)
	updated.Office = "C"
	updated.Segment = "small"
	updated.OwnerPrincipal = "principal-next"
	updated.Facts.Frequency = "quarterly"
	updated.Facts.Dormant = true
	updated.Facts.DetailsVersion = 5
	updated.Facts.Revision = 6
	reader.mu.Lock()
	reader.responses["typereg-1"] = snapshotResponse{snapshot: updated}
	reader.mu.Unlock()
	if err := receiver.Receive(t.Context(), filing.Destination,
		viewStartEvent(t, "evt-start-2", "typereg-1")); err != nil {
		t.Fatalf("receive changed snapshot: %v", err)
	}
	view := readStoredView(t, st, "typereg-1")
	if view.revision != 2 || view.office != "C" || view.segment != "small" ||
		view.owner != "principal-next" || view.frequency != "quarterly" ||
		!view.dormant || view.detailsVersion != 5 || view.sourceRevision != 6 ||
		!view.cutoff.Equal(inboxInstant.Add(time.Minute)) {
		t.Fatalf("view after changed refresh = %+v", view)
	}
	if got := countFactsByKind(t, st, "typereg-1", filing.FactFrequency); got != 2 {
		t.Fatalf("frequency facts = %d, want superseded pair", got)
	}
	assertLatestFactSupersedes(t, st, "typereg-1", filing.FactFrequency)
	if got := countFactsByKind(t, st, "typereg-1", filing.FactAssignment); got != 2 {
		t.Fatalf("assignment facts after refresh = %d, want 2", got)
	}
}

func assertLatestFactSupersedes(t *testing.T, st *store.Store, ref, kind string) {
	t.Helper()
	var supersedes int64
	err := st.QueryRow(t.Context(),
		`SELECT supersedes FROM registration_view_fact
		 WHERE registration_reference = $1 AND kind = $2 ORDER BY id DESC LIMIT 1`,
		ref, kind).Scan(&supersedes)
	if err != nil || supersedes == 0 {
		t.Fatalf("latest %s fact supersedes = %d, %v", kind, supersedes, err)
	}
}

func TestF1bReadyViewHandlesDetailsOwnerEventsAndMissingSnapshot(t *testing.T) {
	t.Parallel()
	reader := &fakeSnapshotReader{responses: map[string]snapshotResponse{
		"typereg-1": {snapshot: monthlySnapshot("typereg-1")},
	}}
	receiver, st := newTestViewReceiver(t, reader)
	if err := receiver.Receive(t.Context(), filing.Destination,
		viewStartEvent(t, "evt-start-1", "typereg-1")); err != nil {
		t.Fatalf("receive start: %v", err)
	}
	if err := receiver.Receive(t.Context(), filing.Destination,
		viewDetailsEvent(t, "evt-details-1", "typereg-1")); err != nil {
		t.Fatalf("receive details approved: %v", err)
	}
	if got := readStoredView(t, st, "typereg-1"); got.revision != 1 || got.owner != "principal-owner" {
		t.Fatalf("details event changed view = %+v", got)
	}

	noOwner := boundEvent(t, "evt-bound-no-owner", map[string]any{"target": "party-1"})
	if err := receiver.Receive(t.Context(), filing.Destination, noOwner); err != nil {
		t.Fatalf("receive ownerless account_bound: %v", err)
	}
	sameOwner := boundEvent(t, "evt-bound-same-owner", map[string]any{
		"target": "party-1", "actor": "principal-owner",
	})
	if err := receiver.Receive(t.Context(), filing.Destination, sameOwner); err != nil {
		t.Fatalf("receive same-owner account_bound: %v", err)
	}
	dated := boundEvent(t, "evt-bound-dated", map[string]any{
		"target": "party-1", "actor": "principal-final", "effective_date": "2026-12-20",
	})
	if err := receiver.Receive(t.Context(), filing.Destination, dated); err != nil {
		t.Fatalf("receive dated account_bound: %v", err)
	}
	view := readStoredView(t, st, "typereg-1")
	if view.owner != "principal-final" || view.revision != 2 {
		t.Fatalf("view after dated account_bound = %+v", view)
	}
	var effectiveFrom string
	if err := st.QueryRow(t.Context(),
		`SELECT effective_from FROM registration_view_fact
		 WHERE registration_reference = $1 AND kind = $2 ORDER BY id DESC LIMIT 1`,
		"typereg-1", filing.FactAssignment).Scan(&effectiveFrom); err != nil || effectiveFrom != "2026-12-20" {
		t.Fatalf("dated assignment fact effective_from = %q, %v", effectiveFrom, err)
	}

	missing := filing.Snapshot{
		RegistrationReference: "typereg-1", Date: "2026-12-15",
		Cutoff: inboxInstant.Add(2 * time.Minute), Eligibility: filing.SnapshotMissingEvidence,
	}
	reader.mu.Lock()
	reader.responses["typereg-1"] = snapshotResponse{snapshot: missing}
	reader.mu.Unlock()
	if err := receiver.Receive(t.Context(), filing.Destination,
		viewActivationEvent(t, "evt-activate-missing", "typereg-1")); err != nil {
		t.Fatalf("receive missing snapshot on ready view: %v", err)
	}
	if got := readStoredView(t, st, "typereg-1"); got.viewState != filing.ViewReady || got.revision != 2 {
		t.Fatalf("missing snapshot changed ready view = %+v", got)
	}
}

func TestF1bMissingEvidenceBootstrappingRepeatsAndAccountBoundWithoutFact(t *testing.T) {
	t.Parallel()
	reader := &fakeSnapshotReader{responses: map[string]snapshotResponse{
		"typereg-1": {snapshot: filing.Snapshot{
			RegistrationReference: "typereg-1", Date: "2026-12-15", Cutoff: inboxInstant,
			Eligibility: filing.SnapshotMissingEvidence,
		}},
	}}
	receiver, st := newTestViewReceiver(t, reader)
	if err := receiver.Receive(t.Context(), filing.Destination,
		viewStartEvent(t, "evt-start-1", "typereg-1")); err != nil {
		t.Fatalf("receive start: %v", err)
	}
	reader.mu.Lock()
	reader.responses["typereg-1"] = snapshotResponse{snapshot: filing.Snapshot{
		RegistrationReference: "typereg-1", Date: "2026-12-15",
		Cutoff: inboxInstant.Add(time.Minute), Eligibility: filing.SnapshotMissingEvidence,
	}}
	reader.mu.Unlock()
	if err := receiver.Receive(t.Context(), filing.Destination,
		viewActivationEvent(t, "evt-activate-1", "typereg-1")); err != nil {
		t.Fatalf("receive activation: %v", err)
	}
	view := readStoredView(t, st, "typereg-1")
	if view.viewState != filing.ViewBootstrapping || view.revision != 2 || !view.cutoff.Equal(inboxInstant.Add(time.Minute)) {
		t.Fatalf("repeated bootstrapping view = %+v", view)
	}
	assertFactCount(t, st, "typereg-1", 0)

	byRegistration := boundEvent(t, "evt-bound-registration", map[string]any{
		"registration_reference": "typereg-1",
		"actor":                  "principal-new",
	})
	if err := receiver.Receive(t.Context(), filing.Destination, byRegistration); err != nil {
		t.Fatalf("receive account_bound on bootstrapping view: %v", err)
	}
	view = readStoredView(t, st, "typereg-1")
	if view.owner != "principal-new" || view.viewState != filing.ViewBootstrapping || view.revision != 3 {
		t.Fatalf("bootstrapping view after account_bound = %+v", view)
	}
	if got := countFactsByKind(t, st, "typereg-1", filing.FactAssignment); got != 1 {
		t.Fatalf("assignment facts on bootstrapping view = %d, want 1", got)
	}
}

func TestF1bProjectorDefaultsAndAccountBoundWithoutTargetChangesNothing(t *testing.T) {
	t.Parallel()
	if filing.NewViewProjector(nil, nil) == nil {
		t.Fatal("NewViewProjector(nil, nil) = nil")
	}
	reader := &fakeSnapshotReader{responses: map[string]snapshotResponse{
		"typereg-1": {snapshot: monthlySnapshot("typereg-1")},
	}}
	receiver, st := newTestViewReceiver(t, reader)
	if err := receiver.Receive(t.Context(), filing.Destination,
		viewStartEvent(t, "evt-start-1", "typereg-1")); err != nil {
		t.Fatalf("receive start: %v", err)
	}
	unknown := boundEvent(t, "evt-bound-unknown-owner", map[string]any{
		"target": "party-unknown", "actor": "principal-unknown",
	})
	if err := receiver.Receive(t.Context(), filing.Destination, unknown); err != nil {
		t.Fatalf("receive unknown party account_bound: %v", err)
	}
	if got := readStoredView(t, st, "typereg-1"); got.owner != "principal-owner" || got.revision != 1 {
		t.Fatalf("view after unknown account_bound = %+v", got)
	}
}
