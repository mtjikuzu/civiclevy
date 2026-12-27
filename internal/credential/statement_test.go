package credential

import (
	"maps"
	"strings"
	"testing"
	"time"

	"github.com/mtjikuzu/civiclevy/internal/domain"
)

func TestStatementProofBindsPackTypeAndBalances(t *testing.T) {
	t.Parallel()
	signer, pack := e9aSigner(t)
	pack.Accounting.Statements.CredentialType = "ExampleStatement"
	cutoff := time.Date(2026, 6, 30, 0, 0, 0, 0, time.UTC)
	claims := domain.StatementClaims{
		IssueReference: "SI-example", TaxpayerReference: "TP-1", Cutoff: cutoff,
		ClosingBalance: "7.00", ClosingBalances: map[string]string{"one": "10.00", "two": "-3.00"},
		DocumentSHA256: strings.Repeat("a", 64),
	}
	compact, err := signer.SignStatement(claims, cutoff)
	if err != nil {
		t.Fatal(err)
	}
	got, ok := signer.VerifyStatement(compact)
	if !ok || got.IssueReference != claims.IssueReference || got.TaxpayerReference != claims.TaxpayerReference ||
		!got.Cutoff.Equal(cutoff) || got.DocumentSHA256 != claims.DocumentSHA256 || got.ClosingBalance != claims.ClosingBalance ||
		!maps.Equal(got.ClosingBalances, claims.ClosingBalances) {
		t.Fatalf("statement proof = %+v, valid = %v", got, ok)
	}
	parts := strings.Split(compact, ".")
	parts[2] = flipOneByte(t, parts[2])
	for _, invalid := range []string{"", strings.Join(parts, ".")} {
		if _, ok := signer.VerifyStatement(invalid); ok {
			t.Fatal("invalid proof accepted")
		}
	}
	pack.Accounting.Statements.CredentialType = "DifferentStatement"
	if _, ok := signer.VerifyStatement(compact); ok {
		t.Fatal("accepted a different pack type")
	}
	claims.ClosingBalances = nil
	if _, err := signer.SignStatement(claims, cutoff); err == nil {
		t.Fatal("signed without account balances")
	}
}

func TestStatementVerificationCode(t *testing.T) {
	t.Parallel()
	signer, pack := e9aSigner(t)
	link := pack.Credential.PublicOrigin() + "/api/v1/statement-issues/SI-example/verification"
	image, err := signer.StatementQR(link)
	if err != nil {
		t.Fatal(err)
	}
	assertReceiptPDFEmbedsQR(t, []byte(image), link)
	if _, err := signer.StatementQR(""); err == nil {
		t.Fatal("encoded an empty verification URL")
	}
}
