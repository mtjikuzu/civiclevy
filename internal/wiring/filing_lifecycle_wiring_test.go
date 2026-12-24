package wiring

import (
	"fmt"
	"testing"

	"github.com/mtjikuzu/civiclevy/internal/delivery"
	"github.com/mtjikuzu/civiclevy/internal/filing"
)

func TestFilingInboxReceivesSuspensionAndResumptionFacts(t *testing.T) {
	t.Parallel()
	_, registry, filingStore := openModuleStores(t)
	dispatcher := buildFilingDispatcher(t, registry, filingStore, nil)
	events := []struct {
		eventType, action string
		extra             map[string]any
	}{
		{filing.EventTypeTypeRegistrationSuspended, "type_registration_suspended", map[string]any{
			"registration_reference": "typereg-lifecycle", "taxpayer_reference": "taxpayer-lifecycle",
		}},
		{filing.EventTypeSuspensionExecuted, "suspension_executed", map[string]any{
			"registration_reference": "typereg-lifecycle", "target": "suspcase-1",
		}},
		{filing.EventTypeTaxpayerSuspended, "taxpayer_suspended", map[string]any{
			"registration_reference": "", "taxpayer_reference": "taxpayer-lifecycle", "target": "taxpayer-lifecycle",
		}},
		{filing.EventTypeTaxpayerDormant, "taxpayer_dormant", map[string]any{
			"registration_reference": "", "taxpayer_reference": "taxpayer-lifecycle", "target": "taxpayer-lifecycle",
		}},
		{filing.EventTypeAccreditationStatusApproved, "accreditation_status_approved", map[string]any{
			"registration_reference": "", "taxpayer_reference": "taxpayer-lifecycle", "target": "taxpayer-lifecycle",
			"tax_type": "vat", "next_state": "active",
		}},
		{filing.EventTypeTypeRegistrationReactivated, "type_registration_reactivated", map[string]any{
			"registration_reference": "typereg-lifecycle", "taxpayer_reference": "taxpayer-lifecycle",
		}},
		{filing.EventTypeTaxpayerReactivated, "taxpayer_reactivated", map[string]any{
			"registration_reference": "", "taxpayer_reference": "taxpayer-lifecycle", "target": "taxpayer-lifecycle",
		}},
	}
	ids := make([]string, 0, len(events))
	for i, item := range events {
		data := map[string]any{
			"schema_id": "TransitionData", "schema_version": 1,
			"action": item.action, "target": "typereg-lifecycle", "target_kind": "type-registration",
			"revision": 2, "previous_state": "active", "next_state": "suspended",
			"changed_fields": []string{"state"}, "effective_date": "2026-08-10",
		}
		for key, value := range item.extra {
			if value == "" {
				delete(data, key)
				continue
			}
			data[key] = value
		}
		id := fmt.Sprintf("evt-filing-lifecycle-%d", i)
		ids = append(ids, id)
		insertRawRegistryEvent(t, registry, rawRegistryEvent{
			ID: id, Type: item.eventType, Subject: fmt.Sprintf("lifecycle-subject-%d", i), Data: data,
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
		t.Fatalf("inbox rows after lifecycle facts = %d, want %d", got, len(events))
	}
}
