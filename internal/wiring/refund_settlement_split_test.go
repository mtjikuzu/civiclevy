package wiring

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/mtjikuzu/civiclevy/internal/clock"
	"github.com/mtjikuzu/civiclevy/internal/domain"
	"github.com/mtjikuzu/civiclevy/internal/outbox"
	paymentsmodule "github.com/mtjikuzu/civiclevy/internal/payments"
	"github.com/mtjikuzu/civiclevy/internal/registration"
	"github.com/mtjikuzu/civiclevy/internal/store"
)

type recordingClosureConsumer struct {
	events []outbox.Event
	err    error
}

func (r *recordingClosureConsumer) Consume(_ context.Context, event outbox.Event) error {
	r.events = append(r.events, event)
	return r.err
}

type recordingOutboxSender struct {
	destination string
	events      []outbox.Event
}

func (r *recordingOutboxSender) Send(_ context.Context, destination string, event outbox.Event) error {
	r.destination = destination
	r.events = append(r.events, event)
	return nil
}

func TestAccountingTaskSenderSplitsRefundClearanceFromOtherTasks(t *testing.T) {
	t.Parallel()
	router := &recordingOutboxSender{}
	consumer := &recordingClosureConsumer{}
	sender := accountingTaskSender{router: router, refunds: consumer}
	at := time.Date(2026, 12, 15, 12, 0, 0, 0, time.UTC)
	refund := outbox.Event{ID: "refund-event", Type: outbox.RefundClearanceEventType, Time: at}
	if err := sender.Send(t.Context(), outbox.TaskDestinationAccounting, refund); err != nil {
		t.Fatal(err)
	}
	if len(consumer.events) != 1 || consumer.events[0].ID != "refund-event" || len(router.events) != 0 {
		t.Fatalf("refund clearance routing = consumer %+v router %+v", consumer.events, router.events)
	}
	other := outbox.Event{ID: "task-event", Type: outbox.TaskEventType, Time: at}
	if err := sender.Send(t.Context(), outbox.TaskDestinationAccounting, other); err != nil {
		t.Fatal(err)
	}
	if len(router.events) != 1 || router.events[0].ID != "task-event" ||
		router.destination != outbox.TaskDestinationAccounting {
		t.Fatalf("other task routing = %+v", router)
	}
	consumer.err = errors.New("consumer unavailable")
	if err := sender.Send(t.Context(), outbox.TaskDestinationAccounting, refund); !errors.Is(err, consumer.err) {
		t.Fatalf("consumer error = %v", err)
	}
	if err := (accountingTaskSender{router: router}).Send(t.Context(),
		outbox.TaskDestinationAccounting, refund); err == nil {
		t.Fatal("missing closure consumer accepted refund clearance")
	}
}

type recordingClosureTaskConsumer struct {
	tasks []paymentsmodule.ClosureRefundTask
	err   error
}

func (r *recordingClosureTaskConsumer) Consume(_ context.Context,
	task paymentsmodule.ClosureRefundTask,
) error {
	r.tasks = append(r.tasks, task)
	return r.err
}

