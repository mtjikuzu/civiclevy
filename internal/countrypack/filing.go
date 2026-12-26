package countrypack

import "slices"

// Filing window opening points and due-date rule kinds from the pack's filing
// section.
const (
	ReturnOpenPeriodEnd         = "period_end"
	ReturnOpenPeriodStart       = "period_start"
	DueRuleDayOfFollowingMonth  = "day_of_following_month"
	DueRuleDaysAfterPeriodEnd   = "days_after_period_end"
	DueRuleMonthsAfterPeriodEnd = "months_after_period_end"
)

const (
	// FilingDormantKeep keeps filing duties while a taxpayer is dormant.
	FilingDormantKeep = "keep"
	// FilingDormantWaive waives nil-eligible obligations while a taxpayer is
	// dormant.
	FilingDormantWaive = "waive"

	// CaptureModeFront opens data entry at the counter.
	CaptureModeFront = "front"
	// CaptureModeSingle uses one back-office capture pass.
	CaptureModeSingle = "single"
	// CaptureModeDouble uses two independent capture passes.
	CaptureModeDouble = "double"
	// CaptureModeBarcode decodes the return from its barcode payload.
	CaptureModeBarcode = "barcode"

	// IncompleteAttachmentsRefuse refuses a paper return with a missing
	// required attachment.
	IncompleteAttachmentsRefuse = "refuse"
	// IncompleteAttachmentsRecord records the return as incomplete.
	IncompleteAttachmentsRecord = "record"

	maxDueRuleDay          = 31
	maxDueRuleDays         = 366
	maxDueRuleMonths       = 24
	maxExtensionCount      = 100
	maxExtensionNoticeDays = 366
	maxReminderOffsetDays  = 366
	maxGroupMembers        = 1000
	maxBulkItems           = 1000
	maxScheduleRows        = 100000
	maxUploadBytes         = 16 << 20
	suffixCadences         = ".cadences"
)

// FilingPolicy holds the filing settings from the pack.
type FilingPolicy struct {
	Amendments              FilingAmendments            `json:"amendments"`
	Approvals               map[string]ApprovalSchedule `json:"approvals,omitempty"`
	ReturnTypes             []ReturnType                `json:"returnTypes"`
	Definitions             []ReturnDefinition          `json:"definitions,omitempty"`
	ObligationHorizonMonths int                         `json:"obligationHorizonMonths"`
	Reminders               FilingReminders             `json:"reminders"`
	Extensions              FilingExtensions            `json:"extensions"`
	Handoffs                FilingHandoffs              `json:"handoffs"`
	Lateness                FilingLateness              `json:"lateness"`
	FinalReturn             FilingFinalReturn           `json:"finalReturn"`
	NonFilers               FilingNonFilers             `json:"nonFilers"`
	// Refunds holds the pack's refund verification settings.
	Refunds FilingRefunds `json:"refunds"`
	// Paper holds the controlled paper channel policy.
	Paper FilingPaper `json:"paper"`
	// Bulk holds the bulk return submission limits.
	Bulk FilingBulk `json:"bulk"`
	// Schedules holds the pack-wide schedule limits.
	Schedules FilingSchedules `json:"schedules"`
	// Uploads holds the file upload limits.
	Uploads FilingUploads `json:"uploads"`
	// DormantPolicy is keep (the default) or waive while a taxpayer is
	// dormant.
	DormantPolicy string `json:"dormantPolicy,omitempty"`
	// ReliefHoldFreshnessMinutes is how old Filing's relief hold checkpoint
	// may be relative to a run's cutoff and still count as fresh.
	ReliefHoldFreshnessMinutes int `json:"reliefHoldFreshnessMinutes"`
}

// FilingHandoffs holds the pack's liability handoff settings.
type FilingHandoffs struct {
	// StalledAfterDays is how many statutory local days a requested handoff
	// may wait before it is shown as stalled.
	StalledAfterDays int `json:"stalledAfterDays"`
}

// FilingBulk holds the pack's bulk return submission limits.
type FilingBulk struct {
	// MaxItems is the largest number of return payloads one batch may carry.
	MaxItems int `json:"maxItems"`
}

// FilingSchedules holds the pack-wide schedule limits.
type FilingSchedules struct {
	MaxRows int `json:"maxRows"`
}

