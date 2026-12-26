package wiring

import (
	"context"
	"encoding/json"
	"strings"

	"github.com/mtjikuzu/civiclevy/internal/accounting"
	"github.com/mtjikuzu/civiclevy/internal/delivery"
	"github.com/mtjikuzu/civiclevy/internal/domain"
	"github.com/mtjikuzu/civiclevy/internal/paymentcontract"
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
	action, prefixed := strings.CutPrefix(e.Type, paymentcontract.TypePrefix)
	_, instruction := paymentcontract.Instructions()[action]
	event := delivery.Event{SpecVersion: e.SpecVersion, ID: e.ID, Source: e.Source, Type: e.Type,
		Subject: e.Subject, Time: e.Time, Sequence: e.Sequence, Data: e.Data, Action: action}
	switch {
	case instruction && e.Source != payments.Source:
		event.PayloadError = accounting.ErrSourceNotAuthorised
	case !prefixed || (!instruction && action != payments.ActionPaymentCleared),
		e.SpecVersion != "1.0" || e.ID == "" || e.Subject == "" || e.Time.IsZero() || e.Sequence < 1:
		event.PayloadError = domain.ErrMalformedPayload
	}
	return event, nil
}

// Payments deliveries acknowledge the wire contract only. Check instruction
// ownership before routing any other source to the Filing handoff receiver.
func accountingMessages(handoffs delivery.EventSender) delivery.EventSender {
	return delivery.EventSenderFunc(func(ctx context.Context, dest string, event delivery.Event) error {
		action, prefixed := strings.CutPrefix(event.Type, paymentcontract.TypePrefix)
		if _, ok := paymentcontract.Instructions()[event.Action]; ok && event.Source != payments.Source {
			return accounting.ErrSourceNotAuthorised
		}
		if !prefixed {
			return handoffs.SendEvent(ctx, dest, event)
		}
		if action == payments.ActionPaymentCleared {
			if event.Source != payments.Source {
				return accounting.ErrSourceNotAuthorised
			}
			_, err := accounting.ReadPaymentCleared(event.Data)
			return err
		}
		_, err := accounting.ReadPaymentInstruction(event.Source, action, event.Data)
		return err
	})
}
