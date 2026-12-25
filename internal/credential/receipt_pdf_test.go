package credential

import (
	"bytes"
	"fmt"
	"image"
	"image/draw"
	"strconv"
	"strings"
	"testing"

	"github.com/makiuchi-d/gozxing"
	"github.com/makiuchi-d/gozxing/qrcode"
)

func flipOneByte(t *testing.T, value string) string {
	t.Helper()
	if value == "" {
		t.Fatal("empty credential segment")
	}
	replacement := "A"
	if value[0] == 'A' {
		replacement = "B"
	}
	return replacement + value[1:]
}

func receiptPDFInput(signed SignedReceipt, reference, kind string) FilingReceiptPDFInput {
	return FilingReceiptPDFInput{
		Reference:       reference,
		Kind:            kind,
		Serial:          signed.Serial,
		Credential:      signed.Compact,
		VerificationURL: "https://registry.example/api/v1/filing-receipts/" + reference + "/verification",
	}
}

func decodeQRImage(t *testing.T, symbol image.Image) string {
	t.Helper()
	bitmap, err := gozxing.NewBinaryBitmapFromImage(symbol)
	if err != nil {
		t.Fatalf("read QR bitmap: %v", err)
	}
	result, err := qrcode.NewQRCodeReader().Decode(bitmap,
		map[gozxing.DecodeHintType]any{gozxing.DecodeHintType_PURE_BARCODE: true})
	if err != nil {
		t.Fatalf("decode QR: %v", err)
	}
	return result.GetText()
}

func assertReceiptPDFEmbedsQR(t *testing.T, pdf []byte, link string) {
	t.Helper()
	symbol, err := receiptQR(link)
	if err != nil {
		t.Fatalf("encode receipt QR: %v", err)
	}
	if decoded := decodeQRImage(t, symbol); decoded != link {
		t.Fatalf("receipt QR = %q, want %q", decoded, link)
	}
	gray := image.NewGray(symbol.Bounds())
	draw.Draw(gray, gray.Bounds(), symbol, symbol.Bounds().Min, draw.Src)
	if !bytes.Contains(pdf, gray.Pix) {
		t.Fatal("PDF does not embed the receipt verification QR symbol")
	}
}

func assertReceiptPDFFields(t *testing.T, pdf []byte, signed SignedReceipt,
	input FilingReceiptPDFInput, title string,
) {
	t.Helper()
	if !bytes.HasPrefix(pdf, []byte("%PDF-1.7\n")) {
		t.Fatalf("document does not start with PDF header: %q", pdf[:min(len(pdf), 16)])
	}
	subject := signed.Document.CredentialSubject
	fields := []string{
		"(" + title + ")",
		"Issuer: " + signed.Document.Issuer,
		"Receipt reference: " + input.Reference,
		"Serial: " + input.Serial,
		"Return type: " + subject.ReturnType,
		"Period: " + subject.PeriodStart + " to " + subject.PeriodEnd,
		"Version: " + strconv.Itoa(subject.Version),
		"Taxpayer reference: " + subject.Taxpayer,
		"Filed at: " + subject.FiledAt,
		"Filed on: " + subject.FiledOn,
		"Digest: " + subject.Digest,
		input.VerificationURL,
		"/Figure <</MCID",
		"/QR Do",
	}
	for _, field := range fields {
		var found bool
		_, pdf, found = bytes.Cut(pdf, []byte(field))
		if !found {
			t.Fatalf("missing or out of order %q", field)
		}
	}
}

func TestFilingReceiptPDFRendersStoredReceiptWithVerificationQR(t *testing.T) {
	t.Parallel()
	signer, pack := e9aSigner(t)
	if got := pack.Credential.PublicOrigin(); got != "https://registry.example" {
		t.Fatalf("public origin = %q, want https://registry.example", got)
	}
	signed := signTestReceipt(t, signer)
	input := receiptPDFInput(signed, "receipt-000001", KindFilingReceipt)
	pdf, err := signer.FilingReceiptPDF(input)
	if err != nil {
		t.Fatalf("FilingReceiptPDF: %v", err)
	}
	assertReceiptPDFFields(t, pdf, signed, input, "Filing receipt")
	assertReceiptPDFEmbedsQR(t, pdf, input.VerificationURL)
	again, err := signer.FilingReceiptPDF(input)
	if err != nil || !bytes.Equal(pdf, again) {
		t.Fatalf("second rendering differs: err=%v equal=%v", err, bytes.Equal(pdf, again))
	}
}

func TestFilingReceiptPDFRendersFactOfFilingReceipt(t *testing.T) {
	t.Parallel()
	signer, _ := e9aSigner(t)
	input := receiptTestInput()
	input.Kind = KindFactOfFilingReceipt
	signed, err := signer.SignReceipt(input)
	if err != nil {
		t.Fatalf("SignReceipt: %v", err)
	}
	doc := receiptPDFInput(signed, "receipt-000002", KindFactOfFilingReceipt)
	pdf, err := signer.FilingReceiptPDF(doc)
	if err != nil {
		t.Fatalf("FilingReceiptPDF: %v", err)
	}
	assertReceiptPDFFields(t, pdf, signed, doc, "Fact of filing receipt")
	assertReceiptPDFEmbedsQR(t, pdf, doc.VerificationURL)
}

