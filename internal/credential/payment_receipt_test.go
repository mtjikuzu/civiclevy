package credential

import (
	"bytes"
	"crypto/ed25519"
	"encoding/hex"
	"encoding/json"
	"errors"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/mtjikuzu/civiclevy/internal/countrypack"
)

func paymentReceiptTestInput() PaymentReceiptInput {
	return PaymentReceiptInput{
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
		Allocations: []PaymentReceiptAllocation{{
			LiabilityReference: "LIAB-1", Component: "TAXLB", Amount: "125.25",
		}},
		Digest: strings.Repeat("ab", 32),
	}
}

func signTestPaymentReceipt(t *testing.T, signer *Signer) SignedPaymentReceipt {
	t.Helper()
	signed, err := signer.SignPaymentReceipt(paymentReceiptTestInput())
	if err != nil {
		t.Fatalf("SignPaymentReceipt: %v", err)
	}
	return signed
}

func TestSignedPaymentReceiptRoundTrip(t *testing.T) {
	t.Parallel()
	signer, pack := e9aSigner(t)
	input := paymentReceiptTestInput()
	signed, err := signer.SignPaymentReceipt(input)
	if err != nil {
		t.Fatalf("SignPaymentReceipt: %v", err)
	}
	prefix := pack.Credential.PaymentReceiptSerialPrefix + "-"
	if !strings.HasPrefix(signed.Serial, prefix) {
		t.Fatalf("serial = %q, want prefix %q", signed.Serial, prefix)
	}
	if !reflect.DeepEqual(signed.Document.Type, pack.Credential.PaymentReceiptTypes) {
		t.Fatalf("types = %v", signed.Document.Type)
	}
	verified, err := VerifyPaymentReceipt(signed.Compact, signer.PublicKey())
	if err != nil {
		t.Fatalf("VerifyPaymentReceipt: %v", err)
	}
	if !reflect.DeepEqual(verified, signed.Document) {
		t.Fatalf("verified document = %+v, want %+v", verified, signed.Document)
	}
	subject := verified.CredentialSubject
	if subject.Number != input.Number || subject.PaymentReference != input.PaymentReference ||
		subject.ReferenceNumber != input.ReferenceNumber || subject.Channel != input.Channel ||
		subject.ValueDate != input.ValueDate || subject.Amount != input.Amount ||
		subject.Currency != input.Currency || !subject.Allocated ||
		!reflect.DeepEqual(subject.Allocations, input.Allocations) ||
		subject.Digest != input.Digest || subject.IssuedAt != "2027-01-05T09:00:00Z" {
		t.Fatalf("receipt subject = %+v", subject)
	}
	if verified.Issuer != pack.Credential.Issuer || verified.ID != "urn:civiclevy:credential:"+signed.Serial {
		t.Fatalf("receipt envelope = %+v", verified)
	}
	method, ok := signer.VerifyPaymentReceipt(signed.Compact)
	if !ok || method.ID != verified.ID {
		t.Fatalf("signer VerifyPaymentReceipt = %+v/%v", method, ok)
	}
	changed := *pack
	changed.Credential.PaymentReceiptTypes = []string{"VerifiableCredential", "OtherReceipt"}
	otherSigner, err := NewSigner(&changed)
	if err != nil {
		t.Fatalf("other pack signer: %v", err)
	}
	if _, ok := otherSigner.VerifyPaymentReceipt(signed.Compact); ok {
		t.Fatal("accepted a receipt outside the pack type")
	}
	var nilSigner *Signer
	if _, ok := nilSigner.VerifyPaymentReceipt(signed.Compact); ok {
		t.Fatal("nil signer accepted a receipt")
	}
}

func TestSignedPaymentReceiptTrimsAndKeepsSerialStable(t *testing.T) {
	t.Parallel()
	signer, _ := e9aSigner(t)
	first, err := signer.SignPaymentReceipt(paymentReceiptTestInput())
	if err != nil {
		t.Fatalf("first: %v", err)
	}
	input := paymentReceiptTestInput()
	input.IssuanceKey = "  payment-1  "
	input.Number = "  payment-receipt-000001  "
	input.Channel = " bank_transfer "
	input.ValueDate = " 2026-12-15 "
	input.Amount = " 125.25 "
	input.Digest = " " + strings.Repeat("ab", 32) + " "
	input.Allocations[0].LiabilityReference = " LIAB-1 "
	second, err := signer.SignPaymentReceipt(input)
	if err != nil {
		t.Fatalf("second: %v", err)
	}
	if second.Serial != first.Serial || second.Compact != first.Compact {
		t.Fatalf("stable serial mismatch first=%+v second=%+v", first, second)
	}
	unallocated := paymentReceiptTestInput()
	unallocated.Allocated = false
	unallocated.Allocations = nil
	signed, err := signer.SignPaymentReceipt(unallocated)
	if err != nil {
		t.Fatalf("unallocated sign: %v", err)
	}
	if signed.Document.CredentialSubject.Allocated ||
		len(signed.Document.CredentialSubject.Allocations) != 0 {
		t.Fatalf("unallocated subject = %+v", signed.Document.CredentialSubject)
	}
}

