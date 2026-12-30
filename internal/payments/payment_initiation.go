package payments

import (
	"context"
	"net/url"

	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/domain"
)

// PaymentInitiator prepares a bank transfer without moving money.
type PaymentInitiator interface {
	Initiate(context.Context, BankTransfer) (PaymentInitiation, error)
}

// BankTransfer contains only values chosen by Payments.
type BankTransfer struct {
	Channel, BankAccount, Reference, Amount, Currency, EndToEndID string
}

// PaymentInitiation is a link and the text to encode as a QR code.
type PaymentInitiation struct {
	Link       string `json:"link"`
	QRPayload  string `json:"qr_payload"`
	EndToEndID string `json:"end_to_end_id"`
}

// LocalPaymentInitiator encodes a test URI without contacting a bank.
type LocalPaymentInitiator struct{}

// Initiate encodes the same transfer URI for the link and the QR code.
func (LocalPaymentInitiator) Initiate(ctx context.Context, transfer BankTransfer) (PaymentInitiation, error) {
	if err := ctx.Err(); err != nil {
		return PaymentInitiation{}, err
	}
	values := url.Values{
		"bank_account": {transfer.BankAccount}, "reference": {transfer.Reference},
		"currency": {transfer.Currency}, paymentOrderFieldAmount: {transfer.Amount},
		endToEndField: {transfer.EndToEndID},
	}
	link := "paybybank:transfer?" + values.Encode()
	return PaymentInitiation{Link: link, QRPayload: link, EndToEndID: transfer.EndToEndID}, nil
}

func bankTransferFor(pack *countrypack.Pack, row storedPaymentOrder, day string) (BankTransfer, error) {
	switch {
	case row.State == PaymentOrderStateExpired || (row.ValidUntil != "" && day >= row.ValidUntil):
		return BankTransfer{}, domain.NewConflict(domain.ReasonPaymentReferenceExpired, orderReferencePointer, paymentReferenceExpiredDetail)
	case !paymentOrderOpen(row.State) || day < row.ValidFrom || row.AmountMinor <= 0:
		return BankTransfer{}, domain.NewConflict(domain.ReasonOrderClosed, orderStatePointer, "This order has no payable amount today.")
	}
	for _, ch := range pack.Payments.Channels {
		if ch.Kind != countrypack.PaymentChannelOpenBanking || ch.State(day) != countrypack.PaymentChannelStateInEffect {
			continue
		}
		amount, err := paymentReferenceAmount(pack, row)
		if err != nil {
			return BankTransfer{}, err
		}
		return BankTransfer{Channel: ch.Code, BankAccount: ch.BankAccount, Reference: row.Reference,
			Currency: row.Currency, Amount: amount}, nil
	}
	return BankTransfer{}, domain.NewConflict(domain.ReasonChannelNotInEffect, paymentChannelPointer,
		"No open banking channel is in effect today.")
}
