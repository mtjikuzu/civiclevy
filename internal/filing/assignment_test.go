package filing_test

import (
	"context"
	"encoding/json"
	"fmt"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/auth"
	"github.com/mtjikuzu/civiclevy/internal/clock"
	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/filing"
	"github.com/mtjikuzu/civiclevy/internal/store"
	"github.com/mtjikuzu/civiclevy/internal/testpack"
)

var assignmentActions = map[string]string{
	filing.EventTypeOfficeAssigned:         "office_assigned",
	filing.EventTypeTransferAccepted:       "transfer_accepted",
	filing.EventTypeSegmentationRecorded:   "segmentation_recorded",
	filing.EventTypeAnnualSegmentation:     "annual_segmentation",
	filing.EventTypeTransferSegmentChanged: "transfer_segment_changed",
}

func assignmentEvent(t *testing.T, id, eventType string, fields map[string]any) filing.Event {
	t.Helper()
	payload := map[string]any{
		"schema_id": "TransitionData", "schema_version": 1,
		"action": assignmentActions[eventType], "target": "party-1",
		"target_kind": "party", "revision": 1,
		"previous_state": "A", "next_state": "B",
		"changed_fields":     []string{"office", "service_group"},
		"taxpayer_reference": "taxpayer-1",
		"effective_date":     "2027-01-15",
	}
	for key, value := range fields {
		payload[key] = value
	}
	raw, err := json.Marshal(payload)
	if err != nil {
		t.Fatalf("encode assignment event: %v", err)
	}
	return filing.Event{
		ID: id, Source: "urn:civiclevy:registry", Type: eventType,
		Subject: "party-1", Time: inboxInstant, Data: raw,
	}
}

type assignmentSnapshotState struct {
	rev      int
	office   string
	segment  string
	inbox    int
	facts    int
	latestID int64
}

func readAssignmentSnapshot(t *testing.T, st *store.Store) assignmentSnapshotState {
	t.Helper()
	const ref = "typereg-1"
	view := readStoredView(t, st, ref)
	var inbox, facts int
	if err := st.QueryRow(t.Context(),
		`SELECT count(*) FROM inbox_event`).Scan(&inbox); err != nil {
		t.Fatalf("count inbox events: %v", err)
	}
	if err := st.QueryRow(t.Context(),
		`SELECT count(*) FROM registration_view_fact WHERE registration_reference = $1`, ref).
		Scan(&facts); err != nil {
		t.Fatalf("count assignment facts: %v", err)
	}
	var latest int64
	if err := st.QueryRow(t.Context(),
		`SELECT COALESCE(max(id), 0) FROM registration_view_fact WHERE registration_reference = $1`, ref).
		Scan(&latest); err != nil {
		t.Fatalf("latest assignment fact: %v", err)
	}
	return assignmentSnapshotState{
		rev: view.revision, office: view.office, segment: view.segment,
		inbox: inbox, facts: facts, latestID: latest,
	}
}

func smallOfficeASnapshot(ref string) filing.Snapshot {
	snap := monthlySnapshot(ref)
	snap.Office = "A"
	snap.Segment = countrypack.SizeSmall
	return snap
}

func startAssignmentView(t *testing.T, reader *fakeSnapshotReader) (*filing.ViewReceiver, *store.Store) {
	t.Helper()
	const ref = "typereg-1"
	reader.mu.Lock()
	reader.responses[ref] = snapshotResponse{snapshot: smallOfficeASnapshot(ref)}
	reader.mu.Unlock()
	receiver, st := newTestViewReceiver(t, reader)
	if err := receiver.Receive(t.Context(), filing.Destination,
		viewStartEvent(t, "evt-start-"+ref, ref)); err != nil {
		t.Fatalf("start assignment view %s: %v", ref, err)
	}
	return receiver, st
}

func TestF3kOfficeTransferUpdatesViewAndStaffScope(t *testing.T) {
	t.Parallel()
	reader := &fakeSnapshotReader{responses: map[string]snapshotResponse{}}
	receiver, st := startAssignmentView(t, reader)
	assertInitialAssignmentView(t, st)

	event := assignmentEvent(t, "evt-transfer-1", filing.EventTypeOfficeAssigned, map[string]any{
		"office": "B", "segment": countrypack.SizeLarge,
		"previous_segment": countrypack.SizeSmall,
	})
	if err := receiver.Receive(t.Context(), filing.Destination, event); err != nil {
		t.Fatalf("receive office transfer: %v", err)
	}
	assertTransferredAssignmentView(t, st)
	assertTransferScope(t, st)

	if err := receiver.Receive(t.Context(), filing.Destination, event); err != nil {
		t.Fatalf("redeliver office transfer: %v", err)
	}
	if got := readAssignmentSnapshot(t, st); got.rev != 2 || got.facts != 6 || got.inbox != 2 {
		t.Fatalf("view after redelivery = %+v, want revision 2, 6 facts, 2 inbox rows", got)
	}
}

