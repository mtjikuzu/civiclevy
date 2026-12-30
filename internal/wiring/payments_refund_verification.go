package wiring

import (
	"context"
	"encoding/json"
	"strings"

	"github.com/mtjikuzu/civiclevy/internal/auth"
	"github.com/mtjikuzu/civiclevy/internal/clock"
	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/delivery"
	"github.com/mtjikuzu/civiclevy/internal/domain"
	"github.com/mtjikuzu/civiclevy/internal/filing"
	paymentsmodule "github.com/mtjikuzu/civiclevy/internal/payments"
	"github.com/mtjikuzu/civiclevy/internal/store"
)

func refundFlagDestination(db *store.Store, pack *countrypack.Pack, c clock.Clock, ledger paymentsmodule.LedgerFacts) delivery.Destination {
	return delivery.Destination{
		ID:            "payments-refund-flags",
		Grant:         auth.Principal{Fields: []string{"*"}},
		Subscriptions: []delivery.Subscription{{Source: filing.SourceName, EventType: filing.EventType(filing.ActionRefundClaimFlagged)}},
		EventSender: delivery.EventSenderFunc(func(ctx context.Context, _ string, event delivery.Event) error {
			flag, err := decodeRefundFlag(event, pack.FractionalDigits)
			if err != nil {
				return err
			}
			return paymentsmodule.ReceiveRefundFlag(ctx, db, c, ledger, flag)
		}),
	}
}

func decodeRefundFlag(event delivery.Event, scale int) (paymentsmodule.RefundFlag, error) {
	var payload filing.RefundClaimFlagged
	if event.Source != filing.Source || event.Type != filing.EventType(filing.ActionRefundClaimFlagged) ||
		strings.TrimSpace(event.ID) == "" || json.Unmarshal(event.Data, &payload) != nil || payload.SchemaID == "" || payload.SchemaVersion == 0 {
		return paymentsmodule.RefundFlag{}, domain.ErrMalformedPayload
	}
	marker := domain.PayloadSchema{SchemaID: payload.SchemaID, SchemaVersion: payload.SchemaVersion}
	if err := marker.CheckSchema(filing.SchemaRefundClaimFlagged, 1); err != nil {
		return paymentsmodule.RefundFlag{}, err
	}
	amount, negative := strings.CutPrefix(payload.Amount, "-")
	_, minor, err := domain.ParseMoneyInput(amount, scale)
	if !negative || err != nil || minor <= 0 || strings.TrimSpace(payload.Return) == "" || payload.Version <= 0 {
		return paymentsmodule.RefundFlag{}, domain.ErrMalformedPayload
	}
	return paymentsmodule.RefundFlag{EventID: event.ID, ReturnReference: payload.Return, Version: payload.Version, Amount: payload.Amount}, nil
}
