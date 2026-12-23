package registration

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"strconv"
	"strings"
	"time"

	"github.com/mtjikuzu/civiclevy/internal/domain"
	"github.com/mtjikuzu/civiclevy/internal/party"
)

const (
	registryProvider   = "registry"
	registryPurpose    = "verify change"
	registryFieldPaths = "field_paths"

	holdRegistryInconclusive = "registry_check_inconclusive"

	routeRulePrefix = "profile_change_tier."

	contactPhonePath = "/profile/contact/phone"
	contactEmailPath = "/profile/contact/email"
	channelPhone     = "phone"
	channelEmail     = "email"
	alertSideOld     = "old"
	alertSideNew     = "new"
	alertDispatched  = "dispatched"

	refundStatePending = "pending"
	refundHoldReason   = "tier3_bank_amendment_pending"

	// ClearanceSourceAutomatedMatch records that a definitive automated check
	// cleared a Tier 2 change without human approval.
	ClearanceSourceAutomatedMatch = "automated_match"
	// ClearanceSourceIndependentReview records an independent reviewer decision
	// backed by documentary evidence after a non-definitive automated check.
	ClearanceSourceIndependentReview = "independent_review"
	// ActionTierCleared is the append-only history action for the Tier 2
	// clearance decision that applied the profile change.
	ActionTierCleared           = "amendment_tier_cleared"
	actionCheckPassed           = "cleared by automated match"
	automatedMatchActor         = domain.PrincipalID("system:automated_match")
	evidenceReferencesPointer   = "/evidence_references"
	missingReviewEvidenceDetail = "documentary evidence is required for independent review"
	blankReviewEvidenceDetail   = "evidence references must not be blank"

	reasonReplacementBankRequired  = "replacement_bank_required"
	reasonBankVerificationRequired = "bank_verification_required"
	bankVerificationRequiredDetail = "tier 3 requires passed bank verification"

	// DefaultOneTimeCode is the fixed local stub code accepted for Tier 1
	// self-service verification. Live authentication is out of scope.
	DefaultOneTimeCode = "123456"
)

// BankChangeConflictError refuses a bank profile change with a stable rule and
// the affected profile field. It maps to HTTP 409.
type BankChangeConflictError struct {
	reason string
	detail string
}

// Error implements the error interface.
func (e *BankChangeConflictError) Error() string { return e.detail }

// Unwrap exposes the stable conflict domain code.
func (e *BankChangeConflictError) Unwrap() error { return domain.ErrConflict }

// Reason returns the stable machine reason for the refusal.
func (e *BankChangeConflictError) Reason() string { return e.reason }

// Detail returns the safe human-readable rule detail for the refusal.
func (e *BankChangeConflictError) Detail() string { return e.detail }

func bankChangeConflict(reason, detail string) error {
	return &BankChangeConflictError{reason: reason, detail: detail}
}

// TierRouting is the immutable routing decision recorded for one amendment
// revision: which verification tier applied and which changed fields drove it.
type TierRouting struct {
	Reference            string         `json:"reference"`
	Tier                 int            `json:"tier"`
	Rule                 string         `json:"rule"`
	DriverFields         []string       `json:"driver_fields"`
	FieldTiers           map[string]int `json:"field_tiers"`
	PackVersion          string         `json:"pack_version"`
	OneTimeVerified      bool           `json:"one_time_verified"`
	RegistryCheckOutcome string         `json:"registry_check_outcome"`
	StepUpReference      string         `json:"step_up_reference"`
	EvidenceReferences   []string       `json:"evidence_references"`
	BankDetailsChanged   bool           `json:"bank_details_changed"`
	RefundsHeld          int            `json:"refunds_held"`
	RoutedAt             time.Time      `json:"routed_at"`
	ClearanceSource      string         `json:"clearance_source"`
	ClearedAt            *time.Time     `json:"cleared_at"`
	ClearedBy            string         `json:"cleared_by"`
	Reviewer             string         `json:"reviewer"`
	ReviewEvidence       []string       `json:"review_evidence_references"`
}

