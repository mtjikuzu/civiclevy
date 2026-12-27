package credential

import (
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"time"

	"github.com/mtjikuzu/civiclevy/internal/domain"
)

type statementDocument struct {
	Context   []string               `json:"@context"`
	ID        string                 `json:"id"`
	Type      []string               `json:"type"`
	Issuer    string                 `json:"issuer"`
	ValidFrom time.Time              `json:"validFrom"`
	Subject   domain.StatementClaims `json:"credentialSubject"`
}

func (s *Signer) statementDocument(claims domain.StatementClaims, issuedAt time.Time) statementDocument {
	return statementDocument{
		Context: s.contexts, ID: "urn:civiclevy:credential:" + claims.IssueReference,
		Type:   []string{"VerifiableCredential", s.pack.Accounting.Statements.CredentialType},
		Issuer: s.issuer, ValidFrom: issuedAt.UTC(), Subject: claims,
	}
}

// SignStatement signs the final PDF digest after its verification code is printed.
func (s *Signer) SignStatement(claims domain.StatementClaims, issuedAt time.Time) (string, error) {
	if s.pack.Accounting.Statements.CredentialType == "" || claims.IssueReference == "" ||
		claims.TaxpayerReference == "" || claims.Cutoff.IsZero() || claims.ClosingBalance == "" ||
		len(claims.ClosingBalances) == 0 || len(claims.DocumentSHA256) != 64 || issuedAt.IsZero() {
		return "", errors.New("incomplete statement credential")
	}
	return s.signDocument(s.statementDocument(claims, issuedAt))
}

// VerifyStatement accepts only a statement proof from this issuer and pack.
func (s *Signer) VerifyStatement(compact string) (domain.StatementClaims, bool) {
	parts := strings.SplitN(compact, ".", 3)
	if len(parts) != 3 {
		return domain.StatementClaims{}, false
	}
	payload, err := verifyCompactParts(parts, s.publicKey)
	var doc statementDocument
	if err != nil || json.Unmarshal(payload, &doc) != nil {
		return domain.StatementClaims{}, false
	}
	want := s.statementDocument(doc.Subject, doc.ValidFrom)
	if doc.ID != want.ID || doc.Issuer != want.Issuer || !slices.Equal(doc.Type, want.Type) ||
		!slices.Equal(doc.Context, want.Context) || doc.ValidFrom.IsZero() || len(doc.Subject.ClosingBalances) == 0 {
		return domain.StatementClaims{}, false
	}
	return doc.Subject, true
}

// StatementQR returns a PDF image object for the public verification link.
func (s *Signer) StatementQR(link string) (string, error) {
	symbol, err := receiptQR(link)
	if err != nil {
		return "", err
	}
	return pdfImage(symbol), nil
}
