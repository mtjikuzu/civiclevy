package domain

import "time"

// StatementClaims binds the signed balances to a single fixed PDF.
type StatementClaims struct {
	IssueReference    string            `json:"issue_reference"`
	TaxpayerReference string            `json:"taxpayer_reference"`
	Cutoff            time.Time         `json:"cutoff"`
	ClosingBalance    string            `json:"closing_balance"`
	ClosingBalances   map[string]string `json:"closing_balances"`
	DocumentSHA256    string            `json:"document_sha256"`
}
