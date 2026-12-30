package wiring

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/mtjikuzu/civiclevy/internal/clock"
	"github.com/mtjikuzu/civiclevy/internal/credential"
	"github.com/mtjikuzu/civiclevy/internal/domain"
	paymentsmodule "github.com/mtjikuzu/civiclevy/internal/payments"
	"github.com/mtjikuzu/civiclevy/internal/testpack"
)

func TestPaymentReceiptSignerAdaptsCredentialSigner(t *testing.T) {
	t.Parallel()
	pack, err := testpack.Default(clock.NewFixedClock(time.Date(2026, 12, 15, 12, 0, 0, 0, time.UTC)))
	if err != nil {
		t.Fatalf("load pack: %v", err)
	}
	signer, err := credential.NewSigner(pack)
	if err != nil {
		t.Fatalf("new signer: %v", err)
	}
	adapter := PaymentReceiptSigner(signer)
	input := paymentsmodule.PaymentReceiptSigningInput{
		IssuedAt:         time.Date(2027, 1, 5, 9, 0, 0, 0, time.UTC),
		IssuanceKey:      "payment-1",
		Number:           "payment-receipt-000001",
		PaymentReference: "payment-1",
		ReferenceNumber:  "RF61EXV00018",
		Channel:          "bank_transfer",
		ValueDate:        "2026-12-15",
		Amount:           "125.25",
		Currency:         "example",
		Allocated:        true,
		Allocations: []paymentsmodule.PaymentReceiptAllocation{{
			LiabilityReference: "LIAB-1", Component: "TAXLB", Amount: "125.25",
		}},
		Digest: strings.Repeat("ab", 32),
	}
	signed, err := adapter.SignPaymentReceipt(input)
	if err != nil {
		t.Fatalf("SignPaymentReceipt: %v", err)
	}
	if !strings.HasPrefix(signed.Serial, pack.Credential.PaymentReceiptSerialPrefix+"-") ||
		signed.Credential == "" {
		t.Fatalf("signed receipt = %+v", signed)
	}
	document, ok := adapter.VerifyPaymentReceipt(signed.Credential)
	if !ok || document.Number != input.Number ||
		document.ReferenceNumber != input.ReferenceNumber ||
		len(document.Allocations) != 1 ||
		document.Allocations[0].Amount != "125.25" {
		t.Fatalf("verified document = %+v/%v", document, ok)
	}
	if _, ok := adapter.VerifyPaymentReceipt("tampered"); ok {
		t.Fatal("tampered credential verified")
	}
	nilAdapter := PaymentReceiptSigner(nil)
	if _, err := nilAdapter.SignPaymentReceipt(input); err == nil {
		t.Fatal("nil signer signed a receipt")
	}
	if _, ok := nilAdapter.VerifyPaymentReceipt(signed.Credential); ok {
		t.Fatal("nil signer verified a receipt")
	}
}

func TestPaymentReceiptTaxpayersAdaptsRegistryFacts(t *testing.T) {
	t.Parallel()
	if PaymentReceiptTaxpayers(nil) != nil {
		t.Fatal("nil registry facts produced a taxpayer source")
	}
	adapter := PaymentReceiptTaxpayers(receiptTaxTestFacts{})
	taxpayer, err := adapter.TaxpayerReference(t.Context(), "REG-1")
	if err != nil || taxpayer != "TP-1" {
		t.Fatalf("taxpayer = %q, %v", taxpayer, err)
	}
	if _, err := adapter.TaxpayerReference(t.Context(), "missing"); err == nil {
		t.Fatal("missing registration resolved a taxpayer")
	}
}

type receiptTaxTestFacts struct{}

func (receiptTaxTestFacts) Registration(_ context.Context,
	reference string,
) (paymentsmodule.RegistrationFacts, error) {
	if reference == "REG-1" {
		return paymentsmodule.RegistrationFacts{
			RegistrationReference: reference, TaxpayerReference: "TP-1",
		}, nil
	}
	return paymentsmodule.RegistrationFacts{}, errors.New("registration not found")
}

func (receiptTaxTestFacts) AccountScope(context.Context, string,
	domain.PrincipalID,
) (paymentsmodule.AccountScope, error) {
	return paymentsmodule.AccountScope{}, nil
}

func (receiptTaxTestFacts) SellerVATStatus(context.Context, string,
) (paymentsmodule.VATStatus, error) {
	return "", nil
}

func (receiptTaxTestFacts) PayerDisplayName(context.Context, string) (string, error) {
	return "", nil
}

func (receiptTaxTestFacts) OpenClosureRefundRequests(context.Context,
) ([]paymentsmodule.ClosureRefundRequest, error) {
	return nil, nil
}

func TestPaymentReceiptDocumentRendererAdaptsCredentialSigner(t *testing.T) {
	t.Parallel()
	pack, err := testpack.Default(clock.NewFixedClock(time.Date(2026, 12, 15, 12, 0, 0, 0, time.UTC)))
	if err != nil {
		t.Fatalf("load pack: %v", err)
	}
	signer, err := credential.NewSigner(pack)
	if err != nil {
		t.Fatalf("new signer: %v", err)
	}
	signed, err := signer.SignPaymentReceipt(credential.PaymentReceiptInput{
		IssuedAt:         time.Date(2027, 1, 5, 9, 0, 0, 0, time.UTC),
		IssuanceKey:      "payment-1",
		Number:           "payment-receipt-000001",
		PaymentReference: "payment-1",
		ReferenceNumber:  "RF61EXV00018",
		Channel:          "bank_transfer",
		ValueDate:        "2026-12-15",
		Amount:           "125.25",
		Currency:         "example",
		Allocated:        false,
		Digest:           strings.Repeat("ab", 32),
	})
	if err != nil {
		t.Fatalf("sign receipt: %v", err)
	}
	renderer := PaymentReceiptDocumentRenderer(signer)
	request := paymentsmodule.PaymentReceiptDocumentInput{
		Number: "payment-receipt-000001", Serial: signed.Serial,
		Credential:      signed.Compact,
		VerificationURL: "https://registry.example/api/v1/payment-receipts/payment-receipt-000001/verification",
	}
	pdf, err := renderer.PaymentReceiptPDF(request)
	if err != nil || !strings.HasPrefix(string(pdf), "%PDF-1.7") {
		t.Fatalf("PaymentReceiptPDF = %q, %v", pdf, err)
	}
	if _, err := PaymentReceiptDocumentRenderer(nil).PaymentReceiptPDF(request); err == nil {
		t.Fatal("nil renderer rendered a receipt")
	}
}
