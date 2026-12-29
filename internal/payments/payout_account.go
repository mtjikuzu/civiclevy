package payments

import (
	"context"
	"crypto/rand"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/mtjikuzu/civiclevy/internal/api"
	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/domain"
)

// Payout account API paths.
const (
	PayoutAccountsPath         = "/api/v1/payout-accounts"
	PayoutAccountPath          = "/api/v1/payout-accounts/{account}"
	TaxpayerPayoutAccountsPath = "/api/v1/taxpayers/{taxpayer_reference}/payout-accounts"
)

// Payout account lifecycle states.
const (
	PayoutAccountStateUnverified = "unverified"
	PayoutAccountStateVerified   = "verified"
	PayoutAccountStateFailed     = "failed"
)

const (
	payoutAccountTargetKind = "payout_account"
	payoutAccountPurpose    = "payout_account"
	payoutAccountIndexKind  = "payout-account"
	payoutAccountIdentifier = "account_identifier"
	payoutAccountHolderName = "holder_name"
	payoutAccountRegistered = "payout_account_registered"
	payoutAccountReadID     = "payout_account_identifier_read"
)

// StepUp is the Payments port for verifying a step-up proof.
type StepUp interface {
	VerifyStepUp(ctx context.Context, actor domain.PrincipalID, proof string) (string, error)
}

// PayoutAccount is the masked view of a registered payout account.
type PayoutAccount struct {
	Reference                 string    `json:"reference"`
	AccountReference          string    `json:"account_reference"`
	TaxpayerReference         string    `json:"taxpayer_reference"`
	AccountIdentifier         string    `json:"account_identifier"`
	AccountIdentifierLastFour string    `json:"account_identifier_last_four"`
	HolderName                string    `json:"holder_name"`
	State                     string    `json:"state"`
	Revision                  int       `json:"revision"`
	CreatedAt                 time.Time `json:"created_at"`
	UpdatedAt                 time.Time `json:"updated_at"`
}

// CreatePayoutAccountRequest registers a taxpayer-owned payout account.
type CreatePayoutAccountRequest struct {
	TaxpayerReference string `json:"taxpayer_reference"`
	AccountIdentifier string `json:"account_identifier"`
	HolderName        string `json:"holder_name"`
	StepUpProof       string `json:"step_up_proof,omitempty"`
}

type payoutValidationError struct {
	Issues []api.FieldError
}

func (e *payoutValidationError) Error() string {
	return "validation failed"
}

func newPayoutValidationError(issues ...api.FieldError) error {
	if len(issues) == 0 {
		return nil
	}
	return &payoutValidationError{Issues: issues}
}

func normalizePayoutIdentifier(raw string, pack *countrypack.Pack) (string, bool) {
	if pack == nil {
		return "", false
	}
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return "", false
	}
	normalized, err := countrypack.NormalizeIdentifier(trimmed)
	if err != nil || normalized == "" {
		return "", false
	}
	if !pack.Payments.PayoutAccounts.MatchesIdentifier(normalized) {
		return "", false
	}
	return normalized, true
}

func normalizeHolderName(raw string) (string, bool) {
	for _, r := range raw {
		if r < 0x20 || r == 0x7f {
			return "", false
		}
	}
	trimmed := strings.Join(strings.Fields(raw), " ")
	if trimmed == "" || utf8.RuneCountInString(trimmed) > 160 {
		return "", false
	}
	return trimmed, true
}

func holderNameMatches(holder string, names []string) bool {
	want := strings.ToLower(strings.Join(strings.Fields(holder), " "))
	for _, name := range names {
		if strings.ToLower(strings.Join(strings.Fields(name), " ")) == want {
			return true
		}
	}
	return false
}

func payoutIdentifierLastFour(identifier string) string {
	runes := []rune(identifier)
	if len(runes) <= 4 {
		return identifier
	}
	return string(runes[len(runes)-4:])
}

func maskPayoutIdentifier(lastFour string, length int) string {
	if length <= 4 {
		return strings.Repeat("*", length)
	}
	return strings.Repeat("*", length-4) + lastFour
}

func newPayoutAccountReference() string {
	return "payout-" + strings.ToLower(rand.Text())
}

func payoutAccountView(row storedPayoutAccount) PayoutAccount {
	return PayoutAccount{
		Reference:                 row.Reference,
		AccountReference:          row.Reference,
		TaxpayerReference:         row.Taxpayer,
		AccountIdentifier:         maskPayoutIdentifier(row.AccountIdentifierLastFour, row.AccountIdentifierLength),
		AccountIdentifierLastFour: row.AccountIdentifierLastFour,
		HolderName:                row.HolderName,
		State:                     row.State,
		Revision:                  row.Revision,
		CreatedAt:                 row.CreatedAt,
		UpdatedAt:                 row.UpdatedAt,
	}
}
