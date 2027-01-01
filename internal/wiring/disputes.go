package wiring

import (
	"github.com/mtjikuzu/civiclevy/internal/accounting"
	"github.com/mtjikuzu/civiclevy/internal/delivery"
	"github.com/mtjikuzu/civiclevy/internal/disputecontract"
	"github.com/mtjikuzu/civiclevy/internal/domain"
	simaudit "github.com/mtjikuzu/civiclevy/internal/simulated/audit"
	"github.com/mtjikuzu/civiclevy/internal/store"
)

// WithAuditStore supplies the Audit sender's isolated outbox pool.
func WithAuditStore(st *store.Store) BuildOption {
	return func(o *buildOptions) { o.auditStore = st }
}

func auditOutboxSource(st *store.Store) delivery.Source {
	return delivery.Source{
		OfficeScope: systemOnlyScope,
		Name:        simaudit.SourceName, CloudEventsSource: disputecontract.Source, Store: st,
		Tables: delivery.TableNames{Outbox: "audit.outbox", Deliveries: "audit.event_delivery", Attempts: "audit.event_delivery_attempt", DeadLetters: "audit.event_dead_letter"},
		Decode: func(raw []byte) (delivery.Event, error) {
			event, err := decodeSenderEnvelope(raw, disputecontract.TypePrefix)
			if err != nil {
				return delivery.Event{}, err
			}
			if event.Source != disputecontract.Source {
				event.PayloadError = accounting.ErrSourceNotAuthorised
			} else if disputecontract.Schema(event.Action) == "" {
				event.PayloadError = domain.ErrMalformedPayload
			}
			return event, nil
		},
	}
}
