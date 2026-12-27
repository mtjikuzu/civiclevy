package e2e

import (
	"bytes"
	"crypto/sha256"
	"fmt"
	"net/http"
	"testing"
	"time"

	"github.com/mtjikuzu/civiclevy/internal/accounting"
)

func TestJL24SignedStatementVerification(t *testing.T) {
	t.Parallel()
	a := startApp(t, newTestDatabase(t, "jl24").url)
	vat, _ := seedConsolidatedStatement(t, a)
	for _, tc := range []struct{ kind, account, closing string }{
		{"consolidated", "", "37.02"},
		{"interim", vat, "12.34"},
	} {
		t.Run(tc.kind, func(t *testing.T) {
			t.Parallel()
			issue := journeyDecodeResponse[accounting.StatementIssue](t, "issue", journeyStepRequest(t, a,
				"issue", http.MethodPost, accounting.StatementIssuesPath, "accounting-a", accounting.StatementIssueRequest{
					TaxpayerReference: "tp-1", StatementType: tc.kind, AccountReference: tc.account,
					From: "2026-01-01", To: "2026-12-31", Channel: "print", Cutoff: "2026-06-30T00:00:00Z",
				}), http.StatusOK)
			checkPublicStatement(t, a, issue, tc.closing)
		})
	}
}

func checkPublicStatement(t *testing.T, a *app, issue accounting.StatementIssue, closing string) {
	t.Helper()
	path := accounting.StatementIssuesPath + "/" + issue.IssueReference + "/verification"
	verify := func(query string) httpResult {
		return journeyCall(t, a, "verify", http.MethodGet, path+query, "", "")
	}
	result := verify("")
	view := journeyDecodeResponse[struct {
		Valid   bool      `json:"valid"`
		Cutoff  time.Time `json:"cutoff"`
		Closing string    `json:"closing_balance"`
		Digest  string    `json:"document_sha256"`
	}](t, "public verification", result, http.StatusOK)
	if !view.Valid || !view.Cutoff.Equal(issue.Cutoff) || view.Closing != closing || view.Digest != issue.DocumentSHA256 ||
		result.Header.Get("Cache-Control") != "no-store" || bytes.Contains(result.Body, []byte(issue.TaxpayerReference)) {
		t.Fatalf("public verification = %s", result.Body)
	}
	if !bytes.Contains(issue.Document, []byte("/QR Do")) || !bytes.Contains(issue.Document, []byte("Verification code: "+issue.IssueReference)) {
		t.Fatal("missing verification code on statement")
	}
	checkCopy := func() bool {
		query := fmt.Sprintf("?document_sha256=%x", sha256.Sum256(issue.Document))
		return journeyDecodeResponse[struct{ Valid bool }](t, "verify a copy", verify(query), http.StatusOK).Valid
	}
	if !checkCopy() {
		t.Fatal("original statement rejected")
	}
	issue.Document[0] ^= 1
	if checkCopy() {
		t.Fatal("one-byte change accepted")
	}
}
