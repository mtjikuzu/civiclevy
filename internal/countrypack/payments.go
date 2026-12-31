package countrypack

import (
	"bytes"
	"encoding/json"
	"fmt"
	"math"
	"regexp"
	"slices"
	"strings"
	"time"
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
	// ReceiptCopyReasons lists the reason codes accepted when issuing a receipt copy.
	ReceiptCopyReasons []string `json:"receiptCopyReasons,omitempty"`
	// Risk configures the payments.risk rule weights, thresholds and windows.
	Risk PaymentsRiskPolicy `json:"risk"`
	// SurgeWatch configures the hourly refund claim count baseline.
	SurgeWatch SurgeWatchPolicy `json:"surgeWatch,omitempty"`
	// CashOffice configures the optional counter cash office and its modes.
	CashOffice CashOfficePolicy `json:"cashOffice"`
	// Channels configures the payment channels available in the edition.
	Channels []PaymentChannel `json:"channels,omitempty"`
	// ChannelReplacementOverlapDays bounds the days a replacement channel may
	// overlap the channel it replaces.
	ChannelReplacementOverlapDays int `json:"channelReplacementOverlapDays,omitempty"`
	// Matching identifies bank credits and the reports that clear them.
	Matching MatchingPolicy `json:"matching"`
	// TouristRefunds configures tourist refund eligibility, inspection and payout limits.
	TouristRefunds TouristRefundsPolicy `json:"touristRefunds"`
	// Refunds configures refund intake, payout floors and claim clock policy.
	Refunds RefundsPolicy `json:"refunds"`
	// References configures payment reference number composition.
	References PaymentReferencesPolicy `json:"references"`
	// Orders configures each payment order kind by its kind code.
	Orders map[string]PaymentOrderPolicy `json:"orders"`
	// PayoutAccounts configures the payout account identifier scheme.
	PayoutAccounts PayoutAccountsPolicy `json:"payoutAccounts"`
	// Payouts reserves the payout batch policy section.
	Payouts PayoutsPolicy `json:"payouts"`
	// Reports names the report kinds the Payments module builds daily.
	Reports PaymentsReportsPolicy `json:"reports"`
	// Plans configures the payments.plans policy for instalment plans.
	Plans PaymentsPlansPolicy `json:"plans"`
	// InstructionAnswerMinutes is how long a sent instruction may wait for an answer.
	InstructionAnswerMinutes int `json:"instructionAnswerMinutes,omitempty"`
	// CallbackWindowMinutes is how far a provider callback timestamp may differ
	// from the service clock before it is refused.
	CallbackWindowMinutes int `json:"callbackWindowMinutes,omitempty"`
}

// SurgeWatchPolicy names the hourly refund claim count baseline per tax type.
// A zero baseline leaves surge alerts off.
type SurgeWatchPolicy struct {
	BaselineClaims int `json:"baselineClaims"`
}

// SurgeBaselineClaims returns the configured hourly claim baseline per tax type.
func (p *Pack) SurgeBaselineClaims() int {
	if p == nil {
		return 0
	}
	return p.Payments.SurgeWatch.BaselineClaims
}

// Bank report kinds published by the ledger.
const (
	BankReportStatement    = "statement"
	BankReportIntraday     = "intraday"
	BankReportNotification = "notification"
)

// MatchingPolicy configures reference extraction and bank credit clearance.
type MatchingPolicy struct {
	Patterns []ReferencePattern `json:"patterns"`
	ClearsOn []string           `json:"clearsOn,omitempty"`
}

// Clears keeps statement-only clearance for editions without a report policy.
func (m MatchingPolicy) Clears(kind string) bool {
	if m.ClearsOn == nil {
		return kind == BankReportStatement
	}
	return slices.Contains(m.ClearsOn, kind)
}

// ReferencePattern is one regular expression that finds candidates of a payref kind.
type ReferencePattern struct {
	Kind    string `json:"kind"`
	Pattern string `json:"pattern"`
}