func TestSignedPaymentReceiptInputValidation(t *testing.T) {
	t.Parallel()
	signer, _ := e9aSigner(t)
	valid := paymentReceiptTestInput()
	var nilSigner *Signer
	if signed, err := nilSigner.SignPaymentReceipt(valid); err == nil || signed.Serial != "" {
		t.Fatalf("nil signer = %+v/%v, want error", signed, err)
	}
	if signed, err := (&Signer{}).SignPaymentReceipt(valid); err == nil || signed.Serial != "" {
		t.Fatalf("empty signer = %+v/%v, want error", signed, err)
	}
	cases := []struct {
		name   string
		mutate func(*PaymentReceiptInput)
	}{
		{name: "blank issuance key", mutate: func(i *PaymentReceiptInput) { i.IssuanceKey = " " }},
		{name: "blank number", mutate: func(i *PaymentReceiptInput) { i.Number = " " }},
		{name: "blank payment reference", mutate: func(i *PaymentReceiptInput) { i.PaymentReference = " " }},
		{name: "blank channel", mutate: func(i *PaymentReceiptInput) { i.Channel = " " }},
		{name: "blank value date", mutate: func(i *PaymentReceiptInput) { i.ValueDate = " " }},
		{name: "invalid value date", mutate: func(i *PaymentReceiptInput) { i.ValueDate = invalidDateLiteral }},
		{name: "blank amount", mutate: func(i *PaymentReceiptInput) { i.Amount = " " }},
		{name: "blank currency", mutate: func(i *PaymentReceiptInput) { i.Currency = " " }},
		{name: "zero issued at", mutate: func(i *PaymentReceiptInput) { i.IssuedAt = time.Time{} }},
		{name: "blank digest", mutate: func(i *PaymentReceiptInput) { i.Digest = " " }},
		{name: "short digest", mutate: func(i *PaymentReceiptInput) { i.Digest = "abcd" }},
		{name: "incomplete allocation", mutate: func(i *PaymentReceiptInput) {
			i.Allocations = []PaymentReceiptAllocation{{LiabilityReference: "LIAB-1"}}
		}},
		{name: "unallocated with allocation", mutate: func(i *PaymentReceiptInput) { i.Allocated = false }},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			input := valid
			input.Allocations = append([]PaymentReceiptAllocation(nil), valid.Allocations...)
			tc.mutate(&input)
			if signed, err := signer.SignPaymentReceipt(input); err == nil ||
				signed.Serial != "" || signed.Compact != "" {
				t.Fatalf("SignPaymentReceipt with %s = %+v/%v, want error", tc.name, signed, err)
			}
		})
	}
	failing := *signer
	failing.marshal = func(any) ([]byte, error) { return nil, errors.New("encode failed") }
	if signed, err := failing.SignPaymentReceipt(valid); err == nil || signed.Serial != "" {
		t.Fatalf("marshal failure = %+v/%v, want error", signed, err)
	}
}