func assertInitialAssignmentView(t *testing.T, st *store.Store) {
	t.Helper()
	before := readAssignmentSnapshot(t, st)
	if before.office != "A" || before.segment != "small" || before.rev != 1 || before.facts != 5 {
		t.Fatalf("initial assignment view = %+v", before)
	}
}

func assertTransferredAssignmentView(t *testing.T, st *store.Store) {
	t.Helper()
	view := readStoredView(t, st, "typereg-1")
	if view.office != "B" || view.segment != countrypack.SizeLarge || view.revision != 2 {
		t.Fatalf("view after transfer = %+v", view)
	}
	if got := countFactsByKind(t, st, "typereg-1", filing.FactAssignment); got != 2 {
		t.Fatalf("assignment facts after transfer = %d, want 2", got)
	}
	var effectiveFrom string
	if err := st.QueryRow(t.Context(),
		`SELECT effective_from FROM registration_view_fact
		 WHERE registration_reference = $1 AND kind = $2 ORDER BY id DESC LIMIT 1`,
		"typereg-1", filing.FactAssignment).Scan(&effectiveFrom); err != nil || effectiveFrom != "2027-01-15" {
		t.Fatalf("transfer assignment effective_from = %q, %v", effectiveFrom, err)
	}
}

func assertTransferScope(t *testing.T, st *store.Store) {
	t.Helper()
	pack, err := testpack.Default(clock.NewFixedClock(inboxInstant))
	if err != nil {
		t.Fatalf("load default pack: %v", err)
	}
	checkerB := auth.Principal{
		ID: "checker-b", Roles: []auth.Role{auth.RoleChecker},
		Office: "B", Offices: []auth.Office{"B"},
		Segments: []string{countrypack.SizeLarge},
	}
	checkerA := auth.Principal{
		ID: "checker-a", Roles: []auth.Role{auth.RoleChecker},
		Office: "A", Offices: []auth.Office{"A"},
	}
	err = st.WithTx(t.Context(), func(ctx context.Context, tx pgx.Tx) error {
		assignment, err := filing.RegistrationAssignmentOn(ctx, tx, "typereg-1", "2027-01-20")
		if err != nil {
			return err
		}
		if assignment.Office != "B" || assignment.Segment != countrypack.SizeLarge {
			t.Fatalf("assignment on transfer day = %+v", assignment)
		}
		if !filing.StaffScopeAllows(checkerB, assignment, pack) {
			t.Fatal("checker at B cannot read the transferred obligations")
		}
		if filing.StaffScopeAllows(checkerA, assignment, pack) {
			t.Fatal("checker at A can still read the transferred obligations")
		}
		historical, err := filing.RegistrationAssignmentOn(ctx, tx, "typereg-1", "2026-01-01")
		if err != nil || historical.Office != "A" || historical.Segment != countrypack.SizeSmall {
			t.Fatalf("assignment before earliest fact = %+v, %v", historical, err)
		}
		if _, err := filing.RegistrationAssignmentOn(ctx, tx, "typereg-missing", "2027-01-20"); err == nil {
			t.Fatal("assignment for unknown registration = nil error")
		}
		if !filing.StaffScopeAllows(auth.Principal{
			Office: "B", Offices: []auth.Office{"B"},
			Segments: []string{countrypack.SizeLarge},
		}, assignment, nil) {
			t.Fatal("nil pack scope check refused matching assignment")
		}
		return nil
	})
	if err != nil {
		t.Fatalf("read transferred assignment: %v", err)
	}
}

func TestF3kAssignmentEventsUpdateAllFiveTypes(t *testing.T) {
	t.Parallel()
	reader := &fakeSnapshotReader{responses: map[string]snapshotResponse{}}
	receiver, st := newTestViewReceiver(t, reader)
	for i, eventType := range []string{
		filing.EventTypeOfficeAssigned,
		filing.EventTypeTransferAccepted,
		filing.EventTypeSegmentationRecorded,
		filing.EventTypeAnnualSegmentation,
		filing.EventTypeTransferSegmentChanged,
	} {
		ref := fmt.Sprintf("typereg-assign-%d", i)
		reader.mu.Lock()
		reader.responses[ref] = snapshotResponse{snapshot: smallOfficeASnapshot(ref)}
		reader.mu.Unlock()
		if err := receiver.Receive(t.Context(), filing.Destination, viewStartEvent(t, "evt-start-"+ref, ref)); err != nil {
			t.Fatalf("start %s view: %v", eventType, err)
		}
		fields := map[string]any{"registration_reference": ref}
		if eventType == filing.EventTypeOfficeAssigned || eventType == filing.EventTypeTransferAccepted {
			fields["office"] = "B"
			fields["segment"] = countrypack.SizeLarge
		} else {
			fields["segment"] = countrypack.SizeLarge
		}
		event := assignmentEvent(t, "evt-assign-"+ref, eventType, fields)
		if err := receiver.Receive(t.Context(), filing.Destination, event); err != nil {
			t.Fatalf("receive %s: %v", eventType, err)
		}
		view := readStoredView(t, st, ref)
		wantOffice := "B"
		if eventType == filing.EventTypeSegmentationRecorded || eventType == filing.EventTypeAnnualSegmentation || eventType == filing.EventTypeTransferSegmentChanged {
			wantOffice = "A"
		}
		if view.office != wantOffice || view.segment != countrypack.SizeLarge || view.revision != 2 {
			t.Fatalf("view after %s = %+v, want office %s segment large revision 2", eventType, view, wantOffice)
		}
		if got := countFactsByKind(t, st, ref, filing.FactAssignment); got != 2 {
			t.Fatalf("assignment facts after %s = %d, want 2", eventType, got)
		}
	}
}