func TestClosureRefundTaskConsumerDecodesAndValidatesTasks(t *testing.T) {
	t.Parallel()
	at := time.Date(2026, 12, 15, 12, 0, 0, 0, time.UTC)
	task := outbox.TaskEvent{
		SchemaVersion: outbox.TaskEventSchemaVersion, TaskID: 1,
		Destination: outbox.TaskDestinationAccounting, IdempotencyKey: "closure-key",
		OrderingKey: "case:CASE-1",
		Payload: outbox.TaskPayload{
			CaseReference: "CASE-1", Action: paymentsmodule.ClosureRefundTaskAction,
			Deadline: at.Add(48 * time.Hour), TaxType: "vat",
			Registration: "REG-1", RefundReference: "REF-1",
		},
		Time: at,
	}
	event := outbox.Event{
		ID: "event-1", Type: outbox.RefundClearanceEventType, Subject: task.OrderingKey,
		Time: at, Sequence: 1,
	}
	event.Data = outbox.TransitionData{
		SchemaVersion: task.SchemaVersion, TaskID: task.TaskID,
		Destination: task.Destination, IdempotencyKey: task.IdempotencyKey,
		OrderingKey: task.OrderingKey, TaskPayload: &task.Payload,
	}
	recorder := &recordingClosureTaskConsumer{}
	consumer := closureRefundTaskConsumer{consumer: recorder}
	if err := consumer.Consume(t.Context(), event); err != nil {
		t.Fatal(err)
	}
	if len(recorder.tasks) != 1 || recorder.tasks[0] != (paymentsmodule.ClosureRefundTask{
		CaseReference: "CASE-1", Registration: "REG-1",
		RefundReference: "REF-1", TaxType: "vat",
	}) {
		t.Fatalf("decoded task = %+v", recorder.tasks)
	}
	consumerErr := errors.New("consumer unavailable")
	recorder.err = consumerErr
	if err := consumer.Consume(t.Context(), event); !errors.Is(err, consumerErr) {
		t.Fatalf("consumer error = %v", err)
	}
	wrongType := event
	wrongType.Type = outbox.TaskEventType
	if err := consumer.Consume(t.Context(), wrongType); !errors.Is(err, domain.ErrMalformedPayload) {
		t.Fatalf("wrong event type = %v", err)
	}
	wrongAction := event
	payload := task.Payload
	payload.Action = "collection"
	wrongAction.Data = outbox.TransitionData{
		SchemaVersion: task.SchemaVersion, TaskID: task.TaskID,
		Destination: task.Destination, IdempotencyKey: task.IdempotencyKey,
		OrderingKey: task.OrderingKey, TaskPayload: &payload,
	}
	if err := consumer.Consume(t.Context(), wrongAction); !errors.Is(err, domain.ErrMalformedPayload) {
		t.Fatalf("wrong action = %v", err)
	}
	if err := consumer.Consume(t.Context(), outbox.Event{}); !errors.Is(err, domain.ErrMalformedPayload) {
		t.Fatalf("empty event = %v", err)
	}
	missingID := event
	missingID.ID = ""
	if err := consumer.Consume(t.Context(), missingID); err == nil {
		t.Fatal("task event without id accepted")
	}
}

type closureRegistryFactsSource struct{}

func (closureRegistryFactsSource) RegistrationSnapshotForService(
	context.Context, string, string,
) (registration.Snapshot, error) {
	return registration.Snapshot{}, nil
}

func (closureRegistryFactsSource) AccountScopeForService(
	context.Context, string, domain.PrincipalID,
) (domain.PrincipalID, []registration.MandateSnapshot, error) {
	return "", nil, nil
}

func (closureRegistryFactsSource) SellerVATStatusForService(context.Context, string) (string, error) {
	return "", nil
}

func (closureRegistryFactsSource) PayerDisplayNameForService(context.Context, string) (string, error) {
	return "", nil
}

func (closureRegistryFactsSource) OpenClosureRefundRequestsForService(
	context.Context,
) ([]registration.DeregistrationRefundRequest, error) {
	return nil, nil
}

func TestClosureRefundConsumerBuilderAvailability(t *testing.T) {
	t.Parallel()
	_, pack := wiringPack(t)
	c := clock.NewFixedClock(time.Date(2026, 12, 15, 12, 0, 0, 0, time.UTC))
	if closureRefundConsumer(deliveryModuleStores{}, pack, c) != nil {
		t.Fatal("consumer built without Payments store")
	}
	consumer := closureRefundConsumer(deliveryModuleStores{payments: &store.Store{}}, pack, c)
	if consumer == nil {
		t.Fatal("consumer unavailable with Payments store")
	}
	if closureRefundConsumer(deliveryModuleStores{
		payments: &store.Store{}, registrations: closureRegistryFactsSource{},
	}, pack, c) == nil {
		t.Fatal("consumer unavailable with registry facts source")
	}
}
