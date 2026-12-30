package wiring

import (
	"context"
	"errors"

	"github.com/mtjikuzu/civiclevy/internal/credential"
	paymentsmodule "github.com/mtjikuzu/civiclevy/internal/payments"
)

// PaymentReceiptTaxpayers adapts Payments' registry facts port to the receipt
// issuer's taxpayer lookup.
func PaymentReceiptTaxpayers(facts paymentsmodule.RegistryFacts) paymentsmodule.PaymentReceiptTaxpayers {
	if facts == nil {
		return nil
	}
	return paymentReceiptTaxpayers{facts: facts}
}

type paymentReceiptTaxpayers struct {
	facts paymentsmodule.RegistryFacts
}

func (t paymentReceiptTaxpayers) TaxpayerReference(ctx context.Context,
	registration string,
) (string, error) {
	facts, err := t.facts.Registration(ctx, registration)
	if err != nil {
		return "", err
	}
	return facts.TaxpayerReference, nil
}

// PaymentReceiptSigner adapts the shared credential signer to Payments'
// receipt port so Payments never imports internal/credential.
func PaymentReceiptSigner(signer *credential.Signer) paymentsmodule.PaymentReceiptSigner {
	return paymentReceiptSigner{signer: signer}
}

type paymentReceiptSigner struct {
	signer *credential.Signer
}

func (s paymentReceiptSigner) SignPaymentReceipt(input paymentsmodule.PaymentReceiptSigningInput,
) (paymentsmodule.SignedPaymentReceipt, error) {
	if s.signer == nil {
		return paymentsmodule.SignedPaymentReceipt{}, errors.New("payment receipt signer unavailable")
	}
	signed, err := s.signer.SignPaymentReceipt(credential.PaymentReceiptInput{
		IssuedAt:         input.IssuedAt,
		IssuanceKey:      input.IssuanceKey,
		Number:           input.Number,
		PaymentReference: input.PaymentReference,
		ReferenceNumber:  input.ReferenceNumber,
		Channel:          input.Channel,
		ValueDate:        input.ValueDate,
		Amount:           input.Amount,
		Currency:         input.Currency,
		Allocated:        input.Allocated,
		Allocations:      credentialAllocations(input.Allocations),
		Digest:           input.Digest,
	})
	if err != nil {
		return paymentsmodule.SignedPaymentReceipt{}, err
	}
	return paymentsmodule.SignedPaymentReceipt{Serial: signed.Serial, Credential: signed.Compact}, nil
}

func (s paymentReceiptSigner) VerifyPaymentReceipt(compact string,
) (paymentsmodule.PaymentReceiptDocument, bool) {
	if s.signer == nil {
		return paymentsmodule.PaymentReceiptDocument{}, false
	}
	document, ok := s.signer.VerifyPaymentReceipt(compact)
	if !ok {
		return paymentsmodule.PaymentReceiptDocument{}, false
	}
	subject := document.CredentialSubject
	return paymentsmodule.PaymentReceiptDocument{
		Number: subject.Number, PaymentReference: subject.PaymentReference,
		ReferenceNumber: subject.ReferenceNumber, Channel: subject.Channel,
		ValueDate: subject.ValueDate, Amount: subject.Amount, Currency: subject.Currency,
		Allocated: subject.Allocated, Allocations: paymentAllocations(subject.Allocations),
		Digest: subject.Digest,
	}, true
}

func credentialAllocations(items []paymentsmodule.PaymentReceiptAllocation) []credential.PaymentReceiptAllocation {
	out := make([]credential.PaymentReceiptAllocation, 0, len(items))
	for _, item := range items {
		out = append(out, credential.PaymentReceiptAllocation{
			LiabilityReference: item.LiabilityReference, Component: item.Component, Amount: item.Amount,
		})
	}
	return out
}

func paymentAllocations(items []credential.PaymentReceiptAllocation) []paymentsmodule.PaymentReceiptAllocation {
	out := make([]paymentsmodule.PaymentReceiptAllocation, 0, len(items))
	for _, item := range items {
		out = append(out, paymentsmodule.PaymentReceiptAllocation{
			LiabilityReference: item.LiabilityReference, Component: item.Component, Amount: item.Amount,
		})
	}
	return out
}

// PaymentReceiptDocumentRenderer adapts the shared credential signer to
// Payments' receipt document port.
func PaymentReceiptDocumentRenderer(signer *credential.Signer) paymentsmodule.PaymentReceiptRenderer {
	return paymentReceiptDocumentRenderer{signer: signer}
}

type paymentReceiptDocumentRenderer struct {
	signer *credential.Signer
}

func (r paymentReceiptDocumentRenderer) PaymentReceiptPDF(
	input paymentsmodule.PaymentReceiptDocumentInput,
) ([]byte, error) {
	if r.signer == nil {
		return nil, errors.New("payment receipt document renderer unavailable")
	}
	return r.signer.PaymentReceiptPDF(credential.PaymentReceiptPDFInput{
		Number: input.Number, Serial: input.Serial, Credential: input.Credential,
		VerificationURL: input.VerificationURL,
	})
}