func TestF3kOpenExtensionRequestVisibleToBothOffices(t *testing.T) {
	t.Parallel()
	reader := &fakeSnapshotReader{responses: map[string]snapshotResponse{}}
	receiver, st := startAssignmentView(t, reader)
	const proposedOffice = "A"
	if err := receiver.Receive(t.Context(), filing.Destination,
		assignmentEvent(t, "evt-transfer-1", filing.EventTypeTransferAccepted, map[string]any{
			"target": "transfer-1", "target_kind": "transfer-case",
			"office": "B", "segment": "large",
		})); err != nil {
		t.Fatalf("receive transfer acceptance: %v", err)
	}
	currentOffice := readStoredView(t, st, "typereg-1").office
	if currentOffice != "B" {
		t.Fatalf("current office after transfer = %q, want B", currentOffice)
	}
	if got := filing.RequestOffices(proposedOffice, currentOffice, true); len(got) != 2 ||
		got[0] != "A" || got[1] != "B" {
		t.Fatalf("open request offices = %v, want [A B]", got)
	}
	for _, office := range []string{"A", "B"} {
		if !filing.RequestInOfficeScope(proposedOffice, currentOffice, office, true) {
			t.Fatalf("office %s does not see the open request", office)
		}
		if !filing.RequestDecidableBy(proposedOffice, currentOffice, office, true) {
			t.Fatalf("office %s cannot decide the open request", office)
		}
	}
	if filing.RequestInOfficeScope(proposedOffice, currentOffice, "C", true) {
		t.Fatal("office C sees the open request")
	}
	if got := filing.RequestOffices(proposedOffice, currentOffice, false); len(got) != 1 || got[0] != "A" {
		t.Fatalf("decided request offices = %v, want [A]", got)
	}
	if filing.RequestInOfficeScope(proposedOffice, currentOffice, "B", false) {
		t.Fatal("office B still sees the decided request")
	}
	if filing.RequestDecidableBy(proposedOffice, currentOffice, "A", false) {
		t.Fatal("decided request remains decidable")
	}
}

func TestF3kSegmentChangeAppliesFromItsDay(t *testing.T) {
	t.Parallel()
	reader := &fakeSnapshotReader{responses: map[string]snapshotResponse{}}
	receiver, st := startAssignmentView(t, reader)
	if err := receiver.Receive(t.Context(), filing.Destination,
		assignmentEvent(t, "evt-segment-1", filing.EventTypeOfficeAssigned, map[string]any{
			"office": "A", "segment": countrypack.SizeLarge,
			"effective_date": "2027-01-15",
		})); err != nil {
		t.Fatalf("receive segment change: %v", err)
	}
	escalationDays := map[string]int{countrypack.SizeSmall: 90, countrypack.SizeLarge: 30}
	electronicRequired := map[string]bool{countrypack.SizeSmall: false, countrypack.SizeLarge: true}
	err := st.WithTx(t.Context(), func(ctx context.Context, tx pgx.Tx) error {
		for _, tc := range []struct {
			day              string
			segment          string
			escalation       int
			electronicFiling bool
		}{
			{"2027-01-14", countrypack.SizeSmall, 90, false},
			{"2027-01-15", countrypack.SizeLarge, 30, true},
			{"2027-02-01", countrypack.SizeLarge, 30, true},
		} {
			segment, err := filing.RegistrationSegmentOn(ctx, tx, "typereg-1", tc.day)
			if err != nil {
				return err
			}
			if segment != tc.segment || escalationDays[segment] != tc.escalation ||
				electronicRequired[segment] != tc.electronicFiling {
				t.Fatalf("segment rule on %s = %q (escalation %d, electronic %v), want %q (%d, %v)",
					tc.day, segment, escalationDays[segment], electronicRequired[segment],
					tc.segment, tc.escalation, tc.electronicFiling)
			}
		}
		return nil
	})
	if err != nil {
		t.Fatalf("resolve segment rules: %v", err)
	}
	if _, err := filing.RegistrationSegmentOn(t.Context(), nil, "typereg-1", "not-a-day"); err == nil {
		t.Fatal("segment lookup for invalid day = nil error")
	}
}