// FilingUploads holds the pack's file upload limits.
type FilingUploads struct {
	// MaxBytes is the largest accepted import or upload file in bytes.
	MaxBytes int64 `json:"maxBytes"`
}

// FilingPaper holds the pack's paper channel settings. Mandatory electronic
// segments must file by an electronic channel rather than at the counter.
type FilingPaper struct {
	MaxBatchSize                int      `json:"maxBatchSize"`
	MandatoryElectronicSegments []string `json:"mandatoryElectronicSegments,omitempty"`
	StampBackdateDays           int      `json:"stampBackdateDays"`
	IncompleteAttachments       string   `json:"incompleteAttachments"`
}

// RequiresElectronicFiling reports whether the segment must file by an
// electronic channel rather than at the counter.
func (p *Pack) RequiresElectronicFiling(segment string) bool {
	return p != nil && segment != "" && slices.Contains(p.Filing.Paper.MandatoryElectronicSegments, segment)
}

// FilingLateness holds the window for counting earlier late filings.
type FilingLateness struct {
	LookbackMonths int `json:"lookbackMonths"`
}

// FilingReminders holds the offsets in statutory local days relative to an
// obligation's effective due date at which a reminder is sent. Negative
// offsets are before the due date and positive offsets after it.
type FilingReminders struct {
	Offsets []int `json:"offsets"`
}

// FilingFinalReturn holds the pack's deadline for the final return created by
// deregistration. Its due interval must agree with the registry's value.
type FilingFinalReturn struct {
	DueIntervalDays int `json:"dueIntervalDays"`
}

// WaivesDormantDuties reports whether the pack waives nil-eligible filing
// duties while a taxpayer is dormant.
func (p *Pack) WaivesDormantDuties() bool {
	return p != nil && p.Filing.DormantPolicy == FilingDormantWaive
}

// KeepsDormantDuties reports whether filing duties continue while a taxpayer
// is dormant.
func (p *Pack) KeepsDormantDuties() bool {
	return !p.WaivesDormantDuties()
}

// FilingExtensions holds the pack's extension rules: how many an obligation
// may use, how many days each adds, the minimum notice before the effective
// due date, whether a request may arrive after it and the group extension cap.
type FilingExtensions struct {
	MaxPerObligation int  `json:"maxPerObligation"`
	Days             int  `json:"days"`
	MinDaysBeforeDue int  `json:"minDaysBeforeDue"`
	AllowAfterDue    bool `json:"allowAfterDue"`
	GroupMaxMembers  int  `json:"groupMaxMembers"`
}

// ReturnType names one return type, the tax type and cadences it serves, when
// its filing window opens and the rule that computes its statutory due date.
type ReturnType struct {
	Code                string    `json:"code"`
	TaxType             string    `json:"taxType"`
	Cadences            []string  `json:"cadences"`
	Opens               string    `json:"opens"`
	DueRule             DueRule   `json:"dueRule"`
	Nil                 ReturnNil `json:"nil"`
	CaptureMode         string    `json:"captureMode,omitempty"`
	BackPeriodGraceDays int       `json:"backPeriodGraceDays,omitempty"`
	DeemedEligible      bool      `json:"deemedEligible,omitempty"`
	DefinitionFiles     []string  `json:"definitionFiles,omitempty"`
}

// ReturnNil holds the pack's nil return policy for one return type.
type ReturnNil struct {
	Allowed          bool `json:"allowed"`
	ChronicThreshold int  `json:"chronicThreshold,omitempty"`
}

// NilAllowed reports whether the pack allows nil returns for returnType. A
// missing return type is not allowed.
func (p *Pack) NilAllowed(returnType string) bool {
	rt, ok := p.ReturnType(returnType)
	return ok && rt.Nil.Allowed
}

// DeemedEligible reports whether the pack makes a return type eligible for a
// deemed assessment. A missing return type is not eligible.
func (p *Pack) DeemedEligible(returnType string) bool {
	rt, ok := p.ReturnType(returnType)
	return ok && rt.DeemedEligible
}

// DueRule computes a statutory due date from a period end. Its kind selects
// which of Day, Days or Months applies.
type DueRule struct {
	Kind   string `json:"kind"`
	Day    int    `json:"day,omitempty"`
	Days   int    `json:"days,omitempty"`
	Months int    `json:"months,omitempty"`
}