func TestFilingReceiptPDFVerificationQRFitsLongReferences(t *testing.T) {
	t.Parallel()
	signer, _ := e9aSigner(t)
	signed := signTestReceipt(t, signer)
	references := []string{"receipt-000001", "receipt-123456789012345"}
	for _, reference := range references {
		input := receiptPDFInput(signed, reference, KindFilingReceipt)
		pdf, err := signer.FilingReceiptPDF(input)
		if err != nil {
			t.Fatalf("%s: FilingReceiptPDF: %v", reference, err)
		}
		assertReceiptPDFEmbedsQR(t, pdf, input.VerificationURL)
	}
}

func TestFilingReceiptPDFRefusesUntrustedStoredCredential(t *testing.T) {
	t.Parallel()
	signer, _ := e9aSigner(t)
	signed := signTestReceipt(t, signer)
	valid := receiptPDFInput(signed, "receipt-000001", KindFilingReceipt)

	other := *signer
	other.issuer = "did:example:other-registry"
	if pdf, err := other.FilingReceiptPDF(valid); err == nil || pdf != nil {
		t.Fatalf("rendered receipt from another issuer: %v", err)
	}

	tampered := valid
	parts := strings.Split(valid.Credential, ".")
	parts[1] = flipOneByte(t, parts[1])
	tampered.Credential = strings.Join(parts, ".")
	if pdf, err := signer.FilingReceiptPDF(tampered); err == nil || pdf != nil {
		t.Fatalf("rendered tampered receipt credential: %v", err)
	}

	wrongSerial := valid
	wrongSerial.Serial = "CLRECEIPT-0000000000000000"
	if pdf, err := signer.FilingReceiptPDF(wrongSerial); err == nil || pdf != nil {
		t.Fatalf("rendered receipt with wrong serial: %v", err)
	}

	wrongKind := valid
	wrongKind.Kind = KindFactOfFilingReceipt
	if pdf, err := signer.FilingReceiptPDF(wrongKind); err == nil || pdf != nil {
		t.Fatalf("rendered electronic receipt as fact of filing: %v", err)
	}

	var nilSigner *Signer
	if pdf, err := nilSigner.FilingReceiptPDF(valid); err == nil || pdf != nil {
		t.Fatal("rendered receipt without a signer")
	}
}

func TestFilingReceiptPDFRefusesIncompleteInput(t *testing.T) {
	t.Parallel()
	signer, _ := e9aSigner(t)
	signed := signTestReceipt(t, signer)
	valid := receiptPDFInput(signed, "receipt-000001", KindFilingReceipt)
	mutations := map[string]func(*FilingReceiptPDFInput){
		"missing reference":  func(in *FilingReceiptPDFInput) { in.Reference = " " },
		"missing kind":       func(in *FilingReceiptPDFInput) { in.Kind = "" },
		"unsupported kind":   func(in *FilingReceiptPDFInput) { in.Kind = "paper" },
		"missing serial":     func(in *FilingReceiptPDFInput) { in.Serial = "" },
		"missing credential": func(in *FilingReceiptPDFInput) { in.Credential = "" },
		"missing QR address": func(in *FilingReceiptPDFInput) { in.VerificationURL = "" },
	}
	for name, mutate := range mutations {
		input := valid
		mutate(&input)
		if pdf, err := signer.FilingReceiptPDF(input); err == nil || pdf != nil {
			t.Errorf("%s: rendered %d-byte PDF, want refusal", name, len(pdf))
		}
	}
}

func TestFilingReceiptPDFRefusesUnverifiableQRAddress(t *testing.T) {
	t.Parallel()
	signer, _ := e9aSigner(t)
	signed := signTestReceipt(t, signer)
	input := receiptPDFInput(signed, "receipt-000001", KindFilingReceipt)
	input.VerificationURL = strings.Repeat("h", 8000)
	if pdf, err := signer.FilingReceiptPDF(input); err == nil || pdf != nil {
		t.Fatalf("rendered PDF with an oversized QR payload: %v", err)
	}
}

func TestReceiptPDFFieldsUseStoredCredentialFacts(t *testing.T) {
	t.Parallel()
	signer, _ := e9aSigner(t)
	signed := signTestReceipt(t, signer)
	input := receiptPDFInput(signed, "receipt-000007", KindFilingReceipt)
	doc := signed.Document
	lines := receiptLines(doc, input.Reference, input.Serial, "Filing receipt", input.VerificationURL)
	var printed []string
	for _, line := range lines {
		printed = append(printed, line.text)
	}
	subject := doc.CredentialSubject
	want := []string{
		"Taxpayer reference: " + subject.Taxpayer,
		"Filed on: " + subject.FiledOn,
		fmt.Sprintf("Version: %d", subject.Version),
	}
	for _, line := range want {
		var found bool
		for _, text := range printed {
			if text == line {
				found = true
				break
			}
		}
		if !found {
			t.Fatalf("receipt lines %v do not contain %q", printed, line)
		}
	}
}
