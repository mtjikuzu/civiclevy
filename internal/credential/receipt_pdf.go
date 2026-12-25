package credential

import (
	"errors"
	"fmt"
	"image"
	"slices"
	"strconv"
	"strings"

	"github.com/makiuchi-d/gozxing"
	"github.com/makiuchi-d/gozxing/qrcode"
)

// FilingReceiptPDFInput is one stored filing receipt rendered as a document.
// All printed facts come from the signed credential and its stored receipt.
type FilingReceiptPDFInput struct {
	Reference       string
	Kind            string
	Serial          string
	Credential      string
	VerificationURL string
}

// FilingReceiptPDF renders a stored filing receipt through the existing
// document path, with a QR symbol that encodes the public verification address.
func (s *Signer) FilingReceiptPDF(input FilingReceiptPDFInput) ([]byte, error) {
	if s == nil || len(s.publicKey) == 0 {
		return nil, errors.New("receipt document: signer unavailable")
	}
	input.Reference = strings.TrimSpace(input.Reference)
	input.Serial = strings.TrimSpace(input.Serial)
	input.Credential = strings.TrimSpace(input.Credential)
	input.VerificationURL = strings.TrimSpace(input.VerificationURL)
	if input.Reference == "" || input.Serial == "" || input.Credential == "" || input.VerificationURL == "" {
		return nil, errors.New("receipt document: required field missing")
	}
	title, types, err := s.receiptDocumentKind(input.Kind)
	if err != nil {
		return nil, err
	}
	doc, err := VerifyReceipt(input.Credential, s.publicKey)
	if err != nil {
		return nil, fmt.Errorf("receipt document: %w", err)
	}
	if doc.ID != "urn:civiclevy:credential:"+input.Serial || doc.Issuer != s.issuer || !slices.Equal(doc.Type, types) {
		return nil, errors.New("receipt document: invalid receipt credential")
	}
	symbol, err := receiptQR(input.VerificationURL)
	if err != nil {
		return nil, fmt.Errorf("receipt document: encode verification code: %w", err)
	}
	return receiptPDF(doc, input.Reference, input.Serial, title, input.VerificationURL, symbol), nil
}

func (s *Signer) receiptDocumentKind(kind string) (string, []string, error) {
	switch kind {
	case KindFilingReceipt:
		return "Filing receipt", s.filingReceiptTypes, nil
	case KindFactOfFilingReceipt:
		return "Fact of filing receipt", s.factOfFilingReceiptTypes, nil
	default:
		return "", nil, fmt.Errorf("receipt document: unsupported kind %q", kind)
	}
}

// receiptQR chooses the smallest version that holds the public verification
// address, with error correction M and a fixed mask for a stable symbol.
func receiptQR(link string) (image.Image, error) {
	return qrcode.NewQRCodeWriter().Encode(link, gozxing.BarcodeFormat_QR_CODE, 0, 0, map[gozxing.EncodeHintType]any{
		gozxing.EncodeHintType_ERROR_CORRECTION: "M",
		gozxing.EncodeHintType_QR_MASK_PATTERN:  4,
	})
}

func receiptPDF(doc ReceiptDocument, reference, serial, title, link string, symbol image.Image) []byte {
	return documentPDF(receiptLines(doc, reference, serial, title, link), link, title, symbol)
}

func receiptLines(doc ReceiptDocument, reference, serial, title, link string) []certificateLine {
	subject := doc.CredentialSubject
	return []certificateLine{
		{"H1", title, 28, 731},
		{"P", "Issuer: " + doc.Issuer, 12, 694},
		{"P", "Receipt reference: " + reference, 14, 640},
		{"P", "Serial: " + serial, 14, 615},
		{"P", "Return type: " + subject.ReturnType, 14, 590},
		{"P", "Period: " + subject.PeriodStart + " to " + subject.PeriodEnd, 14, 565},
		{"P", "Version: " + strconv.Itoa(subject.Version), 14, 540},
		{"P", "Taxpayer reference: " + subject.Taxpayer, 14, 515},
		{"P", "Filed at: " + subject.FiledAt, 14, 490},
		{"P", "Filed on: " + subject.FiledOn, 14, 465},
		{"P", "Digest: " + subject.Digest, 10, 440},
		{"H2", "Verify this document", 19, 381},
		{"P", "Scan the QR code or open the link to check this filing receipt.", 12, 352},
		{pdfLinkTag, link, 10, 316},
	}
}
