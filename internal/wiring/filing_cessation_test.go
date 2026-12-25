package wiring

import (
	"fmt"
	"log/slog"
	"strings"
	"testing"

	"github.com/mtjikuzu/civiclevy/internal/delivery"
	"github.com/mtjikuzu/civiclevy/internal/filing"
	"github.com/mtjikuzu/civiclevy/internal/store/storetest"
)

func TestFilingInboxReceivesStatusProposedFacts(t *testing.T) {
	t.Parallel()
	_, registry, filingStore := openModuleStores(t)
	dispatcher := buildFilingDispatcher(t, registry, filingStore, nil)
	events := []struct {
		eventType, action string
		data              map[string]any
	}{
		{filing.EventTypeTypeStatusProposed, "type_status_proposed", map[string]any{
			"registration_reference": "typereg-status", "taxpayer_reference": "taxpayer-status",
		}},
		{filing.EventTypeTaxpayerStatusProposed, "taxpayer_status_proposed", map[string]any{
			"taxpayer_reference": "taxpayer-status",
		}},
		{filing.EventTypeTypeStatusRejected, "type_status_rejected", map[string]any{
			"registration_reference": "typereg-status", "taxpayer_reference": "taxpayer-status",
		}},
		{filing.EventTypeTypeStatusCancelled, "type_status_cancelled", map[string]any{
			"registration_reference": "typereg-status", "taxpayer_reference": "taxpayer-status",
		}},
		{filing.EventTypeTaxpayerStatusRejected, "taxpayer_status_rejected", map[string]any{
			"taxpayer_reference": "taxpayer-status",
		}},
		{filing.EventTypeTaxpayerStatusWithdrawn, "taxpayer_status_withdrawn", map[string]any{
			"taxpayer_reference": "taxpayer-status",
		}},
	}
	ids := make([]string, 0, len(events))
	for i, item := range events {
		data := map[string]any{
			"schema_id": "TransitionData", "schema_version": 1,
			"action": item.action, "target": "typereg-status", "target_kind": "type-registration",
			"revision": 2, "previous_state": "active", "next_state": "active",
			"changed_fields": []string{}, "effective_date": "2026-09-18",
		}
		for key, value := range item.data {
			data[key] = value
		}
		id := fmt.Sprintf("evt-filing-status-%d", i)
		ids = append(ids, id)
		insertRawRegistryEvent(t, registry, rawRegistryEvent{
			ID: id, Type: item.eventType, Subject: fmt.Sprintf("status-subject-%d", i), Data: data,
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
		t.Fatalf("inbox rows after status facts = %d, want %d", got, len(events))
	}
}

func TestBuildRefusesFilingFinalReturnMismatch(t *testing.T) {
	t.Parallel()
	st := storetest.New(t)
	c, pack := wiringPack(t)
	pack.Filing.FinalReturn.DueIntervalDays = 14
	services, err := Build(st, pack, c, func(string) string { return "" }, slog.New(slog.DiscardHandler))
	if err == nil || services != nil ||
		!strings.Contains(err.Error(), "filing.finalReturn.dueIntervalDays") {
		t.Fatalf("Build with mismatched final return interval = %+v, %v", services, err)
	}
}
