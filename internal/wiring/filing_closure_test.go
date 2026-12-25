package wiring

import (
	"fmt"
	"testing"

	"github.com/mtjikuzu/civiclevy/internal/delivery"
	"github.com/mtjikuzu/civiclevy/internal/filing"
)

func TestFilingInboxReceivesTerminalClosureFacts(t *testing.T) {
	t.Parallel()
	_, registry, filingStore := openModuleStores(t)
	dispatcher := buildFilingDispatcher(t, registry, filingStore, nil)
	events := []struct {
		eventType, action, nextState, registration string
	}{
		{filing.EventTypeTypeRegistrationClosed, "type_registration_closed", "closed", "typereg-closed"},
		{filing.EventTypeTaxpayerDeregistered, "taxpayer_deregistered", "deregistered", ""},
		{filing.EventTypeTaxpayerDeceased, "taxpayer_deceased", "deceased", ""},
	}
	ids := make([]string, 0, len(events))
	for i, item := range events {
		subject := fmt.Sprintf("taxpayer-closed-%d", i)
		if item.registration != "" {
			subject = item.registration
		}
		data := map[string]any{
			"schema_id": "TransitionData", "schema_version": 1,
			"action": item.action, "target": subject, "target_kind": "taxpayer",
			"revision": 2, "previous_state": "active", "next_state": item.nextState,
			"changed_fields": []string{"state"}, "effective_date": "2026-09-30",
			"taxpayer_reference": subject,
		}
		if item.registration != "" {
			data["target"] = item.registration
			data["target_kind"] = "type-registration"
			data["registration_reference"] = item.registration
		}
		id := fmt.Sprintf("evt-filing-closure-%d", i)
		ids = append(ids, id)
		insertRawRegistryEvent(t, registry, rawRegistryEvent{
			ID: id, Type: item.eventType, Subject: subject, Data: data,
		})
	}
	if _, err := dispatcher.DispatchDue(t.Context()); err != nil {
		t.Fatalf("DispatchDue: %v", err)
	}
	for _, id := range ids {
		record, found, err := dispatcher.Delivery(t.Context(), filing.Destination, id)
		if err != nil || !found || record.State != delivery.StateAcknowledged {
			t.Fatalf("filing delivery %s = %+v found=%v err=%v", id, record, found, err)
		}
	}
	if got := filingInboxRows(t, filingStore); got != len(events) {
		t.Fatalf("inbox rows after closure facts = %d, want %d", got, len(events))
	}
}
