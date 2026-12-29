package countrypack

import (
	"fmt"
	"regexp"
	"slices"
	"strings"
)

// Payment reference kinds understood by the matching patterns. The pure
// payref package uses the same values.
const (
	ReferenceKindISO11649      = "iso11649"
	ReferenceKindDomesticMod97 = "domestic_mod97"
)

const settingPaymentsMatching = "payments.matching.patterns"

// PaymentsPolicy is the Payments section of a country pack. Feature settings
// are added by the items that own them.
type PaymentsPolicy struct {
	VerificationDeposit VerificationDepositPolicy `json:"verificationDeposit"`
	// Approvals maps reviewed Payments target kinds to their schedules.
	Approvals map[string]ApprovalSchedule `json:"approvals,omitempty"`
	// RevenueCodes maps non-tax revenue codes to active general-ledger revenue leaves.
	RevenueCodes map[string]string `json:"revenueCodes,omitempty"`
	// Risk configures the payments.risk rule weights, thresholds and windows.
	Risk PaymentsRiskPolicy `json:"risk"`
	// Channels configures the payment channels available in the edition.
	Channels []PaymentChannel `json:"channels,omitempty"`
	// ChannelReplacementOverlapDays bounds the days a replacement channel may
	// overlap the channel it replaces.
	ChannelReplacementOverlapDays int `json:"channelReplacementOverlapDays,omitempty"`
	// Matching holds the reference patterns used to find payment references in free text.
	Matching MatchingPolicy `json:"matching"`
	// TouristRefunds configures tourist refund eligibility, inspection and payout limits.
	TouristRefunds TouristRefundsPolicy `json:"touristRefunds"`
	// Refunds configures refund intake, payout floors and claim clock policy.
	Refunds RefundsPolicy `json:"refunds"`
}

// MatchingPolicy configures how payment references are found in bank line text.
type MatchingPolicy struct {
	Patterns []ReferencePattern `json:"patterns"`
}

// ReferencePattern is one regular expression that finds candidates of a payref kind.
type ReferencePattern struct {
	Kind    string `json:"kind"`
	Pattern string `json:"pattern"`
}

// VerificationDepositPolicy bounds the small deposits paid to verify a payout account.
type VerificationDepositPolicy struct {
	MaxAmount string `json:"maxAmount"`
}

// Refund intake modes and day kinds accepted by the pack.
const (
	RefundIntakeClaim      = "claim"
	RefundIntakeAssessment = "assessment"
	RefundDayKindCalendar  = "calendar"
	RefundDayKindWorking   = "working"
)

const (
	paymentsRefundsSetting     = "payments.refunds"
	paymentsRefundTypesSetting = paymentsRefundsSetting + ".taxTypes."
)

// RefundsPolicy sets the pack's refund intake, payout floor and claim clock policy.
type RefundsPolicy struct {
	TaxTypes               map[string]RefundTaxPolicy `json:"taxTypes"`
	PauseReasons           []string                   `json:"pauseReasons"`
	InformationRequestDays int                        `json:"informationRequestDays"`
}

// RefundTaxPolicy is one refundable tax type's intake, payout floor and clock limit.
type RefundTaxPolicy struct {
	IntakeMode  string `json:"intakeMode"`
	PayoutFloor string `json:"payoutFloor"`
	LimitDays   int    `json:"limitDays"`
	DayKind     string `json:"dayKind"`
}

func (p *Pack) checkPayments() error {
	if _, err := p.VerificationDepositMaxMinor(); err != nil {
		return invalid("payments.verificationDeposit.maxAmount", reasonInvalidThreshold)
	}
	if err := p.checkRevenueCodes(); err != nil {
		return err
	}
	if err := p.checkMatching(); err != nil {
		return err
	}
	if err := p.checkPaymentsRisk(); err != nil {
		return err
	}
	if err := p.checkPaymentsApprovals(); err != nil {
		return err
	}
	if err := p.checkPaymentChannels(); err != nil {
		return err
	}
	if err := p.checkPaymentsTouristRefunds(); err != nil {
		return err
	}
	return p.checkPaymentRefunds()
}