// ReturnType returns the configured return type for code.
func (p *Pack) ReturnType(code string) (ReturnType, bool) {
	if p == nil {
		return ReturnType{}, false
	}
	for _, rt := range p.Filing.ReturnTypes {
		if rt.Code == code {
			return rt, true
		}
	}
	return ReturnType{}, false
}

func (p *Pack) checkFiling() error {
	checks := []func() error{
		p.checkFilingApprovals, p.checkAmendments, p.checkObligationHorizon,
		p.checkDormantPolicy, p.checkReminders, p.checkExtensions,
		p.checkHandoffAndLateness,
		p.checkFinalReturn, p.checkNonFilers, p.checkPaper, p.checkRefunds,
		p.checkReliefHoldFreshness, p.checkLimits, p.checkReturnTypes,
		p.checkReturnDefinitions, p.checkVATDueDay,
	}
	for _, check := range checks {
		if err := check(); err != nil {
			return err
		}
	}
	return p.checkScheduledReturnTypes()
}

func (p *Pack) checkDormantPolicy() error {
	switch p.Filing.DormantPolicy {
	case "", FilingDormantKeep, FilingDormantWaive:
		return nil
	default:
		return invalid("filing.dormantPolicy", "unknown dormant policy")
	}
}

func (p *Pack) checkFilingApprovals() error {
	for kind := range p.Filing.Approvals {
		if _, err := p.FilingApproval(kind); err != nil {
			return err
		}
	}
	return nil
}

func (p *Pack) checkObligationHorizon() error {
	if p.Filing.ObligationHorizonMonths <= 0 {
		return invalid("filing.obligationHorizonMonths", reasonImpossibleRange)
	}
	return nil
}

func (p *Pack) checkReminders() error {
	const setting = "filing.reminders.offsets"
	offsets := p.Filing.Reminders.Offsets
	if len(offsets) == 0 {
		return invalid(setting, "missing reminder offsets")
	}
	seen := make(map[int]bool, len(offsets))
	for _, offset := range offsets {
		if offset < -maxReminderOffsetDays || offset > maxReminderOffsetDays {
			return invalid(setting, reasonImpossibleRange)
		}
		if seen[offset] {
			return invalid(setting, reasonDuplicateCode)
		}
		seen[offset] = true
	}
	return nil
}

func (p *Pack) checkExtensions() error {
	e := p.Filing.Extensions
	if e.MaxPerObligation <= 0 || e.MaxPerObligation > maxExtensionCount {
		return invalid("filing.extensions.maxPerObligation", reasonImpossibleRange)
	}
	if e.Days <= 0 || e.Days > maxDueRuleDays {
		return invalid("filing.extensions.days", reasonImpossibleRange)
	}
	if e.MinDaysBeforeDue < 0 || e.MinDaysBeforeDue > maxExtensionNoticeDays {
		return invalid("filing.extensions.minDaysBeforeDue", reasonImpossibleRange)
	}
	if e.GroupMaxMembers <= 0 || e.GroupMaxMembers > maxGroupMembers {
		return invalid("filing.extensions.groupMaxMembers", reasonImpossibleRange)
	}
	return nil
}

func (p *Pack) checkHandoffAndLateness() error {
	if err := p.checkHandoffs(); err != nil {
		return err
	}
	return p.checkLateness()
}

func (p *Pack) checkHandoffs() error {
	days := p.Filing.Handoffs.StalledAfterDays
	if days <= 0 || days > maxDueRuleDays {
		return invalid("filing.handoffs.stalledAfterDays", reasonImpossibleRange)
	}
	return nil
}

func (p *Pack) checkLateness() error {
	if p.Filing.Lateness.LookbackMonths <= 0 {
		return invalid("filing.lateness.lookbackMonths", reasonImpossibleRange)
	}
	return nil
}

func (p *Pack) checkFinalReturn() error {
	const setting = "filing.finalReturn.dueIntervalDays"
	days := p.Filing.FinalReturn.DueIntervalDays
	if days <= 0 || days > 365 {
		return invalid(setting, reasonImpossibleRange)
	}
	if days != p.DeregistrationDueInterval() {
		return invalid(setting, "disagrees with taxes.vat.finalReturnDueDays")
	}
	return nil
}

func (p *Pack) checkUploads() error {
	const setting = "filing.uploads.maxBytes"
	if p.Filing.Uploads.MaxBytes <= 0 || p.Filing.Uploads.MaxBytes > maxUploadBytes {
		return invalid(setting, reasonImpossibleRange)
	}
	return nil
}

