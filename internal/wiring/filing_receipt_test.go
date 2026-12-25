package wiring

import (
	"strings"
	"testing"
	"time"

	"github.com/mtjikuzu/civiclevy/internal/clock"
	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/credential"
	"github.com/mtjikuzu/civiclevy/internal/filing"
)

func TestFilingReceiptSignerAdaptsCredentialSigner(t *testing.T) {
	t.Parallel()
	pack, err := countrypack.Default(clock.NewFixedClock(time.Date(2026, 12, 15, 12, 0, 0, 0, time.UTC)))
	if err != nil {
		t.Fatalf("load pack: %v", err)
	}
	signer, err := credential.NewSigner(pack)
	if err != nil {
		t.Fatalf("new signer: %v", err)
	}
	base := filing.ReceiptSigningInput{
		FiledAt:     time.Date(2027, 1, 5, 9, 0, 0, 0, time.UTC),
		IssuanceKey: "filing_receipt:return-1:1",
		Kind:        filing.ReceiptKindElectronic,
		Taxpayer:    "taxpayer-1",
		ReturnType:  "vat_monthly",
		PeriodStart: "2026-12-01",
		PeriodEnd:   "2027-01-01",
		Version:     1,
		Digest:      strings.Repeat("ab", 32),
		FiledOn:     "2027-01-05",
	}
	for _, tc := range []struct {
		kind   string
		prefix string
	}{
		{filing.ReceiptKindElectronic, pack.Credential.FilingReceiptSerialPrefix},
		{filing.ReceiptKindFactOfFiling, pack.Credential.FactOfFilingReceiptSerialPrefix},
	} {
		input := base
		input.Kind = tc.kind
		signed, err := FilingReceiptSigner(signer).SignReceipt(input)
		if err != nil {
			t.Fatalf("sign %s receipt: %v", tc.kind, err)
		}
		if !strings.HasPrefix(signed.Serial, tc.prefix+"-") || signed.Credential == "" {
			t.Fatalf("signed %s receipt = %+v, want prefix %q and credential", tc.kind, signed, tc.prefix)
		}
		document, err := credential.VerifyReceipt(signed.Credential, signer.PublicKey())
		if err != nil {
			t.Fatalf("verify %s receipt: %v", tc.kind, err)
		}
		if document.CredentialSubject.Digest != input.Digest ||
			document.CredentialSubject.FiledOn != input.FiledOn ||
			document.CredentialSubject.Version != input.Version {
			t.Fatalf("verified %s subject = %+v", tc.kind, document.CredentialSubject)
		}
	}
	if _, err := FilingReceiptSigner(nil).SignReceipt(base); err == nil {
		t.Fatal("nil signer accepted receipt")
	}
}

func TestFilingReceiptDocumentRendererAdaptsCredentialSigner(t *testing.T) {
	t.Parallel()
	pack, err := countrypack.Default(clock.NewFixedClock(time.Date(2026, 12, 15, 12, 0, 0, 0, time.UTC)))
	if err != nil {
		t.Fatalf("load pack: %v", err)
	}
	signer, err := credential.NewSigner(pack)
	if err != nil {
		t.Fatalf("new signer: %v", err)
	}
	renderer := FilingReceiptDocumentRenderer(signer)
	for _, kind := range []string{filing.ReceiptKindElectronic, filing.ReceiptKindFactOfFiling} {
		signed, err := FilingReceiptSigner(signer).SignReceipt(filing.ReceiptSigningInput{
			FiledAt:     time.Date(2027, 1, 5, 9, 0, 0, 0, time.UTC),
			IssuanceKey: "filing_receipt:return-1:1:" + kind,
			Kind:        kind,
			Taxpayer:    "taxpayer-1",
			ReturnType:  "vat_monthly",
			PeriodStart: "2026-12-01",
			PeriodEnd:   "2027-01-01",
			Version:     1,
			Digest:      strings.Repeat("ab", 32),
			FiledOn:     "2027-01-05",
		})
		if err != nil {
			t.Fatalf("sign %s receipt: %v", kind, err)
		}
		link := "https://registry.example/api/v1/filing-receipts/receipt-000001/verification"
		pdf, err := renderer.ReceiptPDF(filing.ReceiptDocumentInput{
			Reference: "receipt-000001", Kind: kind, Serial: signed.Serial,
			Credential: signed.Credential, VerificationURL: link,
		})
		if err != nil || !strings.HasPrefix(string(pdf), "%PDF-1.7") ||
			!strings.Contains(string(pdf), link) {
			t.Fatalf("%s receipt document = %q/%v", kind, string(pdf), err)
		}
	}
	if pdf, err := FilingReceiptDocumentRenderer(nil).ReceiptPDF(filing.ReceiptDocumentInput{}); err == nil || pdf != nil {
		t.Fatal("nil signer rendered a receipt document")
	}
}
