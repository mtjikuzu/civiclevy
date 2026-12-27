package accounting

import (
	"context"
	"crypto/sha256"
	"fmt"
	"time"

	"github.com/mtjikuzu/civiclevy/internal/domain"
)

// StatementVerification discloses only the signed total, cutoff and digest.
// An invalid proof or copy discloses no statement facts.
type StatementVerification struct {
	Valid          bool       `json:"valid"`
	Cutoff         *time.Time `json:"cutoff,omitempty"`
	ClosingBalance string     `json:"closing_balance,omitempty"`
	DocumentSHA256 string     `json:"document_sha256,omitempty"`
}

func (s StatementIssuer) verify(ctx context.Context, reference string, digests []string) (StatementVerification, error) {
	issue, err := s.readIssue(ctx, s.store, reference)
	if err != nil {
		return StatementVerification{}, err
	}
	if issue.Credential == "" {
		return StatementVerification{}, domain.NewConflict("credential_not_issued", "/issue", "This statement was issued without a credential.")
	}
	if s.signer == nil {
		return StatementVerification{}, domain.ErrUnavailable
	}
	return verifyStatement(s.signer, issue, digests), nil
}

func verifyStatement(signer StatementSigner, issue StatementIssue, digests []string) StatementVerification {
	claims, ok := signer.VerifyStatement(issue.Credential)
	if !ok || claims.IssueReference != issue.IssueReference || claims.TaxpayerReference != issue.TaxpayerReference ||
		!claims.Cutoff.Equal(issue.Cutoff) || claims.ClosingBalance != issue.ClosingBalance ||
		claims.DocumentSHA256 != issue.DocumentSHA256 || claims.DocumentSHA256 != fmt.Sprintf("%x", sha256.Sum256(issue.Document)) {
		return StatementVerification{}
	}
	if len(digests) > 0 && (len(digests) != 1 || digests[0] != claims.DocumentSHA256) {
		return StatementVerification{}
	}
	return StatementVerification{Valid: true, Cutoff: &claims.Cutoff, ClosingBalance: claims.ClosingBalance, DocumentSHA256: claims.DocumentSHA256}
}
