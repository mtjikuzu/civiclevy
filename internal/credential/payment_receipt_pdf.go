package credential

import (
	"errors"
	"fmt"
	"slices"
	"strings"
)

const paymentReceiptDocumentPrefix = "receipt document: "

// PaymentReceiptPDFInput is one stored payment receipt rendered as a document.
// All printed facts come from the signed credential.
type PaymentReceiptPDFInput struct {
	Number          string
	Serial          string
	Credential      string
	VerificationURL string
}

// PaymentReceiptPDF renders one stored payment receipt through the existing
// document path, with a QR symbol that encodes the public verification address.
func (s *Signer) PaymentReceiptPDF(input PaymentReceiptPDFInput) ([]byte, error) {
	if s == nil || len(s.publicKey) == 0 {
		return nil, errors.New(paymentReceiptDocumentPrefix + "signer unavailable")
	}
	input.Number = strings.TrimSpace(input.Number)
	input.Serial = strings.TrimSpace(input.Serial)
	input.Credential = strings.TrimSpace(input.Credential)
	input.VerificationURL = strings.TrimSpace(input.VerificationURL)
	if input.Number == "" || input.Serial == "" || input.Credential == "" || input.VerificationURL == "" {
		return nil, errors.New(paymentReceiptDocumentPrefix + "required field missing")
	}
	doc, err := VerifyPaymentReceipt(input.Credential, s.publicKey)
	if err != nil {
		return nil, fmt.Errorf(paymentReceiptDocumentPrefix+"%w", err)
	}
	if doc.ID != "urn:civiclevy:credential:"+input.Serial || doc.Issuer != s.issuer ||
		!slices.Equal(doc.Type, s.paymentReceiptTypes) {
		return nil, errors.New(paymentReceiptDocumentPrefix + "invalid receipt credential")
	}
	symbol, err := receiptQR(input.VerificationURL)
	if err != nil {
		return nil, fmt.Errorf(paymentReceiptDocumentPrefix+"encode verification code: %w", err)
	}
	lines := paymentReceiptLines(doc, input.Number, input.Serial, input.VerificationURL)
	return documentPDF(lines, input.VerificationURL, "Payment receipt", symbol), nil
}

func paymentReceiptLines(doc PaymentReceiptDocument, number, serial, link string) []certificateLine {
	subject := doc.CredentialSubject
	lines := []certificateLine{
		{"H1", "Payment receipt", 28, 731},
		{"P", "Issuer: " + doc.Issuer, 12, 700},
	}
	body := []certificateLine{
		{"P", "Receipt number: " + number, 14, 0},
		{"P", "Reference number: " + subject.ReferenceNumber, 14, 0},
		{"P", "Serial: " + serial, 12, 0},
		{"P", "Channel: " + subject.Channel, 14, 0},
		{"P", "Value date: " + subject.ValueDate, 14, 0},
		{"P", "Amount: " + subject.Amount + " " + subject.Currency, 14, 0},
		{"P", "Document digest: " + subject.Digest, 9, 0},
	}
	if subject.Allocated {
		body = append(body, certificateLine{"H2", "Allocation by liability", 15, 0})
		for _, item := range subject.Allocations {
			body = append(body, certificateLine{"P",
				item.LiabilityReference + " " + item.Component + ": " + item.Amount, 12, 0})
		}
	} else {
		body = append(body, certificateLine{"H2", "Unallocated", 15, 0})
		body = append(body, certificateLine{"P",
			"This payment is held in suspense and is not allocated to a liability.", 12, 0})
	}
	lines = layOutPaymentReceiptLines(lines, body)
	return append(lines,
		certificateLine{"H2", verifyDocumentHeading, 19, 381},
		certificateLine{"P", "Scan the QR code or open the link to check this payment receipt.", 12, 352},
		certificateLine{pdfLinkTag, link, 10, 316})
}

func layOutPaymentReceiptLines(head, body []certificateLine) []certificateLine {
	const top, bottom, maxStep, minStep = 672, 412, 22, 9
	step := maxStep
	if len(body) > 1 {
		step = max(minStep, min(maxStep, (top-bottom)/(len(body)-1)))
	}
	for i := range body {
		body[i].y = top - i*step
	}
	return append(head, body...)
}