// ContactAlert is one out-of-band notice sent to an old or new contact value.
type ContactAlert struct {
	Reference           string    `json:"reference"`
	Application         string    `json:"application"`
	ApplicationRevision int       `json:"application_revision"`
	Party               string    `json:"party"`
	FieldPath           string    `json:"field_path"`
	Channel             string    `json:"channel"`
	Recipient           string    `json:"recipient"`
	Side                string    `json:"side"`
	State               string    `json:"state"`
	DispatchedAt        time.Time `json:"dispatched_at"`
}

// OneTimeCodeVerifier verifies the out-of-band code sent to the new contact.
type OneTimeCodeVerifier interface {
	Verify(ctx context.Context, actor domain.PrincipalID, recipient, code string) error
}

// OneTimeCodeVerifierFunc adapts a function to OneTimeCodeVerifier.
type OneTimeCodeVerifierFunc func(ctx context.Context, actor domain.PrincipalID, recipient, code string) error

// Verify implements OneTimeCodeVerifier.
func (f OneTimeCodeVerifierFunc) Verify(ctx context.Context, actor domain.PrincipalID, recipient, code string) error {
	return f(ctx, actor, recipient, code)
}

type defaultOneTimeCodeVerifier struct {
	code string
}

func (v defaultOneTimeCodeVerifier) Verify(_ context.Context, _ domain.PrincipalID, _, code string) error {
	if strings.TrimSpace(code) != v.code {
		return domain.NewError(domain.CodeInvalid, "one-time code is invalid")
	}
	return nil
}

// StepUpVerifier verifies a step-up authentication proof and returns a safe
// non-secret reference recorded with the amendment route.
type StepUpVerifier interface {
	VerifyStepUp(ctx context.Context, actor domain.PrincipalID, proof string) (string, error)
}

// StepUpVerifierFunc adapts a function to StepUpVerifier.
type StepUpVerifierFunc func(ctx context.Context, actor domain.PrincipalID, proof string) (string, error)

// VerifyStepUp implements StepUpVerifier.
func (f StepUpVerifierFunc) VerifyStepUp(ctx context.Context, actor domain.PrincipalID, proof string) (string, error) {
	return f(ctx, actor, proof)
}

type defaultStepUpVerifier struct{}

func (defaultStepUpVerifier) VerifyStepUp(_ context.Context, _ domain.PrincipalID, proof string) (string, error) {
	trimmed := strings.TrimSpace(proof)
	if trimmed == "" {
		return "", domain.NewError(domain.CodeConflict, "step-up authentication is required")
	}
	sum := sha256.Sum256([]byte(trimmed))
	return "stepup-" + hex.EncodeToString(sum[:]), nil
}

func tierRule(tier int) string {
	if tier == 0 {
		return routeRulePrefix + "none"
	}
	return routeRulePrefix + strconv.Itoa(tier)
}

func normalizeEvidenceReferences(values []string) []string {
	seen := map[string]struct{}{}
	out := make([]string, 0, len(values))
	for _, value := range values {
		trimmed := strings.TrimSpace(value)
		if trimmed == "" {
			continue
		}
		if _, exists := seen[trimmed]; exists {
			continue
		}
		seen[trimmed] = struct{}{}
		out = append(out, trimmed)
	}
	return out
}

func contactValue(profile party.Profile, channel string) string {
	if profile.Contact == nil {
		return ""
	}
	switch channel {
	case channelPhone:
		return strings.TrimSpace(stringValue(profile.Contact.Phone))
	case channelEmail:
		return strings.TrimSpace(stringValue(profile.Contact.Email))
	default:
		return ""
	}
}

type contactChange struct {
	fieldPath string
	channel   string
	before    string
	after     string
}

func contactChanges(base, proposed party.Profile, fieldPaths []string) []contactChange {
	out := make([]contactChange, 0)
	for _, path := range fieldPaths {
		var channel string
		switch path {
		case contactPhonePath:
			channel = channelPhone
		case contactEmailPath:
			channel = channelEmail
		default:
			continue
		}
		out = append(out, contactChange{
			fieldPath: path,
			channel:   channel,
			before:    contactValue(base, channel),
			after:     contactValue(proposed, channel),
		})
	}
	return out
}
