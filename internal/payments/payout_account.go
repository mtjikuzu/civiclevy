package payments

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/mtjikuzu/civiclevy/internal/api"
	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/domain"
)

// Payout account API paths.
const (
	PayoutAccountsPath                  = "/api/v1/payout-accounts"
	PayoutAccountPath                   = "/api/v1/payout-accounts/{account}"
	PayoutAccountVerificationPath       = "/api/v1/payout-accounts/{account}/verification"
	PayoutAccountThirdPartyApprovalPath = "/api/v1/payout-accounts/{account}/third-party-approval"
	TaxpayerPayoutAccountsPath          = "/api/v1/taxpayers/{taxpayer_reference}/payout-accounts"
	PayoutAccountDisputePath            = PayoutAccountPath + "/dispute"
	PayoutAccountSuspensionLiftPath     = PayoutAccountPath + "/suspension-lift"
)

// Payout account lifecycle states.
const (
	PayoutAccountStateUnverified = "unverified"
	PayoutAccountStateVerifying  = "verifying"
	PayoutAccountStateVerified   = "verified"
	PayoutAccountStateRejected   = "rejected"
	PayoutAccountStateFailed     = "failed"
	PayoutAccountStateCoolingOff = "cooling_off"
	PayoutAccountStateSuspended  = "suspended"
	PayoutAccountStateSuperseded = "superseded"
)

// Third-party payout account approval states.
const (
	ThirdPartyApprovalNotRequired = "not_required"
	ThirdPartyApprovalPending     = "pending"
	ThirdPartyApprovalApproved    = "approved"
)

// ThirdPartyApprovalTargetKind is the pack approval schedule kind for a
// payout account whose holder is not the taxpayer.
const ThirdPartyApprovalTargetKind = "third_party_account"

const (
	payoutAccountTargetKind = "payout_account"
	payoutAccountPurpose    = "payout_account"
	payoutAccountIndexKind  = "payout-account"
	payoutAccountIdentifier = "account_identifier"
	payoutAccountHolderName = "holder_name"
	payoutAccountRegistered = "payout_account_registered"
	payoutAccountReadID     = "payout_account_identifier_read"
	payoutCheckRecorded     = "payout_account_verification_recorded"
	payoutCheckConfirmed    = "payout_account_verification_confirmed"
	payoutThirdPartyVote    = "payout_account_third_party_approval"

	payoutVerificationEvidencePointer = "/evidence_sha256"
	payoutBasisPointer                = "/basis"
	payoutAccountStateField           = "state"
	reasonBasisRequired               = "basis_required"

	payoutVerificationMethodBankLetter   = "bank_letter"
	payoutVerificationMethodProvider     = "provider_check"
	payoutVerificationMethodMicroDeposit = "micro_deposit"
	payoutProviderIdentity               = "payee_verifier"
	payoutCheckStatePending              = "pending"
	payoutCodeHashKind                   = "payout-account-micro-deposit-code"
	payoutVerificationDepositPrefix      = "VD-"
)

var payoutAccountTransitions = map[string][]string{
	PayoutAccountStateUnverified: {PayoutAccountStateVerifying},
	PayoutAccountStateVerifying:  {PayoutAccountStateVerified, PayoutAccountStateRejected, PayoutAccountStateCoolingOff},
	PayoutAccountStateCoolingOff: {PayoutAccountStateVerified, PayoutAccountStateSuspended},
	PayoutAccountStateSuspended:  {PayoutAccountStateCoolingOff, PayoutAccountStateVerified},
	PayoutAccountStateVerified:   {PayoutAccountStateSuperseded},
	PayoutAccountStateRejected:   {PayoutAccountStateVerifying},
}

func payoutAccountMove(from, state string) bool {
	return slices.Contains(payoutAccountTransitions[from], state)
}

// PayoutAccountVerificationRequest records a check, confirms one, starts a
// micro-deposit challenge or answers its code.
type PayoutAccountVerificationRequest struct {
	Method         string `json:"method"`
	EvidenceSHA256 string `json:"evidence_sha256,omitempty"`
	Decision       string `json:"decision,omitempty"`
	Code           string `json:"code,omitempty"`
}

func (req PayoutAccountVerificationRequest) normalized() PayoutAccountVerificationRequest {
	req.Method = strings.TrimSpace(req.Method)
	req.EvidenceSHA256 = strings.ToLower(strings.TrimSpace(req.EvidenceSHA256))
	req.Decision = strings.TrimSpace(req.Decision)
	req.Code = normalizePayoutCode(req.Code)
	return req
}

