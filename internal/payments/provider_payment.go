package payments

import (
	"context"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/api"
	"github.com/mtjikuzu/civiclevy/internal/auth"
	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/domain"
	"github.com/mtjikuzu/civiclevy/internal/protected"
)

func recordProviderEvent(ctx context.Context, s *PaymentService, event providerEvent) (ProviderCallbackReceipt, error) {
	if err := s.available(); err != nil {
		return ProviderCallbackReceipt{}, err
	}
	var receipt ProviderCallbackReceipt
	err := s.store.WithTx(ctx, func(ctx context.Context, tx pgx.Tx) error {
		row, inserted, err := insertProviderEvent(ctx, tx, event)
		if err != nil {
			return err
		}
		if !inserted {
			row, err = loadProviderEvent(ctx, tx, event.Provider, event.ProviderReference)
			if err != nil {
				return err
			}
			if row.ContentSHA256 != event.ContentSHA256 {
				return domain.NewConflict(domain.ReasonPaymentReferenceConflict,
					callbackReferencePointer,
					"A callback with this provider reference was already received with different content.")
			}
		} else if err := s.recordCallbackPayment(ctx, tx, event, row); err != nil {
			return err
		}
		receipt = row.receipt()
		return nil
	})
	if err != nil {
		return ProviderCallbackReceipt{}, err
	}
	return receipt, nil
}

func (s *PaymentService) recordCallbackPayment(ctx context.Context, tx pgx.Tx,
	event providerEvent, row storedProviderEvent,
) error {
	cmd, err := callbackPaymentCommand(s.pack, event)
	if err != nil {
		return err
	}
	cmd.requestID = api.RequestID(ctx)
	if err := writeProviderEventHistory(ctx, tx, row, event.ReceivedAt); err != nil {
		return err
	}
	var payment Payment
	if cmd.openBanking {
		return s.recordOpenBanking(ctx, tx, cmd, event.EntryReference, event.EndToEndID, &payment)
	}
	return s.recordPaymentTx(ctx, tx, cmd, &payment)
}

func callbackPaymentCommand(pack *countrypack.Pack, event providerEvent) (paymentCommand, error) {
	day := countrypack.StatutoryDay(pack, event.ReceivedAt)
	channel, ok := callbackIntakeChannel(pack, event.Provider, event.Channel, day)
	if !ok {
		return paymentCommand{}, domain.NewConflict(domain.ReasonChannelNotAllowed, paymentChannelPointer,
			"No active payment channel matches this provider and channel.")
	}
	// Keep the original reference on the event. Only a verified reference
	// can select an order, including when clearance happens later.
	reference := event.PaymentReference
	if !paymentReferenceValid(pack, reference) {
		reference = ""
	}
	payer, payerNumber := callbackPayer(channel.Kind, event.PayerReference, event.ProviderReference)
	return paymentCommand{
		actor:       auth.Principal{ID: Source},
		now:         event.ReceivedAt,
		cleared:     channel.CallbackClears,
		openBanking: channel.Kind == countrypack.PaymentChannelOpenBanking,
		value: paymentValue{
			Channel: channel.Code, BankAccount: channel.BankAccount, ValueOn: day,
			PayerReference: payer, PayerNumber: payerNumber, PaymentReference: reference,
			AmountMinor: event.AmountMinor, Currency: pack.Currency,
			FractionalDigits: pack.FractionalDigits, PackVersion: pack.Edition,
			Identity: paymentIdentity{
				Kind: paymentIdentityProvider, Provider: event.Provider, ProviderReference: event.ProviderReference,
			},
		},
	}, nil
}

// callbackPayer keeps a mobile money paying number out of clear text while
// preserving the provider reference fallback for other callbacks.
func callbackPayer(channelKind, payerReference, providerReference string) (string, string) {
	payer := payerReference
	if payer == "" {
		payer = providerReference
	}
	if channelKind == countrypack.PaymentChannelMobileMoney && payerReference != "" {
		return protected.LastFour(payerReference), payerReference
	}
	return payer, ""
}

// callbackChannel finds a provider channel in effect on day. Callbacks without
// a channel code use the provider's first active channel in pack order.
func callbackChannel(pack *countrypack.Pack, provider, code, day string) (countrypack.PaymentChannel, bool) {
	if pack == nil {
		return countrypack.PaymentChannel{}, false
	}
	for _, ch := range pack.Payments.Channels {
		if ch.Provider != provider || (code != "" && ch.Code != code) {
			continue
		}
		if ch.State(day) == countrypack.PaymentChannelStateInEffect {
			return ch, true
		}
	}
	return countrypack.PaymentChannel{}, false
}

// callbackIntakeChannel resolves the channel for a provider callback intake.
// An explicit code selects that provider's configured channel even outside its
// dates, and an omitted code falls back to the provider's first configured
// channel when none is in effect. The money is still recorded and its evidence
// is held in suspense.
func callbackIntakeChannel(pack *countrypack.Pack, provider, code, day string) (countrypack.PaymentChannel, bool) {
	if pack == nil {
		return countrypack.PaymentChannel{}, false
	}
	var fallback countrypack.PaymentChannel
	for _, ch := range pack.Payments.Channels {
		if ch.Provider != provider {
			continue
		}
		if code != "" {
			if ch.Code == code {
				return ch, true
			}
			continue
		}
		if ch.State(day) == countrypack.PaymentChannelStateInEffect {
			return ch, true
		}
		if fallback.Code == "" {
			fallback = ch
		}
	}
	return fallback, code == "" && fallback.Code != ""
}