func TestPaymentReceiptVerifyRejectsForeignKeysAndTampering(t *testing.T) {
	t.Parallel()
	signer, pack := e9aSigner(t)
	seed := bytes.Repeat([]byte{0x02}, ed25519.SeedSize)
	otherPrivate := ed25519.NewKeyFromSeed(seed)
	otherPublic := otherPrivate.Public().(ed25519.PublicKey)
	otherPack := *pack
	otherPack.Credential.SigningSeed = hex.EncodeToString(seed)
	otherPack.Credential.PublicKey = hex.EncodeToString(otherPublic)
	otherSigner, err := NewSigner(&otherPack)
	if err != nil {
		t.Fatalf("other signer: %v", err)
	}
	original := signTestPaymentReceipt(t, signer)
	if _, err := VerifyPaymentReceipt(original.Compact, otherSigner.PublicKey()); err == nil {
		t.Fatal("receipt signed by another key verified, want failure")
	}
	foreign := signTestPaymentReceipt(t, otherSigner)
	if _, err := VerifyPaymentReceipt(foreign.Compact, signer.PublicKey()); err == nil {
		t.Fatal("foreign receipt verified with pack key, want failure")
	}
	for _, part := range []int{1, 2} {
		altered := mutateCompactPart(t, original.Compact, part)
		if _, err := VerifyPaymentReceipt(altered, signer.PublicKey()); err == nil {
			t.Fatalf("receipt with altered part %d verified, want failure", part)
		}
	}
	if _, err := VerifyPaymentReceipt(original.Compact, nil); err == nil {
		t.Fatal("nil verification key accepted")
	}
	if _, err := VerifyPaymentReceipt(original.Compact,
		ed25519.PublicKey(make([]byte, ed25519.PublicKeySize-1))); err == nil {
		t.Fatal("short verification key accepted")
	}
	for _, compact := range []string{"", "a.b", "a.b.c.d", ".b.c", "a..c", "a.b."} {
		if _, err := VerifyPaymentReceipt(compact, signer.PublicKey()); err == nil {
			t.Fatalf("malformed receipt %q verified", compact)
		}
	}
}

func TestPaymentReceiptDocumentValidationRules(t *testing.T) {
	t.Parallel()
	signer, _ := e9aSigner(t)
	signed := signTestPaymentReceipt(t, signer)
	header := `{"alg":"EdDSA","typ":"vc+jwt","kid":"key-1"}`
	cases := []struct {
		name   string
		mutate func(*PaymentReceiptDocument)
	}{
		{name: "missing context", mutate: func(d *PaymentReceiptDocument) { d.Context = nil }},
		{name: "missing id", mutate: func(d *PaymentReceiptDocument) { d.ID = "" }},
		{name: "missing issuer", mutate: func(d *PaymentReceiptDocument) { d.Issuer = "" }},
		{name: "missing type", mutate: func(d *PaymentReceiptDocument) { d.Type = nil }},
		{name: "missing verifiable type", mutate: func(d *PaymentReceiptDocument) { d.Type = []string{"PaymentReceiptCredential"} }},
		{name: "invalid validFrom", mutate: func(d *PaymentReceiptDocument) { d.ValidFrom = "not-a-time" }},
		{name: "missing number", mutate: func(d *PaymentReceiptDocument) { d.CredentialSubject.Number = "" }},
		{name: "missing payment reference", mutate: func(d *PaymentReceiptDocument) { d.CredentialSubject.PaymentReference = "" }},
		{name: "missing channel", mutate: func(d *PaymentReceiptDocument) { d.CredentialSubject.Channel = "" }},
		{name: "missing value date", mutate: func(d *PaymentReceiptDocument) { d.CredentialSubject.ValueDate = "" }},
		{name: "invalid value date", mutate: func(d *PaymentReceiptDocument) { d.CredentialSubject.ValueDate = invalidDateLiteral }},
		{name: "missing amount", mutate: func(d *PaymentReceiptDocument) { d.CredentialSubject.Amount = "" }},
		{name: "missing currency", mutate: func(d *PaymentReceiptDocument) { d.CredentialSubject.Currency = "" }},
		{name: "missing issued at", mutate: func(d *PaymentReceiptDocument) { d.CredentialSubject.IssuedAt = "" }},
		{name: "invalid issued at", mutate: func(d *PaymentReceiptDocument) { d.CredentialSubject.IssuedAt = "not-a-time" }},
		{name: "missing digest", mutate: func(d *PaymentReceiptDocument) { d.CredentialSubject.Digest = "" }},
		{name: "short digest", mutate: func(d *PaymentReceiptDocument) { d.CredentialSubject.Digest = "abcd" }},
		{name: "incomplete allocation", mutate: func(d *PaymentReceiptDocument) {
			d.CredentialSubject.Allocations = []PaymentReceiptAllocation{{Component: "TAXLB"}}
		}},
		{name: "unallocated with allocation", mutate: func(d *PaymentReceiptDocument) {
			d.CredentialSubject.Allocated = false
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			doc := signed.Document
			tc.mutate(&doc)
			encoded, err := json.Marshal(doc)
			if err != nil {
				t.Fatalf("marshal document: %v", err)
			}
			compact := e9aSignRaw(t, signer, header, string(encoded))
			if _, err := VerifyPaymentReceipt(compact, signer.PublicKey()); err == nil {
				t.Fatalf("VerifyPaymentReceipt accepted %s", tc.name)
			}
		})
	}
}