// PayoutAccountsPolicy configures the identifier accepted for payout accounts
// and how many verification attempts an account may use.
type PayoutAccountsPolicy struct {
	Format               FormatSpec `json:"format,omitempty"`
	Identifier           FormatSpec `json:"identifier,omitempty"`
	IdentifierFormat     FormatSpec `json:"identifierFormat,omitempty"`
	AccountIdentifier    FormatSpec `json:"accountIdentifier,omitempty"`
	Scheme               FormatSpec `json:"scheme,omitempty"`
	VerificationAttempts int        `json:"verificationAttempts,omitempty"`
	CoolingDays          int        `json:"coolingDays,omitempty"`
	// ThirdPartyBases lists the bases accepted for a payout account whose
	// holder is not the taxpayer. Empty means third parties are not allowed.
	ThirdPartyBases []string `json:"thirdPartyBases,omitempty"`
	// SharedAccountLimits is the largest number of distinct live taxpayers
	// that may share one payout account blind index before review, by party kind.
	SharedAccountLimits map[string]int `json:"sharedAccountLimits,omitempty"`
}

// AllowsThirdPartyBasis reports whether basis is configured for third-party payout accounts.
func (p PayoutAccountsPolicy) AllowsThirdPartyBasis(basis string) bool {
	return slices.Contains(p.ThirdPartyBases, basis)
}

// DefaultSharedPayoutAccountLimit is the shared payout account limit when the
// pack does not configure one for a party kind. It preserves the single-owner
// behaviour.
const DefaultSharedPayoutAccountLimit = 1

// SharedAccountLimit returns the shared payout account limit for one party kind.
func (p PayoutAccountsPolicy) SharedAccountLimit(kind string) int {
	if limit, ok := p.SharedAccountLimits[kind]; ok && limit > 0 {
		return limit
	}
	return DefaultSharedPayoutAccountLimit
}

// DefaultPayoutAccountVerificationAttempts is the attempt limit used when a
// pack does not configure one.
const DefaultPayoutAccountVerificationAttempts = 3

// VerificationAttemptLimit returns how many checks one payout account may use.
func (p PayoutAccountsPolicy) VerificationAttemptLimit() int {
	if p.VerificationAttempts > 0 {
		return p.VerificationAttempts
	}
	return DefaultPayoutAccountVerificationAttempts
}

func (p PayoutAccountsPolicy) resolvedFormat() FormatSpec {
	for _, candidate := range []FormatSpec{p.Format, p.Identifier, p.IdentifierFormat, p.AccountIdentifier, p.Scheme} {
		if len(candidate.Segments) > 0 {
			return candidate
		}
	}
	return FormatSpec{}
}

// MatchesIdentifier reports whether value matches the pack's payout account scheme.
func (p PayoutAccountsPolicy) MatchesIdentifier(value string) bool {
	return p.resolvedFormat().Matches(value)
}

// PayoutsPolicy configures payout batches and the payment file built for
// each prepared batch. PayingAccount is the debtor account, FileCurrency is
// the three-letter ISO 4217 code written in the file, and MaxInstructions and
// MaxAmount bound one file's instruction count and control sum.
type PayoutsPolicy struct {
	PayingAccount   string `json:"payingAccount"`
	FileCurrency    string `json:"fileCurrency"`
	MaxInstructions int    `json:"maxInstructions"`
	MaxAmount       string `json:"maxAmount"`
}

const (
	settingPaymentsPayouts = "payments.payouts"
	maxPayoutInstructions  = 10000
)

