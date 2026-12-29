package wiring

import (
	"context"
	"fmt"

	"github.com/mtjikuzu/civiclevy/internal/accountingcontract"
	"github.com/mtjikuzu/civiclevy/internal/auth"
	"github.com/mtjikuzu/civiclevy/internal/clock"
	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/delivery"
	"github.com/mtjikuzu/civiclevy/internal/domain"
	paymentsmodule "github.com/mtjikuzu/civiclevy/internal/payments"
	"github.com/mtjikuzu/civiclevy/internal/store"
)

const paymentsLiabilityFactDestinationID = "payments-liability-facts"

func paymentsLiabilityFactDestination(st *store.Store, pack *countrypack.Pack,
	c clock.Clock,
) delivery.Destination {
	receiver := paymentsmodule.NewLiabilityFactReceiver(st, pack, c)
	return delivery.Destination{
		ID: paymentsLiabilityFactDestinationID,
		Subscriptions: []delivery.Subscription{{
			Source:    accountingcontract.SourceName,
			EventType: paymentsmodule.LiabilitySettlementChangedEventType,
		}},
		Grant: auth.Principal{Fields: []string{"*"}},
		EventSender: delivery.EventSenderFunc(func(ctx context.Context, _ string, event delivery.Event) error {
			return receiveLiabilityFactEvent(ctx, receiver, event)
		}),
	}
}

func receiveLiabilityFactEvent(ctx context.Context,
	receiver *paymentsmodule.LiabilityFactReceiver, event delivery.Event,
) error {
	if event.Source != accountingcontract.Source ||
		event.Type != paymentsmodule.LiabilitySettlementChangedEventType {
		return fmt.Errorf("%w: unsupported liability fact event %q from %q",
			domain.ErrMalformedPayload, event.Type, event.Source)
	}
	return receiver.Receive(ctx, event.Data)
}
