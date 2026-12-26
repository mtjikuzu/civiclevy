package wiring

import (
	"context"
	"encoding/json"

	"github.com/mtjikuzu/civiclevy/internal/accounting"
	"github.com/mtjikuzu/civiclevy/internal/delivery"
	"github.com/mtjikuzu/civiclevy/internal/domain"
	"github.com/mtjikuzu/civiclevy/internal/simulated/payments"
	"github.com/mtjikuzu/civiclevy/internal/store"
)

// WithPaymentsStore supplies the simulated sender's own runtime pool.
func WithPaymentsStore(st *store.Store) BuildOption {
	return func(o *buildOptions) { o.paymentsStore = st }
}

func paymentsOutboxSource(st *store.Store) delivery.Source {
	return delivery.Source{
		Name: payments.SourceName, CloudEventsSource: payments.Source, Store: st,
		Tables: delivery.TableNames{Outbox: "payments.outbox", Deliveries: "payments.event_delivery",
			Attempts: "payments.event_delivery_attempt", DeadLetters: "payments.event_dead_letter"},
		Decode: decodePaymentEnvelope,
	}
}

func decodePaymentEnvelope(raw []byte) (delivery.Event, error) {
	var e payments.Event
	if err := json.Unmarshal(raw, &e); err != nil {
		return delivery.Event{}, err
	}
	event := delivery.Event{SpecVersion: e.SpecVersion, ID: e.ID, Source: e.Source, Type: e.Type,
		Subject: e.Subject, Time: e.Time, Sequence: e.Sequence, Data: e.Data, Action: payments.ActionPaymentCleared}
	if e.SpecVersion != "1.0" || e.ID == "" || e.Subject == "" || e.Type != payments.PaymentClearedType || e.Time.IsZero() || e.Sequence < 1 {
		event.PayloadError = domain.ErrMalformedPayload
	}
	return event, nil
}

// Accounting currently acknowledges receipt of valid evidence only. Leave
// Filing's handoffs on their existing receiver.
func accountingMessages(handoffs delivery.EventSender) delivery.EventSender {
	return delivery.EventSenderFunc(func(ctx context.Context, dest string, event delivery.Event) error {
		if event.Source != payments.Source {
			return handoffs.SendEvent(ctx, dest, event)
		}
		_, err := accounting.ReadPaymentCleared(event.Data)
		return err
	})
}