func TestF3kRefusedAssignmentLeavesSnapshotUnchanged(t *testing.T) {
	t.Parallel()
	reader := &fakeSnapshotReader{responses: map[string]snapshotResponse{}}
	receiver, st := startAssignmentView(t, reader)
	before := readAssignmentSnapshot(t, st)
	cases := []struct {
		name  string
		event filing.Event
	}{
		{"missing effective date", assignmentEvent(t, "evt-bad-date", filing.EventTypeOfficeAssigned, map[string]any{
			"office": "B", "segment": "large", "effective_date": "",
		})},
		{"missing office on assignment", assignmentEvent(t, "evt-bad-office", filing.EventTypeOfficeAssigned, map[string]any{
			"office": "", "segment": "large",
		})},
		{"missing segment on segmentation", assignmentEvent(t, "evt-bad-segment", filing.EventTypeSegmentationRecorded, map[string]any{
			"office": "A", "segment": "",
		})},
		{"neither office nor segment", assignmentEvent(t, "evt-bad-neither", filing.EventTypeAnnualSegmentation, map[string]any{
			"office": "", "segment": "",
		})},
		{"invalid day", assignmentEvent(t, "evt-bad-day", filing.EventTypeTransferSegmentChanged, map[string]any{
			"segment": "large", "effective_date": "15-01-2027",
		})},
	}
	for _, tc := range cases {
		if err := receiver.Receive(t.Context(), filing.Destination, tc.event); err == nil {
			t.Fatalf("%s: Receive = nil, want refusal", tc.name)
		}
		if got := readAssignmentSnapshot(t, st); got != before {
			t.Fatalf("%s: snapshot after refusal = %+v, want unchanged %+v", tc.name, got, before)
		}
	}
}

func TestF3kUnchangedAndUnknownAssignmentDoNothing(t *testing.T) {
	t.Parallel()
	reader := &fakeSnapshotReader{responses: map[string]snapshotResponse{}}
	receiver, st := startAssignmentView(t, reader)
	before := readAssignmentSnapshot(t, st)
	same := assignmentEvent(t, "evt-same", filing.EventTypeOfficeAssigned, map[string]any{
		"office": "A", "segment": "small",
	})
	if err := receiver.Receive(t.Context(), filing.Destination, same); err != nil {
		t.Fatalf("receive unchanged assignment: %v", err)
	}
	if got := readAssignmentSnapshot(t, st); got.rev != before.rev || got.office != before.office ||
		got.segment != before.segment || got.facts != before.facts {
		t.Fatalf("unchanged assignment changed view: before=%+v after=%+v", before, got)
	}
	unknown := assignmentEvent(t, "evt-unknown", filing.EventTypeOfficeAssigned, map[string]any{
		"target": "party-unknown", "taxpayer_reference": "", "office": "B", "segment": "large",
	})
	if err := receiver.Receive(t.Context(), filing.Destination, unknown); err != nil {
		t.Fatalf("receive unknown assignment: %v", err)
	}
	view := readStoredView(t, st, "typereg-1")
	if view.office != "A" || view.segment != "small" || view.revision != 1 {
		t.Fatalf("unknown assignment changed view = %+v", view)
	}
}

func TestF3kAssignmentEventOnViewWithoutPartyReference(t *testing.T) {
	t.Parallel()
	reader := &fakeSnapshotReader{responses: map[string]snapshotResponse{}}
	snap := smallOfficeASnapshot("typereg-1")
	snap.PartyReference = ""
	reader.responses["typereg-1"] = snapshotResponse{snapshot: snap}
	receiver, st := newTestViewReceiver(t, reader)
	if err := receiver.Receive(t.Context(), filing.Destination,
		viewStartEvent(t, "evt-start-1", "typereg-1")); err != nil {
		t.Fatalf("start view without party: %v", err)
	}
	event := assignmentEvent(t, "evt-transfer-1", filing.EventTypeOfficeAssigned, map[string]any{
		"registration_reference": "typereg-1",
		"taxpayer_reference":     "",
		"office":                 "B",
		"segment":                "large",
	})
	if err := receiver.Receive(t.Context(), filing.Destination, event); err != nil {
		t.Fatalf("receive assignment without party reference: %v", err)
	}
	if got := readStoredView(t, st, "typereg-1"); got.office != "B" || got.segment != "large" || got.revision != 2 {
		t.Fatalf("view after assignment without party = %+v", got)
	}
}
