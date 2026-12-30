package payments

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"

	"github.com/mtjikuzu/civiclevy/internal/countrypack"
)

type testPaymentReceiptSigner struct {
	mu      sync.Mutex
	docs    map[string]PaymentReceiptDocument
	serials map[string]string
	seq     int
}

func receiptTestSigner(t *testing.T, pack *countrypack.Pack) *testPaymentReceiptSigner {
	t.Helper()
	_ = pack
	return &testPaymentReceiptSigner{
		docs: make(map[string]PaymentReceiptDocument), serials: make(map[string]string),
	}
}

func (s *testPaymentReceiptSigner) SignPaymentReceipt(input PaymentReceiptSigningInput,
) (SignedPaymentReceipt, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	serial := s.serials[input.IssuanceKey]
	if serial == "" {
		s.seq++
		serial = fmt.Sprintf("CLPAYRECEIPT-%016X", s.seq)
		s.serials[input.IssuanceKey] = serial
	}
	document := PaymentReceiptDocument{
		Number: input.Number, PaymentReference: input.PaymentReference,
		ReferenceNumber: input.ReferenceNumber, Channel: input.Channel,
		ValueDate: input.ValueDate, Amount: input.Amount, Currency: input.Currency,
		Allocated: input.Allocated, Allocations: append([]PaymentReceiptAllocation(nil), input.Allocations...),
		Digest: input.Digest,
	}
	compact := "testpayment." + serial
	s.docs[compact] = document
	return SignedPaymentReceipt{Serial: serial, Credential: compact}, nil
}

func (s *testPaymentReceiptSigner) VerifyPaymentReceipt(compact string,
) (PaymentReceiptDocument, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	document, found := s.docs[compact]
	return document, found
}

func (s *testPaymentReceiptSigner) PaymentReceiptPDF(input PaymentReceiptDocumentInput,
) ([]byte, error) {
	if input.Number == "" || input.Serial == "" || input.Credential == "" || input.VerificationURL == "" {
		return nil, errors.New("required field missing")
	}
	document, found := s.VerifyPaymentReceipt(input.Credential)
	if !found {
		return nil, errors.New("invalid receipt credential")
	}
	body := strings.Join([]string{
		"%PDF-1.7", "(Payment receipt)", input.Number, document.ReferenceNumber,
		document.Channel, document.Amount, input.VerificationURL,
	}, " ")
	if !document.Allocated {
		body += " (Unallocated)"
	}
	return []byte(body), nil
}

type testReceiptTaxpayers string

func (t testReceiptTaxpayers) TaxpayerReference(context.Context, string) (string, error) {
	return string(t), nil
}

type failingReceiptTaxpayers struct{ err error }

func (f failingReceiptTaxpayers) TaxpayerReference(context.Context, string) (string, error) {
	return "", f.err
}

type failingReceiptSigner struct{ err error }

func (f failingReceiptSigner) SignPaymentReceipt(PaymentReceiptSigningInput,
) (SignedPaymentReceipt, error) {
	return SignedPaymentReceipt{}, f.err
}

func (failingReceiptSigner) VerifyPaymentReceipt(string) (PaymentReceiptDocument, bool) {
	return PaymentReceiptDocument{}, false
}
