package credential

import (
	"bytes"
	"context"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/store"
	"github.com/mtjikuzu/civiclevy/internal/store/storetest"
)

func TestRegistrationPDFUsesVerifiedClaimsInReadingOrder(t *testing.T) {
	t.Parallel()
	st := storetest.NewRegistry(t)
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
	lines := certificateLines(Document{CredentialSubject: Subject{PhysicalAddress: address}}, "serial", "link", "Registration certificate")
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

func TestE15aPDFGroupsOnlyThePrintedTIN(t *testing.T) {
	t.Parallel()
	st := storetest.NewRegistry(t)
	const taxpayer = "grouped-pdf"
	seedTaxpayer(t, st, taxpayer)
	pack := e9aPack(t)
	pack.TIN.DisplayPattern = "####-####-#"
	signer, err := NewSigner(pack)
	if err != nil {
		t.Fatal(err)
	}
	req := e9aSignedIssueRequest(t, signer, "registration:grouped", taxpayer)
	req.Signed, err = signer.Sign(IssueInput{IssuanceKey: req.IssuanceKey, Kind: req.Kind, Taxpayer: taxpayer, TIN: "000000012", RegistrationReference: req.RegistrationReference, EffectiveDate: req.EffectiveDate, IssuedAt: testNow})
	if err != nil {
		t.Fatal(err)
	}
	if _, err = IssueSigned(t.Context(), st, req, testNow); err != nil {
		t.Fatal(err)
	}
	_, pdf, err := signer.RegistrationPDF(t.Context(), st, taxpayer, testNow)
	if err != nil || !bytes.Contains(pdf, []byte("0000-0001-2")) || req.Signed.Document.CredentialSubject.TIN != "000000012" {
		t.Fatalf("grouped certificate: %v", err)
	}
}

func TestClosurePDFSurvivesLaterTaxpayerRevocation(t *testing.T) {
	t.Parallel()
	st := storetest.NewRegistry(t)
	const taxpayer = "closed-owner"
	seedTaxpayer(t, st, taxpayer)
	signer, pack := e9aSigner(t)
	cases := []struct{ kind, title, prefix string }{
		{KindNotice, "Deregistration notice", pack.Credential.NoticeSerialPrefix},
		{KindDeregistration, "Deregistration certificate", pack.Credential.DeregistrationSerialPrefix},
	}
	for _, tc := range cases {
		input := IssueInput{Kind: tc.kind, IssuanceKey: tc.kind + ":vat", Taxpayer: taxpayer, TIN: "synthetic", TaxType: "vat", RegistrationReference: "vat-close", EffectiveDate: "2026-06-18", IssuedAt: testNow}
		signed, err := signer.Sign(input)
		if err != nil {
			t.Fatal(err)
		}
		_, err = IssueSigned(t.Context(), st, SignedIssueRequest{Kind: input.Kind, IssuanceKey: input.IssuanceKey, Taxpayer: taxpayer, TaxType: input.TaxType, RegistrationReference: input.RegistrationReference, EffectiveDate: input.EffectiveDate, IssuedAt: testNow, KeyID: signer.KeyID(), Signed: signed}, testNow)
		if err != nil {
			t.Fatal(err)
		}
	}
	err := st.WithTx(t.Context(), func(ctx context.Context, tx pgx.Tx) error {
		if _, err := InvalidateForTaxTypeTx(ctx, tx, taxpayer, "vat", "2026-06-18", testNow); err != nil {
			return err
		}
		_, err := InvalidateForTaxpayerTx(ctx, tx, taxpayer, "2026-06-19", testNow.Add(24*time.Hour))
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range cases {
		serial, pdf, err := signer.ClosurePDF(t.Context(), st, taxpayer, "vat-close", tc.kind, testNow.Add(24*time.Hour))
		if err != nil || !strings.HasPrefix(serial, tc.prefix+"-") {
			t.Fatalf("closure serial %q: %v", serial, err)
		}
		for _, field := range []string{tc.title, "Tax type vat", "18 June 2026", signer.verificationBase + serial} {
			if !bytes.Contains(pdf, []byte(field)) {
				t.Fatalf("missing %q", field)
			}
		}
	}
	assertClosureRefusals(t, st, signer, taxpayer)
}

func assertClosureRefusals(t *testing.T, st *store.Store, signer *Signer, taxpayer string) {
	t.Helper()
	signer.issuer = "other-issuer"
	for _, kind := range []string{KindRegistration, KindNotice, KindDeregistration} {
		if _, pdf, err := signer.ClosurePDF(t.Context(), st, taxpayer, "vat-close", kind, testNow); err == nil || pdf != nil {
			t.Fatalf("rendered untrusted %s", kind)
		}
	}
	if _, pdf, err := signer.ClosurePDF(t.Context(), st, taxpayer, "unknown", KindNotice, testNow); err == nil || pdf != nil {
		t.Fatal("rendered absent notice")
	}
}

func TestRefundPDFRequiresVerifiedUnexpiredOwnerClaims(t *testing.T) {
	t.Parallel()
	st := storetest.NewRegistry(t)
	const taxpayer = "refund-owner"
	seedTaxpayer(t, st, taxpayer)
	signer, _ := e9aSigner(t)
	end := testNow.AddDate(0, 0, 1)
	input := IssueInput{Kind: KindRefund, IssuanceKey: "mission-refund", Taxpayer: taxpayer, TIN: "synthetic", TaxType: "vat", RegistrationReference: "mission", EffectiveDate: testNow.Format(time.DateOnly), IssuedAt: testNow, ValidUntil: &end, Refund: &RefundTerms{Signatories: []string{"A"}, Ceiling: "123.45"}}
	if _, err := signer.Sign(input); err == nil {
		t.Fatal("signed a ceiling without a period")
	}
	input.Refund.Period = "annual"
	signed, err := signer.Sign(input)
	if err != nil {
		t.Fatal(err)
	}
	_, err = IssueSigned(t.Context(), st, SignedIssueRequest{Kind: input.Kind, IssuanceKey: input.IssuanceKey, Taxpayer: taxpayer, TaxType: input.TaxType, RegistrationReference: input.RegistrationReference, EffectiveDate: input.EffectiveDate, IssuedAt: testNow, KeyID: signer.KeyID(), Signed: signed}, testNow)
	if err != nil {
		t.Fatal(err)
	}
	download := func(owner string, day time.Time) ([]byte, error) {
		_, pdf, err := signer.RefundPDF(t.Context(), st, owner, signed.Serial, day)
		return pdf, err
	}
	pdf, err := download(taxpayer, end)
	if err != nil || !bytes.Contains(pdf, []byte("Ceiling period: annual")) || !bytes.Contains(pdf, []byte("Refund ceiling: 123.45")) {
		t.Fatalf("missing signed terms: %v", err)
	}
	if _, err = download("other", end); err == nil {
		t.Fatal("rendered another owner's certificate")
	}
	if _, err = download(taxpayer, end.AddDate(0, 0, 1)); err == nil {
		t.Fatal("rendered expired certificate")
	}
	signer.issuer = "other-issuer"
	if _, err = download(taxpayer, end); err == nil {
		t.Fatal("rendered untrusted certificate")
	}
}