func (p *Pack) checkPaper() error {
	if p.Filing.Paper.MaxBatchSize <= 0 {
		return invalid("filing.paper.maxBatchSize", reasonImpossibleRange)
	}
	if p.Filing.Paper.StampBackdateDays < 0 {
		return invalid("filing.paper.stampBackdateDays", reasonImpossibleRange)
	}
	switch p.Filing.Paper.IncompleteAttachments {
	case IncompleteAttachmentsRefuse, IncompleteAttachmentsRecord:
	default:
		return invalid("filing.paper.incompleteAttachments", "unknown incomplete attachment mode")
	}
	const setting = "filing.paper.mandatoryElectronicSegments"
	seen := make(map[string]bool, len(p.Filing.Paper.MandatoryElectronicSegments))
	for _, segment := range p.Filing.Paper.MandatoryElectronicSegments {
		if !knownSizeSegment(segment) || seen[segment] {
			return invalid(setting, "unknown or duplicate segment")
		}
		seen[segment] = true
	}
	return nil
}

func knownSizeSegment(segment string) bool {
	switch segment {
	case SizeIndividual, SizeMicro, SizeSmall, SizeMedium, SizeLarge:
		return true
	default:
		return false
	}
}

func (p *Pack) checkSchedules() error {
	const setting = "filing.schedules.maxRows"
	if p.Filing.Schedules.MaxRows <= 0 || p.Filing.Schedules.MaxRows > maxScheduleRows {
		return invalid(setting, reasonImpossibleRange)
	}
	return nil
}

func (p *Pack) checkLimits() error {
	if err := p.checkBulk(); err != nil {
		return err
	}
	if err := p.checkSchedules(); err != nil {
		return err
	}
	return p.checkUploads()
}

func (p *Pack) checkBulk() error {
	const setting = "filing.bulk.maxItems"
	if p.Filing.Bulk.MaxItems <= 0 || p.Filing.Bulk.MaxItems > maxBulkItems {
		return invalid(setting, reasonImpossibleRange)
	}
	return nil
}

func (p *Pack) checkReturnTypes() error {
	const setting = "filing.returnTypes"
	if err := unique(setting, p.Filing.ReturnTypes, func(rt ReturnType) string { return rt.Code }); err != nil {
		return err
	}
	for _, rt := range p.Filing.ReturnTypes {
		if err := p.checkReturnType(rt); err != nil {
			return err
		}
	}
	return nil
}

func (p *Pack) checkReturnType(rt ReturnType) error {
	setting := "filing.returnTypes." + rt.Code
	tax, ok := p.TaxDefinition(rt.TaxType)
	if !ok {
		return invalid(setting, "unknown tax type")
	}
	if !tax.Scheduled {
		return invalid(setting, "tax type is not scheduled")
	}
	if err := p.checkReturnTypeCadences(setting, tax, rt.Code, rt.Cadences); err != nil {
		return err
	}
	if rt.Opens != ReturnOpenPeriodEnd && rt.Opens != ReturnOpenPeriodStart {
		return invalid(setting+".opens", "unknown filing window opening")
	}
	if rt.BackPeriodGraceDays < 0 || rt.BackPeriodGraceDays > maxDueRuleDays {
		return invalid(setting+".backPeriodGraceDays", reasonImpossibleRange)
	}
	if rt.Nil.ChronicThreshold < 0 {
		return invalid(setting+".nil.chronicThreshold", reasonImpossibleRange)
	}
	if err := p.checkReturnTypeCaptureMode(rt, setting); err != nil {
		return err
	}
	return rt.DueRule.validate(setting + ".dueRule")
}

func (p *Pack) checkReturnTypeCaptureMode(rt ReturnType, setting string) error {
	if rt.CaptureMode != "" && !validCaptureMode(rt.CaptureMode) {
		return invalid(setting+".captureMode", "unknown capture mode")
	}
	if rt.CaptureMode == "" && p.returnTypeAllowsCounter(rt.Code) {
		return invalid(setting+".captureMode", "required when the counter channel is allowed")
	}
	return nil
}

func validCaptureMode(mode string) bool {
	switch mode {
	case CaptureModeFront, CaptureModeSingle, CaptureModeDouble, CaptureModeBarcode:
		return true
	default:
		return false
	}
}