func (p *Pack) checkMatching() error {
	patterns := p.Payments.Matching.Patterns
	if len(patterns) == 0 {
		return invalid(settingPaymentsMatching, "missing reference pattern")
	}
	seen := make(map[string]bool, len(patterns))
	for _, raw := range patterns {
		if err := checkReferencePattern(raw); err != nil {
			return err
		}
		key := raw.Kind + "\x00" + raw.Pattern
		if seen[key] {
			return invalid(settingPaymentsMatching, "duplicate reference pattern")
		}
		seen[key] = true
	}
	return nil
}

func checkReferencePattern(raw ReferencePattern) error {
	if raw.Kind != ReferenceKindISO11649 && raw.Kind != ReferenceKindDomesticMod97 {
		return invalid(settingPaymentsMatching, "unknown reference kind")
	}
	if strings.TrimSpace(raw.Pattern) == "" {
		return invalid(settingPaymentsMatching, "empty reference pattern")
	}
	compiled, err := regexp.Compile(raw.Pattern)
	if err != nil {
		return invalid(settingPaymentsMatching, "invalid reference pattern")
	}
	if compiled.MatchString("") {
		return invalid(settingPaymentsMatching, "reference pattern matches empty text")
	}
	return nil
}

func (p *Pack) checkRevenueCodes() error {
	const setting = "payments.revenueCodes"
	for code, accountCode := range p.Payments.RevenueCodes {
		if !validDetailCode(code) || strings.ContainsAny(code, " \t\r\n") {
			return invalid(setting, "invalid revenue code")
		}
		account := p.chartAccount(accountCode)
		if !account.postable() || account.Class != "revenue" || account.TaxpayerLevel {
			return invalid(setting, "revenue code must name an active general-ledger revenue leaf")
		}
	}
	return nil
}

func (p *Pack) checkPaymentRefunds() error {
	refunds := p.Payments.Refunds
	configured := len(refunds.TaxTypes) > 0 || len(refunds.PauseReasons) > 0 || refunds.InformationRequestDays > 0
	if !configured && len(p.Taxes.RefundTypes) == 0 {
		return nil
	}
	if err := p.checkRefundTaxPolicies(); err != nil {
		return err
	}
	if err := refunds.checkPauseReasons(); err != nil {
		return err
	}
	if refunds.InformationRequestDays < 1 {
		return invalid(paymentsRefundsSetting+".informationRequestDays", reasonImpossibleRange)
	}
	return nil
}

func (p *Pack) checkRefundTaxPolicies() error {
	for _, taxType := range p.Taxes.RefundTypes {
		policy, ok := p.Payments.Refunds.TaxTypes[taxType]
		if !ok {
			return invalid(paymentsRefundTypesSetting+taxType, "missing refund policy")
		}
		if err := p.checkRefundTaxPolicy(taxType, policy); err != nil {
			return err
		}
	}
	for taxType := range p.Payments.Refunds.TaxTypes {
		if !slices.Contains(p.Taxes.RefundTypes, taxType) {
			return invalid(paymentsRefundTypesSetting+taxType, "tax type is not refundable")
		}
	}
	return nil
}

func (p *Pack) checkRefundTaxPolicy(taxType string, policy RefundTaxPolicy) error {
	setting := paymentsRefundTypesSetting + taxType
	if !validRefundIntakeMode(policy.IntakeMode) {
		return invalid(setting+".intakeMode", "unknown refund intake mode")
	}
	if _, err := p.MoneyMinor(policy.PayoutFloor); err != nil {
		return invalid(setting+".payoutFloor", reasonInvalidThreshold)
	}
	if policy.LimitDays < 1 {
		return invalid(setting+".limitDays", reasonImpossibleRange)
	}
	if !validRefundDayKind(policy.DayKind) {
		return invalid(setting+".dayKind", "unknown refund day kind")
	}
	return nil
}

