package wiring

import (
	"testing"

	"github.com/mtjikuzu/civiclevy/internal/delivery"
	"github.com/mtjikuzu/civiclevy/internal/filing"
)

func TestFilingInboxReceivesFrequencyApprovalFact(t *testing.T) {
	t.Parallel()
	_, registry, filingStore := openModuleStores(t)
	dispatcher := buildFilingDispatcher(t, registry, filingStore, nil)
	data := map[string]any{
		"schema_id": "TransitionData", "schema_version": 1,
		"action": "frequency_approve", "target": "frequency-change-1",
		"target_kind": "frequency-change", "revision": 3,
		"previous_state": "commissioner_escalation", "next_state": "approved",
		"changed_fields":         []string{"state", "frequency"},
		"registration_reference": "typereg-frequency",
		"taxpayer_reference":     "taxpayer-frequency",
		"effective_date":         "2026-10-01",
		"filing_cadence":         "quarterly",
	}
	eventID := insertRawRegistryEvent(t, registry, rawRegistryEvent{
		ID: "evt-filing-frequency-1", Type: filing.EventTypeFrequencyApprove,
		Subject: "frequency-change-1", Data: data,
	})
	if _, err := dispatcher.DispatchDue(t.Context()); err != nil {
		t.Fatalf("DispatchDue: %v", err)
	}
	record, found, err := dispatcher.Delivery(t.Context(), filing.Destination, eventID)
	if err != nil || !found || record.State != delivery.StateAcknowledged {
		t.Fatalf("filing delivery %s = %+v found=%v err=%v", eventID, record, found, err)
	}
	if got := filingInboxRows(t, filingStore); got != 1 {
		t.Fatalf("inbox rows after frequency fact = %d, want 1", got)
	}
}
