package outbox

import (
	"strings"
	"testing"
	"time"

	"github.com/mtjikuzu/civiclevy/internal/store/storetest"
)

func TestE4iOwnerNoticeReferenceDerivesIndependentStableEventIDs(t *testing.T) {
	t.Parallel()
	s := storetest.NewRegistry(t)
	base := OwnerNotice{
		Request:            "typeregstat-e4i-1",
		Registration:       "typereg-e4i-1",
		Owner:              "principal-owner",
		TaxType:            "vat",
		Kind:               ActionDeregistrationReturnNotice,
		Reference:          "vat-2026-05",
		OutstandingPeriods: []string{"vat-2026-05"},
		Reason:             "unfiled_return",
		Purpose:            "deregistration_clearance",
		Actor:              "principal-service",
		Office:             "A",
		RequestID:          "req-e4i-outbox-1",
		Time:               outboxTime,
	}
	first, err := AppendOwnerNotice(t.Context(), s, base)
	if err != nil {
		t.Fatalf("AppendOwnerNotice first: %v", err)
	}
	if first.ID != OwnerNoticeEventIDFor(base.Request, base.Kind, base.Reference) ||
		first.ID == OwnerNoticeEventID(base.Request, base.Kind) {
		t.Fatalf("owner notice event id = %q, want reference-derived id", first.ID)
	}
	if first.Sequence != 5 || first.Subject != "type-status-request:"+base.Request+":vat-2026-05" ||
		first.Type != EventType(ActionDeregistrationReturnNotice) ||
		first.Data.CaseReference != base.Request ||
		first.Data.RequestReference != base.Request ||
		first.Data.BasisReference != "vat-2026-05" ||
		first.Data.IdempotencyKey != "vat-2026-05" ||
		first.Data.RegistrationReference != base.Registration ||
		first.Data.TaxType != "vat" ||
		len(first.Data.OutstandingPeriods) != 1 ||
		first.Data.OutstandingPeriods[0] != "vat-2026-05" {
		t.Fatalf("reference owner notice event = %+v", first)
	}
	repeat, err := AppendOwnerNotice(t.Context(), s, base)
	if err != nil || repeat.ID != first.ID {
		t.Fatalf("repeat owner notice = %+v/%v", repeat, err)
	}
	second := base
	second.Reference = "vat-2026-06"
	second.OutstandingPeriods = []string{"vat-2026-06"}
	other, err := AppendOwnerNotice(t.Context(), s, second)
	if err != nil {
		t.Fatalf("AppendOwnerNotice second: %v", err)
	}
	if other.ID == first.ID || other.Subject == first.Subject {
		t.Fatalf("second reference reused first event identity: %+v", other)
	}
	if got := len(readStoredEvents(t, s, first.Subject)); got != 1 {
		t.Fatalf("first reference stored events = %d, want 1", got)
	}
	if got := len(readStoredEvents(t, s, other.Subject)); got != 1 {
		t.Fatalf("second reference stored events = %d, want 1", got)
	}
	if OwnerNoticeEventIDFor(base.Request, base.Kind, "") != OwnerNoticeEventID(base.Request, base.Kind) {
		t.Fatal("empty reference must preserve the original owner notice event id")
	}
}

func TestE4iTaskEventRefundClearanceTypeAndPayload(t *testing.T) {
	t.Parallel()
	s := storetest.NewRegistry(t)
	deadline := outboxTime.Add(48 * time.Hour)
	task := TaskEvent{
		SchemaVersion:        TaskEventSchemaVersion,
		EventType:            RefundClearanceEventType,
		TaskID:               77,
		Destination:          TaskDestinationAccounting,
		IdempotencyKey:       "refund-clearance-key-1",
		OrderingKey:          "case:typeregstat-e4i-refund",
		CorrelationReference: "refund-ref-1",
		BasisReference:       "typeregstat-e4i-refund:vat",
		Payload: TaskPayload{
			CaseReference:      "typeregstat-e4i-refund",
			Action:             "refund",
			Deadline:           deadline,
			TaxType:            "vat",
			Registration:       "typereg-e4i-refund",
			ReturnReference:    "vat-2026-06",
			OwnerNoticeEventID: "notice-e4i",
			RefundReference:    "typeregstat-e4i-refund-refund-vat",
		},
		Time: outboxTime,
	}
	appended, err := AppendTaskEvent(t.Context(), s, task)
	if err != nil {
		t.Fatalf("AppendTaskEvent refund clearance: %v", err)
	}
	if appended.Type != RefundClearanceEventType ||
		appended.ID != TaskEventID(task.IdempotencyKey) ||
		appended.Data.Destination != TaskDestinationAccounting ||
		appended.Data.CorrelationReference != task.CorrelationReference ||
		appended.Data.BasisReference != task.BasisReference ||
		appended.Data.TaskPayload == nil {
		t.Fatalf("appended refund clearance event = %+v", appended)
	}
	read, err := ReadTaskEvent(appended)
	if err != nil {
		t.Fatalf("ReadTaskEvent refund clearance: %v", err)
	}
	if read.EventType != RefundClearanceEventType ||
		read.Destination != TaskDestinationAccounting ||
		read.Payload.TaxType != "vat" ||
		read.Payload.Registration != "typereg-e4i-refund" ||
		read.Payload.ReturnReference != "vat-2026-06" ||
		read.Payload.OwnerNoticeEventID != "notice-e4i" ||
		read.Payload.RefundReference != "typeregstat-e4i-refund-refund-vat" ||
		read.CorrelationReference != task.CorrelationReference ||
		read.BasisReference != task.BasisReference {
		t.Fatalf("read refund clearance task = %+v", read)
	}
	replay, err := AppendTaskEvent(t.Context(), s, task)
	if err != nil || replay.ID != appended.ID {
		t.Fatalf("replayed refund clearance event = %+v/%v", replay, err)
	}
	if got := len(readStoredEvents(t, s, task.OrderingKey)); got != 1 {
		t.Fatalf("refund clearance stored events = %d, want 1", got)
	}
	unsupported := task
	unsupported.EventType = "registry.tpn.unknown"
	unsupported.IdempotencyKey = "unsupported-task-event-type"
	_, err = AppendTaskEvent(t.Context(), s, unsupported)
	if err == nil || !strings.Contains(err.Error(), "unsupported task event type") {
		t.Fatalf("unsupported task event type error = %v", err)
	}
}