func validRefundIntakeMode(mode string) bool {
	return mode == RefundIntakeClaim || mode == RefundIntakeAssessment
}

func validRefundDayKind(kind string) bool {
	return kind == RefundDayKindCalendar || kind == RefundDayKindWorking
}

func (r RefundsPolicy) checkPauseReasons() error {
	setting := paymentsRefundsSetting + ".pauseReasons"
	if len(r.PauseReasons) == 0 {
		return invalid(setting, "missing pause reasons")
	}
	seen := make(map[string]bool, len(r.PauseReasons))
	for _, code := range r.PauseReasons {
		if !lowerCodePattern.MatchString(code) {
			return invalid(setting, "invalid pause reason")
		}
		if seen[code] {
			return invalid(setting, reasonDuplicateCode)
		}
		seen[code] = true
	}
	return nil
}

// RefundTaxPolicy returns the configured refund policy for taxType.
func (p *Pack) RefundTaxPolicy(taxType string) (RefundTaxPolicy, bool) {
	if p == nil {
		return RefundTaxPolicy{}, false
	}
	policy, ok := p.Payments.Refunds.TaxTypes[taxType]
	return policy, ok
}

// RefundPayoutFloorMinor returns taxType's payout floor in minor units.
func (p *Pack) RefundPayoutFloorMinor(taxType string) (int64, error) {
	if p == nil {
		return 0, fmt.Errorf("pack unavailable")
	}
	policy, ok := p.RefundTaxPolicy(taxType)
	if !ok {
		return 0, fmt.Errorf("payments.refunds.taxTypes.%s: missing refund policy", taxType)
	}
	minor, err := p.MoneyMinor(policy.PayoutFloor)
	if err != nil {
		return 0, fmt.Errorf("parse payments.refunds.taxTypes.%s.payoutFloor: %w", taxType, err)
	}
	return minor, nil
}

// HasRefundPauseReason reports whether code may pause a refund clock.
func (p *Pack) HasRefundPauseReason(code string) bool {
	return p != nil && slices.Contains(p.Payments.Refunds.PauseReasons, code)
}

func (p *Pack) chartAccount(code string) *ChartAccount {
	for i := range p.Accounting.Chart {
		if p.Accounting.Chart[i].Code == code {
			return &p.Accounting.Chart[i]
		}
	}
	return nil
}

// RevenueAccount returns the chart account configured for a non-tax revenue code.
func (p *Pack) RevenueAccount(code string) (string, bool) {
	if p == nil {
		return "", false
	}
	return p.Payments.RevenueAccount(code)
}

// RevenueAccount returns the chart account mapped to a non-tax revenue code.
func (p PaymentsPolicy) RevenueAccount(code string) (string, bool) {
	account, ok := p.RevenueCodes[code]
	if !ok || account == "" {
		return "", false
	}
	return account, true
}

// RevenueCodeAccount is an explicit alias for RevenueAccount.
func (p *Pack) RevenueCodeAccount(code string) (string, bool) {
	return p.RevenueAccount(code)
}

// VerificationDepositMaxMinor returns the pack's largest verification deposit in minor units.
func (p *Pack) VerificationDepositMaxMinor() (int64, error) {
	if p == nil {
		return 0, fmt.Errorf("pack unavailable")
	}
	minor, err := parseMoneyMinor(p.Payments.VerificationDeposit.MaxAmount, p.FractionalDigits)
	if err != nil {
		return 0, fmt.Errorf("parse payments.verificationDeposit.maxAmount: %w", err)
	}
	if minor <= 0 {
		return 0, fmt.Errorf("parse payments.verificationDeposit.maxAmount: not positive")
	}
	return minor, nil
}