func (p *Pack) checkPayouts() error {
	policy := p.Payments.Payouts
	if !validPayoutFileAccount(policy.PayingAccount) {
		return invalid(settingPaymentsPayouts+".payingAccount", "invalid paying account")
	}
	if !validPayoutFileCurrency(policy.FileCurrency) {
		return invalid(settingPaymentsPayouts+".fileCurrency", "currency must be a three-letter ISO 4217 code")
	}
	if policy.MaxInstructions < 1 || policy.MaxInstructions > maxPayoutInstructions {
		return invalid(settingPaymentsPayouts+".maxInstructions", reasonImpossibleRange)
	}
	minor, err := p.MoneyMinor(policy.MaxAmount)
	if err != nil || minor <= 0 {
		return invalid(settingPaymentsPayouts+".maxAmount", reasonInvalidThreshold)
	}
	return nil
}

func validPayoutFileAccount(value string) bool {
	if len(value) == 0 || len(value) > 34 {
		return false
	}
	for i := range len(value) {
		if value[i] < 'A' || value[i] > 'Z' {
			if value[i] < '0' || value[i] > '9' {
				return false
			}
		}
	}
	return true
}

func validPayoutFileCurrency(value string) bool {
	if len(value) != 3 {
		return false
	}
	for i := range len(value) {
		if value[i] < 'A' || value[i] > 'Z' {
			return false
		}
	}
	return true
}

// DefaultVerificationDepositExpiryDays is how long a micro-deposit code
// remains usable when the pack does not configure a shorter period.
const DefaultVerificationDepositExpiryDays = 7

// VerificationDepositPolicy bounds the small deposits paid to verify a payout
// account and how long their one-time codes remain usable.
type VerificationDepositPolicy struct {
	MaxAmount  string `json:"maxAmount"`
	ExpiryDays int    `json:"expiryDays,omitempty"`
}

// VerificationDepositExpiryDays returns how many statutory days a
// micro-deposit code may be entered after its challenge starts.
func (p VerificationDepositPolicy) VerificationDepositExpiryDays() int {
	if p.ExpiryDays > 0 {
		return p.ExpiryDays
	}
	return DefaultVerificationDepositExpiryDays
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
	AgencyOffsets          AgencyOffsetsPolicy        `json:"agencyOffsets"`
	Enrichment             EnrichmentPolicy           `json:"enrichment,omitempty"`
}

// Enrichment timeout actions accepted by the pack.
const (
	EnrichmentTimeoutRelease = "release"
	EnrichmentTimeoutHold    = "hold"
)

// EnrichmentPolicy lists the refundable tax types whose green claims wait for
// an outside answer, the hours they wait and what happens when none arrives.
type EnrichmentPolicy struct {
	TaxTypes    []string `json:"taxTypes,omitempty"`
	AnswerHours int      `json:"answerHours,omitempty"`
	OnTimeout   string   `json:"onTimeout,omitempty"`
}

const settingEnrichment = paymentsRefundsSetting + ".enrichment"

const settingAgencyOffsets = paymentsRefundsSetting + ".agencyOffsets"

// AgencyOffsetsPolicy switches agency claims on and orders the agencies whose
// claims the pack recognises.
type AgencyOffsetsPolicy struct {
	Enabled     bool     `json:"enabled"`
	AgencyOrder []string `json:"agencyOrder,omitempty"`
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
	if days := p.Payments.VerificationDeposit.ExpiryDays; days < 0 || days > 366 {
		return invalid("payments.verificationDeposit.expiryDays", reasonImpossibleRange)
	}
	checks := []func() error{
		p.checkInstructionAnswerMinutes, p.checkCallbackWindowMinutes, p.checkRevenueCodes,
		p.checkPaymentReferences, p.checkPaymentOrders, p.checkMatching, p.checkPaymentsRisk,
		p.checkPaymentsPlans, p.checkPaymentsApprovals, p.checkPaymentReports,
		p.checkPaymentsCashOffice, p.checkPaymentChannels, p.checkPaymentsTouristRefunds,
		p.checkPaymentRefunds, p.checkPayoutAccounts, p.checkPayouts, p.checkSurgeWatch,
		p.checkReceiptCopyReasons,
	}
	for _, check := range checks {
		if err := check(); err != nil {
			return err
		}
	}
	return nil
}