func (req PayoutAccountVerificationRequest) transition(state string) (string, error) {
	var issues []api.FieldError
	if req.Method != "bank_letter" {
		issues = append(issues, api.FieldError{
			Pointer: "/method", Reason: "method_not_allowed",
			Detail: "Only the bank letter method is available for verification.",
		})
	}
	if _, ok := normalizeSHA256(req.EvidenceSHA256); !ok {
		issues = append(issues, evidenceRequiredIssue(
			"Supply the 64-digit hexadecimal SHA-256 hash of the bank letter."))
	}
	if len(issues) > 0 {
		return "", newPayoutValidationError(issues...)
	}
	if state != PayoutAccountStateVerifying && !payoutAccountMove(state, PayoutAccountStateVerifying) {
		return "", payoutAccountStateConflict()
	}
	next := req.Decision
	if next == "" {
		next = PayoutAccountStateVerifying
	}
	if !payoutAccountMove(state, next) || req.Decision == PayoutAccountStateVerifying || next == PayoutAccountStateCoolingOff {
		return "", newPayoutValidationError(api.FieldError{
			Pointer: "/decision", Reason: string(domain.CodeInvalid),
			Detail: "Omit the decision when recording a letter. Choose verified or rejected to confirm it.",
		})
	}
	return next, nil
}

func payoutAccountStateConflict() error {
	return domain.NewConflict(domain.ReasonInvalidState, "/state",
		"This action is unavailable in the account's current state.")
}

func payoutDecisionValidation() error {
	return newPayoutValidationError(api.FieldError{
		Pointer: "/decision", Reason: string(domain.CodeInvalid),
		Detail: "Omit the decision to start a check. Choose verified or rejected to decide a pending check.",
	})
}

// providerTransition validates a provider method request against the account
// state. An empty decision starts a check; verified or rejected decides a
// pending close match.
func (req PayoutAccountVerificationRequest) providerTransition(state string) (string, error) {
	if req.Decision == "" {
		if state != PayoutAccountStateUnverified && state != PayoutAccountStateRejected {
			return "", payoutAccountStateConflict()
		}
		return "", nil
	}
	if state != PayoutAccountStateVerifying {
		if state == PayoutAccountStateUnverified || state == PayoutAccountStateRejected {
			return "", payoutDecisionValidation()
		}
		return "", payoutAccountStateConflict()
	}
	if !payoutAccountMove(state, req.Decision) {
		return "", payoutDecisionValidation()
	}
	return req.Decision, nil
}

// providerCheckStates maps a provider action to the next account and check
// states. Only an unverified or rejected account starts a new check.
func providerCheckStates(from string, action PayeeCheckAction) (string, string, error) {
	if from != PayoutAccountStateUnverified && from != PayoutAccountStateRejected {
		return "", "", payoutAccountStateConflict()
	}
	switch action {
	case PayeeActionVerify:
		return PayoutAccountStateVerified, PayoutAccountStateVerified, nil
	case PayeeActionReview:
		return PayoutAccountStateVerifying, payoutCheckStatePending, nil
	case PayeeActionReject:
		return PayoutAccountStateRejected, PayoutAccountStateRejected, nil
	default:
		return "", "", fmt.Errorf("%w: %q", ErrPayeeVerifierMalformed, action)
	}
}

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
	ThirdPartyBasis           string    `json:"third_party_basis,omitempty"`
	ThirdPartyApprovalState   string    `json:"third_party_approval_state,omitempty"`
	CoolingUntil              string    `json:"cooling_until,omitempty"`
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
	Basis             string `json:"basis,omitempty"`
	EvidenceSHA256    string `json:"evidence_sha256,omitempty"`
}

type payoutValidationError = fieldValidationError

func newPayoutValidationError(issues ...api.FieldError) error {
	return newFieldValidationError(issues...)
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

func normalizeSHA256(raw string) (string, bool) {
	value := strings.ToLower(strings.TrimSpace(raw))
	digest, err := hex.DecodeString(value)
	if err != nil || len(digest) != sha256.Size {
		return "", false
	}
	return value, true
}

func evidenceRequiredIssue(detail string) api.FieldError {
	return api.FieldError{
		Pointer: payoutVerificationEvidencePointer, Reason: "evidence_required", Detail: detail,
	}
}

func normalizeThirdPartyBasis(raw string) string {
	return strings.ToLower(strings.TrimSpace(raw))
}

func validateThirdPartyBasis(raw string, pack *countrypack.Pack) (string, api.FieldError, bool) {
	basis := normalizeThirdPartyBasis(raw)
	if basis == "" || pack == nil || !pack.Payments.PayoutAccounts.AllowsThirdPartyBasis(basis) {
		return "", api.FieldError{
			Pointer: payoutBasisPointer, Reason: reasonBasisRequired,
			Detail: "Choose a third-party basis configured by the pack.",
		}, false
	}
	return basis, api.FieldError{}, true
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

func optionalThirdPartyState(state string) string {
	if state == ThirdPartyApprovalNotRequired {
		return ""
	}
	return state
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
		ThirdPartyBasis:           row.ThirdPartyBasis,
		ThirdPartyApprovalState:   optionalThirdPartyState(row.ThirdPartyApprovalState),
		CoolingUntil:              row.CoolingUntil,
		Revision:                  row.Revision,
		CreatedAt:                 row.CreatedAt,
		UpdatedAt:                 row.UpdatedAt,
	}
}