func (p *Pack) returnTypeAllowsCounter(code string) bool {
	for _, def := range p.Filing.Definitions {
		if def.ReturnType == code && slices.Contains(def.Channels, ReturnChannelCounter) {
			return true
		}
	}
	return false
}

func (p *Pack) checkReturnTypeCadences(setting string, tax TaxType, returnType string,
	cadences []string,
) error {
	if len(cadences) == 0 {
		return invalid(setting+suffixCadences, "missing cadences")
	}
	for i, cadence := range cadences {
		months, ok := CadenceMonths(cadence)
		if !ok || months == 0 {
			return invalid(setting+suffixCadences, "unsupported cadence")
		}
		if slices.Contains(cadences[:i], cadence) {
			return invalid(setting+suffixCadences, reasonDuplicateCode)
		}
		if !p.supportsCadence(tax, cadence, returnType) {
			return invalid(setting+suffixCadences, "cadence not served by tax type")
		}
	}
	return nil
}

func (p *Pack) supportsCadence(tax TaxType, cadence, returnType string) bool {
	if p.cadence(tax) == cadence {
		return true
	}
	guard := tax.FrequencyGuard
	if tax.Code == TaxTypeVAT {
		guard = p.Taxes.VAT.FrequencyGuard
	}
	if guard != nil {
		if _, ok := guard.TurnoverBands[cadence]; ok {
			return true
		}
	}
	if cadence != "annual" {
		return false
	}
	// An annual reconciliation return may run alongside a tax type whose
	// recurring return type already serves the registration cadence.
	for _, rt := range p.Filing.ReturnTypes {
		if rt.Code != returnType && rt.TaxType == tax.Code &&
			slices.Contains(rt.Cadences, p.cadence(tax)) {
			return true
		}
	}
	return false
}

func (d DueRule) validate(setting string) error {
	switch d.Kind {
	case DueRuleDayOfFollowingMonth:
		return validateFollowingMonthRule(d, setting)
	case DueRuleDaysAfterPeriodEnd:
		return validateDaysAfterPeriodEndRule(d, setting)
	case DueRuleMonthsAfterPeriodEnd:
		return validateMonthsAfterPeriodEndRule(d, setting)
	default:
		return invalid(setting, "unknown due-date rule")
	}
}

func validateFollowingMonthRule(d DueRule, setting string) error {
	if d.Day < 1 || d.Day > maxDueRuleDay || d.Days != 0 || d.Months != 0 {
		return invalid(setting, reasonImpossibleRange)
	}
	return nil
}

func validateDaysAfterPeriodEndRule(d DueRule, setting string) error {
	if d.Days < 1 || d.Days > maxDueRuleDays || d.Day != 0 || d.Months != 0 {
		return invalid(setting, reasonImpossibleRange)
	}
	return nil
}

func validateMonthsAfterPeriodEndRule(d DueRule, setting string) error {
	if d.Months < 1 || d.Months > maxDueRuleMonths ||
		d.Day < 1 || d.Day > maxDueRuleDay || d.Days != 0 {
		return invalid(setting, reasonImpossibleRange)
	}
	return nil
}

func (p *Pack) checkVATDueDay() error {
	for _, rt := range p.Filing.ReturnTypes {
		if rt.TaxType != TaxTypeVAT || !slices.Contains(rt.Cadences, FrequencyMonthly) {
			continue
		}
		if rt.DueRule.Kind != DueRuleDayOfFollowingMonth || rt.DueRule.Day != p.Taxes.VAT.DueDay {
			return invalid("taxes.vat.dueDay", "disagrees with "+rt.Code)
		}
	}
	return nil
}

func (p *Pack) checkScheduledReturnTypes() error {
	for _, tax := range p.Taxes.Types {
		if !tax.Scheduled {
			continue
		}
		frequency, ok := p.ActivationCadence(tax.Code)
		if !ok || frequency == "" {
			continue
		}
		if months, _ := CadenceMonths(frequency); months == 0 {
			continue
		}
		if !p.returnTypeServes(tax.Code, frequency) {
			return invalid("filing.returnTypes."+tax.Code, "missing return type for scheduled tax type")
		}
	}
	return nil
}

func (p *Pack) returnTypeServes(taxType, cadence string) bool {
	for _, rt := range p.Filing.ReturnTypes {
		if rt.TaxType == taxType && slices.Contains(rt.Cadences, cadence) {
			return true
		}
	}
	return false
}