func (p *Pack) checkSurgeWatch() error {
	if p.Payments.SurgeWatch.BaselineClaims < 0 {
		return invalid("payments.surgeWatch.baselineClaims", reasonImpossibleRange)
	}
	return nil
}

func (p *Pack) checkReceiptCopyReasons() error {
	const setting = "payments.receiptCopyReasons"
	seen := make(map[string]bool, len(p.Payments.ReceiptCopyReasons))
	for _, code := range p.Payments.ReceiptCopyReasons {
		if !lowerCodePattern.MatchString(code) {
			return invalid(setting, "invalid receipt copy reason")
		}
		if seen[code] {
			return invalid(setting, reasonDuplicateCode)
		}
		seen[code] = true
	}
	return nil
}

// HasReceiptCopyReason reports whether code may justify issuing a receipt copy.
func (p *Pack) HasReceiptCopyReason(code string) bool {
	return p != nil && slices.Contains(p.Payments.ReceiptCopyReasons, code)
}

func (p *Pack) checkPayoutAccounts() error {
	if p.Payments.PayoutAccounts.CoolingDays < 0 {
		return invalid("payments.payoutAccounts.coolingDays", reasonImpossibleRange)
	}
	if p.Payments.PayoutAccounts.VerificationAttempts < 0 {
		return invalid("payments.payoutAccounts.verificationAttempts", reasonImpossibleRange)
	}
	if err := p.checkThirdPartyBases(); err != nil {
		return err
	}
	if err := p.checkPayoutAccountSharedLimits(); err != nil {
		return err
	}
	const setting = "payments.payoutAccounts.format"
	return checkFormat(setting, p.Payments.PayoutAccounts.resolvedFormat(), "")
}

func (p *Pack) checkPayoutAccountSharedLimits() error {
	const setting = "payments.payoutAccounts.sharedAccountLimits"
	for kind, limit := range p.Payments.PayoutAccounts.SharedAccountLimits {
		if !isKnownPartyKind(kind) {
			return invalid(setting, "unknown party kind")
		}
		if limit < 1 {
			return invalid(setting, reasonImpossibleRange)
		}
	}
	return nil
}

func (p *Pack) checkThirdPartyBases() error {
	const setting = "payments.payoutAccounts.thirdPartyBases"
	seen := make(map[string]bool, len(p.Payments.PayoutAccounts.ThirdPartyBases))
	for _, basis := range p.Payments.PayoutAccounts.ThirdPartyBases {
		if !lowerCodePattern.MatchString(basis) {
			return invalid(setting, "invalid third-party basis")
		}
		if seen[basis] {
			return invalid(setting, reasonDuplicateCode)
		}
		seen[basis] = true
	}
	return nil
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
	return checkClearingReports(p.Payments.Matching.ClearsOn)
}