func TestPaymentReceiptPDFRendersAndEmbedsVerificationQR(t *testing.T) {
	t.Parallel()
	signer, _ := e9aSigner(t)
	signed := signTestPaymentReceipt(t, signer)
	input := PaymentReceiptPDFInput{
		Number:          signed.Document.CredentialSubject.Number,
		Serial:          signed.Serial,
		Credential:      signed.Compact,
		VerificationURL: "https://registry.example/api/v1/payment-receipts/payment-receipt-000001/verification",
	}
	pdf, err := signer.PaymentReceiptPDF(input)
	if err != nil {
		t.Fatalf("PaymentReceiptPDF: %v", err)
	}
	assertReceiptPDFEmbedsQR(t, pdf, input.VerificationURL)
	for _, field := range []string{
		"(Payment receipt)", "Issuer: " + signed.Document.Issuer,
		"Receipt number: " + input.Number, "Reference number: RF61EXV00018",
		"Channel: bank_transfer", "Value date: 2026-12-15",
		"Amount: 125.25 example", "Allocation by liability",
		"LIAB-1 TAXLB: 125.25", input.VerificationURL,
	} {
		if !bytes.Contains(pdf, []byte(field)) {
			t.Fatalf("PDF missing %q", field)
		}
	}
	again, err := signer.PaymentReceiptPDF(input)
	if err != nil || !bytes.Equal(pdf, again) {
		t.Fatalf("second rendering differs: err=%v equal=%v", err, bytes.Equal(pdf, again))
	}
}

func TestPaymentReceiptPDFErrorsAndUnallocatedText(t *testing.T) {
	t.Parallel()
	signer, _ := e9aSigner(t)
	signed := signTestPaymentReceipt(t, signer)
	valid := PaymentReceiptPDFInput{
		Number: "payment-receipt-000001", Serial: signed.Serial,
		Credential:      signed.Compact,
		VerificationURL: "https://registry.example/api/v1/payment-receipts/payment-receipt-000001/verification",
	}
	unallocated := valid
	unallocated.Credential = signUnallocatedPaymentReceipt(t, signer)
	pdf, err := signer.PaymentReceiptPDF(unallocated)
	if err != nil || !bytes.Contains(pdf, []byte("Unallocated")) {
		t.Fatalf("unallocated PDF err=%v", err)
	}
	var nilSigner *Signer
	if _, err := nilSigner.PaymentReceiptPDF(valid); err == nil {
		t.Fatal("nil signer rendered a receipt")
	}
	for _, mutate := range []func(*PaymentReceiptPDFInput){
		func(i *PaymentReceiptPDFInput) { i.Number = " " },
		func(i *PaymentReceiptPDFInput) { i.Serial = " " },
		func(i *PaymentReceiptPDFInput) { i.Credential = " " },
		func(i *PaymentReceiptPDFInput) { i.VerificationURL = " " },
		func(i *PaymentReceiptPDFInput) { i.Credential = mutateCompactPart(t, valid.Credential, 2) },
		func(i *PaymentReceiptPDFInput) { i.Serial = "CLPAYRECEIPT-WRONG" },
	} {
		input := valid
		mutate(&input)
		if _, err := signer.PaymentReceiptPDF(input); err == nil {
			t.Fatalf("PaymentReceiptPDF accepted invalid input %+v", input)
		}
	}
}

func signUnallocatedPaymentReceipt(t *testing.T, signer *Signer) string {
	t.Helper()
	input := paymentReceiptTestInput()
	input.Allocated = false
	input.Allocations = nil
	signed, err := signer.SignPaymentReceipt(input)
	if err != nil {
		t.Fatalf("sign unallocated receipt: %v", err)
	}
	return signed.Compact
}

func TestNewSignerRequiresPaymentReceiptPolicy(t *testing.T) {
	t.Parallel()
	pack := e9aPack(t)
	cases := []struct {
		name   string
		mutate func(*countrypack.CredentialPolicy)
	}{
		{name: "missing payment receipt types", mutate: func(p *countrypack.CredentialPolicy) {
			p.PaymentReceiptTypes = nil
		}},
		{name: "missing payment receipt prefix", mutate: func(p *countrypack.CredentialPolicy) {
			p.PaymentReceiptSerialPrefix = ""
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			copyPack := *pack
			tc.mutate(&copyPack.Credential)
			if signer, err := NewSigner(&copyPack); err == nil || signer != nil {
				t.Fatalf("NewSigner with %s = %v/%v, want error", tc.name, signer, err)
			}
		})
	}
}
