package wiring

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/mtjikuzu/civiclevy/internal/filing"
	"github.com/mtjikuzu/civiclevy/internal/registration"
)

type f4bMandateSnapshotService struct {
	fakeSnapshotService
	snap  registration.MandateSnapshot
	all   []registration.MandateSnapshot
	error error
}

func (f *f4bMandateSnapshotService) MandateSnapshotForService(_ context.Context, requestID, ref string) (registration.MandateSnapshot, error) {
	f.request, f.ref = requestID, ref
	return f.snap, f.error
}

func (f *f4bMandateSnapshotService) MandateSnapshotsForService(context.Context, string) ([]registration.MandateSnapshot, error) {
	return f.all, f.error
}

func TestF4bFilingMandateSnapshotReaderTranslatesScope(t *testing.T) {
	t.Parallel()
	at := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	fake := &f4bMandateSnapshotService{
		snap: registration.MandateSnapshot{
			MandateReference: "mandate-1", ClientReference: "client-1",
			RepresentativeReference: "rep-1", RepresentativePrincipal: "principal-rep",
			Actions: []string{"file_vat_return"}, TaxTypes: []string{"vat"},
			ValidFrom: "2026-12-01", ValidUntil: "2027-12-01",
			State: "accepted", Revision: 2,
		},
		all: []registration.MandateSnapshot{{
			MandateReference: "mandate-1", ClientReference: "client-1",
			RepresentativeReference: "rep-1", RepresentativePrincipal: "principal-rep",
			Actions: []string{"read_obligations"}, TaxTypes: []string{"vat"},
			ValidFrom: "2026-12-01", ValidUntil: "2027-12-01",
			State: "accepted", EndedAt: &at, Revision: 3,
		}},
	}
	reader := filingSnapshotReader{svc: fake}
	got, err := reader.MandateSnapshot(t.Context(), "mandate-1")
	if err != nil {
		t.Fatalf("MandateSnapshot: %v", err)
	}
	if fake.request != "filing-mandate:mandate-1" || fake.ref != "mandate-1" {
		t.Fatalf("snapshot service call = %q/%q", fake.request, fake.ref)
	}
	if got.MandateReference != "mandate-1" || got.ClientReference != "client-1" ||
		got.RepresentativeReference != "rep-1" || got.RepresentativePrincipal != "principal-rep" ||
		got.ValidFrom != "2026-12-01" || got.ValidUntil != "2027-12-01" ||
		got.State != "accepted" || got.Revision != 2 ||
		len(got.Actions) != 1 || got.Actions[0] != "file_vat_return" ||
		len(got.TaxTypes) != 1 || got.TaxTypes[0] != "vat" {
		t.Fatalf("translated mandate snapshot = %+v", got)
	}
	all, err := reader.MandateSnapshots(t.Context())
	if err != nil || len(all) != 1 || all[0].Revision != 3 ||
		all[0].EndedAt == nil || !all[0].EndedAt.Equal(at) {
		t.Fatalf("translated mandate snapshots = %+v, %v", all, err)
	}
	failure := errors.New("mandate snapshot failed")
	fake.error = failure
	if _, err := reader.MandateSnapshot(t.Context(), "mandate-1"); !errors.Is(err, failure) {
		t.Fatalf("mandate snapshot error = %v, want sentinel", err)
	}
	if _, err := reader.MandateSnapshots(t.Context()); !errors.Is(err, failure) {
		t.Fatalf("mandate snapshots error = %v, want sentinel", err)
	}
	unsupported := filingSnapshotReader{svc: &fakeSnapshotService{}}
	if _, err := unsupported.MandateSnapshot(t.Context(), "mandate-1"); err == nil {
		t.Fatal("unsupported mandate snapshot service returned nil error")
	}
	if _, err := unsupported.MandateSnapshots(t.Context()); err == nil {
		t.Fatal("unsupported mandate snapshots service returned nil error")
	}
	if reader.pack != nil {
		t.Fatal("zero pack reader unexpectedly has a pack")
	}
}

func TestF4bFilingInboxReceivesMandateEventThroughGrantAndSubscription(t *testing.T) {
	t.Parallel()
	_, registry, filingStore := openModuleStores(t)
	dispatcher := buildFilingDispatcher(t, registry, filingStore, nil)
	eventID := insertRawRegistryEvent(t, registry, rawRegistryEvent{
		ID: "evt-filing-mandate-accepted", Type: filing.EventTypeMandateAccepted,
		Subject: "mandate-wire",
		Data: map[string]any{
			"schema_id": "TransitionData", "schema_version": 1,
			"action": "mandate_accepted", "target": "mandate-wire",
			"target_kind": "representative-mandate", "revision": 2,
			"previous_state": "offered", "next_state": "accepted",
			"changed_fields":           []string{"state"},
			"mandate_reference":        "mandate-wire",
			"client_reference":         "client-wire",
			"representative_reference": "rep-wire",
			"representative_principal": "principal-wire",
			"actions":                  []string{"file_vat_return"},
			"tax_types":                []string{"vat"},
			"valid_from":               "2026-12-01",
			"valid_until":              "2027-12-01",
			"state":                    "accepted",
		},
	})
	result, err := dispatcher.DispatchDue(t.Context())
	if err != nil {
		t.Fatalf("DispatchDue: %v", err)
	}
	letters, _ := dispatcher.ListDeadLetters(t.Context(), filing.Destination)
	if len(letters) > 0 {
		t.Fatalf("DispatchDue result=%+v dead letters=%+v", result, letters)
	}
	var state string
	if err := filingStore.QueryRow(t.Context(),
		`SELECT state FROM mandate_view WHERE mandate_reference = 'mandate-wire'`).Scan(&state); err != nil {
		var inbox int
		_ = filingStore.QueryRow(t.Context(), `SELECT count(*) FROM inbox_event`).Scan(&inbox)
		t.Fatalf("read mandate view: %v (result=%+v inbox=%d)", err, result, inbox)
	}
	if state != "accepted" {
		t.Fatalf("mandate view state = %q, want accepted", state)
	}
	var scopeRows int
	if err := filingStore.QueryRow(t.Context(),
		`SELECT count(*) FROM mandate_view_scope
		 WHERE mandate_reference = 'mandate-wire' AND action = 'file_return' AND tax_type = 'vat'`).
		Scan(&scopeRows); err != nil {
		t.Fatalf("read mandate scope: %v", err)
	}
	if scopeRows != 1 {
		t.Fatalf("legacy mandate scope rows = %d, want 1", scopeRows)
	}
	if _, found, err := dispatcher.Delivery(t.Context(), filing.Destination, eventID); err != nil || !found {
		t.Fatalf("mandate delivery found=%v err=%v", found, err)
	}
}