func checkClearingReports(kinds []string) error {
	const setting = "payments.matching.clearsOn"
	if kinds != nil && len(kinds) == 0 {
		return invalid(setting, reasonMissingCode)
	}
	for _, kind := range kinds {
		switch kind {
		case BankReportStatement, BankReportIntraday, BankReportNotification:
		default:
			return invalid(setting, "unknown bank report kind")
		}
	}
	return unique(setting, kinds, strings.TrimSpace)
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

// DefaultInstructionAnswerMinutes bounds how long an unanswered instruction waits.
const DefaultInstructionAnswerMinutes = 60

// InstructionAnswerTimeout returns how long a sent instruction may wait for an answer.
func (p *Pack) InstructionAnswerTimeout() time.Duration {
	minutes := DefaultInstructionAnswerMinutes
	if p != nil && p.Payments.InstructionAnswerMinutes > 0 {
		minutes = p.Payments.InstructionAnswerMinutes
	}
	return time.Duration(minutes) * time.Minute
}

func (p *Pack) checkInstructionAnswerMinutes() error {
	minutes := p.Payments.InstructionAnswerMinutes
	if minutes < 0 || int64(minutes) > math.MaxInt64/int64(time.Minute) {
		return invalid("payments.instructionAnswerMinutes", reasonImpossibleRange)
	}
	return nil
}

// DefaultCallbackWindowMinutes bounds how far a provider callback timestamp
// may differ from the service clock when the pack leaves the setting unset.
const DefaultCallbackWindowMinutes = 5

// CallbackWindow returns how far a provider callback timestamp may differ from
// the service clock.
func (p *Pack) CallbackWindow() time.Duration {
	minutes := DefaultCallbackWindowMinutes
	if p != nil && p.Payments.CallbackWindowMinutes > 0 {
		minutes = p.Payments.CallbackWindowMinutes
	}
	return time.Duration(minutes) * time.Minute
}

func (p *Pack) checkCallbackWindowMinutes() error {
	minutes := p.Payments.CallbackWindowMinutes
	if minutes < 0 || int64(minutes) > math.MaxInt64/int64(time.Minute) {
		return invalid("payments.callbackWindowMinutes", reasonImpossibleRange)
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
	configured := len(refunds.TaxTypes) > 0 || len(refunds.PauseReasons) > 0 ||
		refunds.InformationRequestDays > 0 || refunds.AgencyOffsets.Enabled ||
		len(refunds.AgencyOffsets.AgencyOrder) > 0 || len(refunds.Enrichment.TaxTypes) > 0 ||
		refunds.Enrichment.AnswerHours > 0 || refunds.Enrichment.OnTimeout != ""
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
	if err := p.checkRefundAgencyOffsets(); err != nil {
		return err
	}
	return refunds.checkEnrichment(p)
}

func (r RefundsPolicy) checkEnrichment(p *Pack) error {
	enrichment := r.Enrichment
	if len(enrichment.TaxTypes) == 0 {
		if enrichment.AnswerHours == 0 && enrichment.OnTimeout == "" {
			return nil
		}
		return invalid(settingEnrichment, "enrichment requires tax types")
	}
	if enrichment.AnswerHours < 1 || int64(enrichment.AnswerHours) > math.MaxInt64/int64(time.Hour) {
		return invalid(settingEnrichment+".answerHours", reasonImpossibleRange)
	}
	if enrichment.OnTimeout != EnrichmentTimeoutRelease && enrichment.OnTimeout != EnrichmentTimeoutHold {
		return invalid(settingEnrichment+".onTimeout", "unknown timeout action")
	}
	seen := make(map[string]bool, len(enrichment.TaxTypes))
	for _, taxType := range enrichment.TaxTypes {
		if _, ok := p.RefundTaxPolicy(taxType); !ok {
			return invalid(settingEnrichment+".taxTypes", "unknown refundable tax type")
		}
		if seen[taxType] {
			return invalid(settingEnrichment+".taxTypes", reasonDuplicateCode)
		}
		seen[taxType] = true
	}
	return nil
}

// RefundEnrichment returns the enrichment policy when the pack lists taxType.
func (p *Pack) RefundEnrichment(taxType string) (EnrichmentPolicy, bool) {
	if p == nil || !slices.Contains(p.Payments.Refunds.Enrichment.TaxTypes, taxType) {
		return EnrichmentPolicy{}, false
	}
	policy := p.Payments.Refunds.Enrichment
	policy.TaxTypes = slices.Clone(policy.TaxTypes)
	return policy, true
}

// UnmarshalJSON accepts the agency order under its canonical key and the two
// earlier aliases, while still rejecting unknown settings.
func (p *AgencyOffsetsPolicy) UnmarshalJSON(data []byte) error {
	var raw struct {
		Enabled     bool     `json:"enabled"`
		AgencyOrder []string `json:"agencyOrder"`
		Order       []string `json:"order"`
		Agencies    []string `json:"agencies"`
	}
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&raw); err != nil {
		return err
	}
	order, err := agencyOrderValue(raw.AgencyOrder, raw.Order, raw.Agencies)
	if err != nil {
		return err
	}
	p.Enabled = raw.Enabled
	p.AgencyOrder = order
	return nil
}

func agencyOrderValue(candidates ...[]string) ([]string, error) {
	var order []string
	for _, candidate := range candidates {
		if candidate == nil {
			continue
		}
		if order != nil {
			return nil, fmt.Errorf("agency offsets configure one agency order")
		}
		order = candidate
	}
	return order, nil
}

func (p *Pack) checkRefundAgencyOffsets() error {
	policy := p.Payments.Refunds.AgencyOffsets
	if !policy.Enabled && len(policy.AgencyOrder) == 0 {
		return nil
	}
	setting := settingAgencyOffsets + ".agencyOrder"
	if len(policy.AgencyOrder) == 0 {
		return invalid(setting, reasonMissingCode)
	}
	seen := make(map[string]bool, len(policy.AgencyOrder))
	for _, code := range policy.AgencyOrder {
		if !validDetailCode(code) || strings.ContainsAny(code, " \t\r\n") {
			return invalid(setting, "invalid agency code")
		}
		if seen[code] {
			return invalid(setting, reasonDuplicateCode)
		}
		seen[code] = true
		if len(p.Accounting.AgencyPayables) > 0 {
			if _, ok := p.AgencyPayableAccount(code); !ok {
				return invalid(setting, "unknown agency")
			}
		}
	}
	return nil
}

// AgencyOffsetsEnabled reports whether the pack enables agency claims. An
// absent or disabled switch mounts no agency claim route.
func (p *Pack) AgencyOffsetsEnabled() bool {
	return p != nil && p.Payments.Refunds.AgencyOffsets.Enabled
}

// AgencyOffsetOrder returns the pack's ordered agency codes.
func (p *Pack) AgencyOffsetOrder() []string {
	if p == nil {
		return nil
	}
	return slices.Clone(p.Payments.Refunds.AgencyOffsets.AgencyOrder)
}

// HasAgencyOffsetAgency reports whether the pack lists the agency for claims.
func (p *Pack) HasAgencyOffsetAgency(code string) bool {
	return p != nil && slices.Contains(p.Payments.Refunds.AgencyOffsets.AgencyOrder, code)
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

// HasAssessmentRefunds reports whether any tax type uses automatic refund intake.
func (p *Pack) HasAssessmentRefunds() bool {
	for _, policy := range p.Payments.Refunds.TaxTypes {
		if policy.IntakeMode == RefundIntakeAssessment {
			return true
		}
	}
	return false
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

// Payment order kinds configured by the pack.
const (
	OrderKindLiability = "liability"
	OrderKindComposed  = "composed"
	OrderKindPlan      = "plan"
	OrderKindAdvance   = "advance"
	OrderKindAccount   = "account"
	OrderKindNonTax    = "non_tax"
)

// Payment order amount rules configured by the pack.
const (
	AmountRuleExact          = "exact"
	AmountRulePartialAllowed = "partial_allowed"
	AmountRuleOpen           = "open"
)

const (
	referencesSetting      = "payments.references"
	referencePrefixSetting = referencesSetting + ".prefix"
	ordersSetting          = "payments.orders"
	maxISOBodyLength       = 21
)

var (
	referenceSchemeKinds = []string{ReferenceKindISO11649, ReferenceKindDomesticMod97}
	paymentOrderKinds    = []string{OrderKindLiability, OrderKindComposed, OrderKindPlan, OrderKindAdvance, OrderKindAccount, OrderKindNonTax}
	paymentAmountRules   = []string{AmountRuleExact, AmountRulePartialAllowed, AmountRuleOpen}
)

// PaymentReferencesPolicy sets the scheme kind, authority prefix and tax type
// hints used to compose payment reference numbers.
type PaymentReferencesPolicy struct {
	Kind         string            `json:"kind"`
	Prefix       string            `json:"prefix"`
	TaxTypeHints map[string]string `json:"taxTypeHints"`
	// Scheme and SchemeKind mirror Kind for callers that name the scheme.
	Scheme     string `json:"-"`
	SchemeKind string `json:"-"`
	// Hints mirrors TaxTypeHints.
	Hints map[string]string `json:"-"`
}

// UnmarshalJSON accepts the canonical fields and their scheme/hints aliases.
func (r *PaymentReferencesPolicy) UnmarshalJSON(data []byte) error {
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(data, &fields); err != nil {
		return invalid(referencesSetting, "expected a settings object")
	}
	for key := range fields {
		switch key {
		case "kind", "scheme", "schemeKind", "prefix", "taxTypeHints", "hints":
		default:
			return invalid(referencesSetting, "unknown setting")
		}
	}
	var raw struct {
		Kind         string            `json:"kind"`
		Scheme       string            `json:"scheme"`
		SchemeKind   string            `json:"schemeKind"`
		Prefix       string            `json:"prefix"`
		TaxTypeHints map[string]string `json:"taxTypeHints"`
		Hints        map[string]string `json:"hints"`
	}
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&raw); err != nil {
		return invalid(referencesSetting, "invalid settings")
	}
	kind := raw.Kind
	if raw.Scheme != "" {
		kind = raw.Scheme
	}
	if raw.SchemeKind != "" {
		kind = raw.SchemeKind
	}
	hints := raw.TaxTypeHints
	if raw.Hints != nil {
		hints = raw.Hints
	}
	*r = PaymentReferencesPolicy{
		Kind: kind, Prefix: raw.Prefix, TaxTypeHints: hints,
		Scheme: kind, SchemeKind: kind, Hints: hints,
	}
	return nil
}

func (r PaymentReferencesPolicy) effectiveKind() string {
	if r.Kind != "" {
		return r.Kind
	}
	if r.SchemeKind != "" {
		return r.SchemeKind
	}
	return r.Scheme
}

func (r PaymentReferencesPolicy) effectiveHints() map[string]string {
	if r.TaxTypeHints != nil {
		return r.TaxTypeHints
	}
	return r.Hints
}

// PaymentOrderPolicy sets how much a payment may pay toward an order kind and
// how many days the order stays valid. Zero validity days means until closed.
type PaymentOrderPolicy struct {
	AmountRule   string `json:"amountRule"`
	ValidityDays int    `json:"validityDays"`
	// Rule and Days mirror AmountRule and ValidityDays.
	Rule string `json:"-"`
	Days int    `json:"-"`
}

// UnmarshalJSON accepts the canonical fields and their shorter aliases.
func (o *PaymentOrderPolicy) UnmarshalJSON(data []byte) error {
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(data, &fields); err != nil {
		return invalid(ordersSetting, "expected an order policy")
	}
	for key := range fields {
		switch key {
		case "amountRule", "rule", "validityDays", "days":
		default:
			return invalid(ordersSetting, "unknown setting")
		}
	}
	var raw struct {
		AmountRule   string `json:"amountRule"`
		Rule         string `json:"rule"`
		ValidityDays int    `json:"validityDays"`
		Days         int    `json:"days"`
	}
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&raw); err != nil {
		return invalid(ordersSetting, "invalid order policy")
	}
	rule := raw.AmountRule
	if raw.Rule != "" {
		rule = raw.Rule
	}
	days := raw.ValidityDays
	if raw.Days != 0 {
		days = raw.Days
	}
	*o = PaymentOrderPolicy{AmountRule: rule, ValidityDays: days, Rule: rule, Days: days}
	return nil
}

func (o PaymentOrderPolicy) effectiveAmountRule() string {
	if o.AmountRule != "" {
		return o.AmountRule
	}
	return o.Rule
}

func (o PaymentOrderPolicy) effectiveValidityDays() int {
	if o.ValidityDays != 0 || o.Days == 0 {
		return o.ValidityDays
	}
	return o.Days
}

func (p *Pack) checkPaymentReferences() error {
	refs := p.Payments.References
	kind := refs.effectiveKind()
	if !slices.Contains(referenceSchemeKinds, kind) {
		return invalid(referencesSetting+".kind", "unknown scheme kind, allowed names are "+strings.Join(referenceSchemeKinds, ", "))
	}
	if refs.Prefix == "" {
		return invalid(referencePrefixSetting, reasonMissingCode)
	}
	if !validReferencePart(kind, refs.Prefix) {
		return invalid(referencePrefixSetting, "prefix uses characters outside the scheme")
	}
	if kind == ReferenceKindISO11649 && len(refs.Prefix) >= maxISOBodyLength {
		return invalid(referencePrefixSetting, "prefix leaves no room for a reference body")
	}
	return p.checkTaxTypeHints(kind, refs.Prefix, refs.effectiveHints())
}

func (p *Pack) checkTaxTypeHints(kind, prefix string, hints map[string]string) error {
	setting := referencesSetting + ".taxTypeHints"
	if len(hints) == 0 {
		return invalid(setting, reasonMissingCode)
	}
	seen := make(map[string]bool, len(hints))
	for code, hint := range hints {
		if !p.HasTaxType(code) {
			return invalid(setting, "unknown tax type")
		}
		if hint == "" || !validReferencePart(kind, hint) {
			return invalid(setting, "hint uses characters outside the scheme")
		}
		if kind == ReferenceKindISO11649 && len(prefix)+len(hint) >= maxISOBodyLength {
			return invalid(setting, "prefix and hint leave no room for an order number")
		}
		if seen[hint] {
			return invalid(setting, "duplicate tax type hint")
		}
		seen[hint] = true
	}
	return nil
}

func validReferencePart(kind, value string) bool {
	for i := 0; i < len(value); i++ {
		c := value[i]
		if kind == ReferenceKindDomesticMod97 {
			if c < '0' || c > '9' {
				return false
			}
			continue
		}
		if (c < 'A' || c > 'Z') && (c < '0' || c > '9') {
			return false
		}
	}
	return true
}

func (p *Pack) checkPaymentOrders() error {
	if len(p.Payments.Orders) == 0 {
		return invalid(ordersSetting, reasonMissingCode)
	}
	for kind := range p.Payments.Orders {
		if !slices.Contains(paymentOrderKinds, kind) {
			return invalid(ordersSetting, "unknown order kind, allowed names are "+strings.Join(paymentOrderKinds, ", "))
		}
	}
	for _, kind := range paymentOrderKinds {
		order, ok := p.Payments.Orders[kind]
		if !ok {
			return invalid(ordersSetting+"."+kind, reasonMissingCode)
		}
		if err := order.validate(p, kind); err != nil {
			return err
		}
	}
	return nil
}

func (o PaymentOrderPolicy) validate(p *Pack, kind string) error {
	setting := ordersSetting + "." + kind
	if !slices.Contains(paymentAmountRules, o.effectiveAmountRule()) {
		return invalid(setting+".amountRule", "unknown amount rule, allowed names are "+strings.Join(paymentAmountRules, ", "))
	}
	days := o.effectiveValidityDays()
	if days < 0 || (days > 0 && !p.validCalendarSpan(days)) {
		return invalid(setting+".validityDays", "validity days must be zero or positive within the calendar")
	}
	return nil
}

// PaymentOrder returns the configured policy for an order kind.
func (p *Pack) PaymentOrder(kind string) (PaymentOrderPolicy, bool) {
	if p == nil {
		return PaymentOrderPolicy{}, false
	}
	order, ok := p.Payments.Orders[kind]
	return order, ok
}
