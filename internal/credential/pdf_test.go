package credential

import (
	"bytes"
	"strings"
	"testing"

	"github.com/mtjikuzu/civiclevy/internal/store/storetest"
)

func TestRegistrationPDFUsesVerifiedClaimsInReadingOrder(t *testing.T) {
	t.Parallel()
	st := storetest.New(t)
	const taxpayer = "pdf-owner"
	seedTaxpayer(t, st, taxpayer)
	signer, _ := e9aSigner(t)
	if _, pdf, err := signer.RegistrationPDF(t.Context(), st, taxpayer, testNow); err == nil || pdf != nil {
		t.Fatal("rendered before issuance")
	}
	req := e9aSignedIssueRequest(t, signer, "registration:pdf", taxpayer)
	if _, err := IssueSigned(t.Context(), st, req, testNow); err != nil {
		t.Fatal(err)
	}
	serial, pdf, err := signer.RegistrationPDF(t.Context(), st, taxpayer, testNow)
	if err != nil || serial != req.Signed.Serial {
		t.Fatalf("download %s: %v", serial, err)
	}
	doc := req.Signed.Document
	for _, field := range []string{"(Registration certificate)", doc.Issuer, doc.CredentialSubject.TIN, serial, doc.CredentialSubject.EffectiveDate, doc.ValidFrom, signer.verificationBase + serial, "/Figure <</MCID", "/QR Do"} {
		var found bool
		_, pdf, found = bytes.Cut(pdf, []byte(field))
		if !found {
			t.Fatalf("missing or out of order %q", field)
		}
	}
	signer.issuer = "different-issuer"
	if _, pdf, err := signer.RegistrationPDF(t.Context(), st, taxpayer, testNow); err == nil || pdf != nil {
		t.Fatal("rendered untrusted credential")
	}
}

func TestPDFLiteralEscapesDelimiters(t *testing.T) {
	t.Parallel()
	if got := pdfEscape("a(b)\\c\r\n"); got != `a\(b\)\\c\r\n` {
		t.Fatalf("escaped %q", got)
	}
}

func TestLongPhysicalAddressFitsAboveVerificationRule(t *testing.T) {
	t.Parallel()
	address := strings.Repeat("Example Road, ", 43)
	lines := certificateLines(Document{CredentialSubject: Subject{PhysicalAddress: address}}, "serial", "link")
	var printed strings.Builder
	for _, line := range lines[7 : len(lines)-3] {
		if line.y <= 423 {
			t.Fatal("address extends into verification section")
		}
		printed.WriteString(line.text)
	}
	if printed.String() != address {
		t.Fatal("address truncated")
	}
}
