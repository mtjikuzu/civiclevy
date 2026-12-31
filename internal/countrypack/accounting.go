package countrypack

import (
	"fmt"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/mtjikuzu/civiclevy/internal/domain"
)

const (
	normalDebit             = "debit"
	normalCredit            = "credit"
	liabilityClass          = "liability"
	chartSetting            = "accounting.chart"
	banksSetting            = "accounting.bankAccounts"
	rulesSetting            = "accounting.postingRules"
	reconciliationSetting   = "accounting.bankReconciliation"
	reconciliationFrequency = "unknown frequency"
)

// AccountingPolicy defines the edition's chart, bank accounts and accounting rules.
type AccountingPolicy struct {
	Extensions         ExtensionPolicy          `json:"extensions"`
	Suspense           SuspensePolicy           `json:"suspense"`
	Impairment         ImpairmentPolicy         `json:"impairment"`
	Arrears            ArrearsPolicy            `json:"arrears"`
	FX                 FXPolicy                 `json:"fx"`
	AdjustmentReasons  []string                 `json:"adjustmentReasons"`
	Vouchers           VoucherPolicy            `json:"vouchers"`
	WriteOffs          WriteOffPolicy           `json:"writeOffs"`
	SetOff             SetOffPolicy             `json:"setOff"`
	Refunds            RefundPolicy             `json:"refunds"`
	AgencyPayables     map[string]string        `json:"agencyPayables,omitempty"`
	Interest           InterestPolicy           `json:"interest"`
	Penalties          []PenaltyPolicy          `json:"penalties"`
	Chart              []ChartAccount           `json:"chart"`
	BankAccounts       []BankAccount            `json:"bankAccounts"`
	BankReconciliation BankReconciliationPolicy `json:"bankReconciliation"`
	PostingRules       []PostingRule            `json:"postingRules"`
	Allocation         AllocationPolicy         `json:"allocation"`
	Plans              PlansPolicy              `json:"plans"`
	Statements         StatementPolicy          `json:"statements"`
	Holds              map[string]HoldPolicy    `json:"holds"`
	Locks              LockPolicy               `json:"locks"`
	Reports            ReportsPolicy            `json:"reports"`

	ProblemPayments DatedTable[[]DishonourBand] `json:"problemPayments"`

	Approvals map[string]ApprovalSchedule `json:"approvals"`
}

// LockPolicy lists the request kinds the one-open-journal lock covers.
type LockPolicy struct {
	OneOpenJournalPerTaxpayer []string `json:"oneOpenJournalPerTaxpayer"`
}

const lockSetting = "accounting.locks.oneOpenJournalPerTaxpayer"

func (l LockPolicy) validate() error {
	if len(l.OneOpenJournalPerTaxpayer) == 0 {
		return invalid(lockSetting, reasonMissingCode)
	}
	if err := unique(lockSetting, l.OneOpenJournalPerTaxpayer, strings.TrimSpace); err != nil {
		return err
	}
	for _, kind := range l.OneOpenJournalPerTaxpayer {
		if !lowerCodePattern.MatchString(kind) {
			return invalid(lockSetting, reasonInconsistentFormat)
		}
	}
	return nil
}

// ReportsPolicy configures the age bands used by the Accounting age reports.
type ReportsPolicy struct {
	ArrearsAgeBands []AgeBand `json:"arrearsAgeBands"`
	RefundAgeBands  []AgeBand `json:"refundAgeBands"`
}

// AgeBand is an inclusive day range measured back from a report cutoff.
// ToDays nil marks the oldest open-ended band.
type AgeBand struct {
	Code     string `json:"code"`
	FromDays int    `json:"fromDays"`
	ToDays   *int   `json:"toDays,omitempty"`
}

var ageBandCodePattern = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]*$`)

func (r ReportsPolicy) validate() error {
	if err := validateAgeBands("accounting.reports.arrearsAgeBands", r.ArrearsAgeBands); err != nil {
		return err
	}
	return validateAgeBands("accounting.reports.refundAgeBands", r.RefundAgeBands)
}

func validateAgeBands(setting string, bands []AgeBand) error {
	if len(bands) == 0 {
		return invalid(setting, reasonMissingCode)
	}
	if !validAgeBandCodes(bands) {
		return invalid(setting, reasonInconsistentFormat)
	}
	if !validAgeBandRanges(bands) {
		return invalid(setting, reasonImpossibleRange)
	}
	return nil
}

// Covers reports whether an officer request kind holds the taxpayer journal lock.
func (l LockPolicy) Covers(kind string) bool {
	return slices.Contains(l.OneOpenJournalPerTaxpayer, kind)
}

func (p *Pack) checkAccountingLocksAndSetOff(accounts map[string]*ChartAccount) error {
	clearing := accounts[p.Accounting.SetOff.ClearingAccount]
	if !clearing.postable() || clearing.TaxpayerLevel || clearing.Class != liabilityClass {
		return invalid("accounting.setOff.clearingAccount", "use an active general ledger liability leaf")
	}
	if err := p.Accounting.Locks.validate(); err != nil {
		return err
	}
	return p.checkSetOff()
}

func validAgeBandCodes(bands []AgeBand) bool {
	seen := make(map[string]bool, len(bands))
	for _, band := range bands {
		if !ageBandCodePattern.MatchString(band.Code) || seen[band.Code] {
			return false
		}
		seen[band.Code] = true
	}
	return true
}

func validAgeBandRanges(bands []AgeBand) bool {
	last := len(bands) - 1
	for i, band := range bands {
		if band.FromDays < 0 || (band.ToDays == nil) != (i == last) {
			return false
		}
		if band.ToDays != nil && *band.ToDays < band.FromDays {
			return false
		}
		if i == 0 {
			if band.FromDays != 0 {
				return false
			}
			continue
		}
		previous := bands[i-1].ToDays
		if previous == nil || band.FromDays != *previous+1 {
			return false
		}
	}
	return true
}

// ExtensionPolicy gives each grant a duration as a percentage of a tax period.
type ExtensionPolicy struct {
	MaxPerLiability   int   `json:"maxPerLiability"`
	MultiplierPercent []int `json:"multiplierPercent"`
}

func (e ExtensionPolicy) validate() error {
	if e.MaxPerLiability < 1 || e.MaxPerLiability > 2 || len(e.MultiplierPercent) != e.MaxPerLiability ||
		slices.ContainsFunc(e.MultiplierPercent, func(n int) bool { return n < 1 || n > 100 }) {
		return invalid("accounting.extensions", reasonImpossibleRange)
	}
	return nil
}

// SuspensePolicy sets the bank value date age beyond which an alert is due.
type SuspensePolicy struct {
	AlertAfterDays int `json:"alertAfterDays"`
}

// ArrearsPolicy lists the age bands in days at which unpaid collectable debt
// escalates to Enforcement.
type ArrearsPolicy struct {
	EscalationAges []int `json:"escalationAges"`
}

func (a ArrearsPolicy) validate() error {
	const setting = "accounting.arrears.escalationAges"
	if len(a.EscalationAges) == 0 {
		return invalid(setting, reasonMissingCode)
	}
	for i, age := range a.EscalationAges {
		if age < 1 {
			return invalid(setting, reasonImpossibleRange)
		}
		if i > 0 && age <= a.EscalationAges[i-1] {
			return invalid(setting, "expected strictly increasing ages")
		}
	}
	return nil
}

// VoucherPolicy sets the fiscal calendar and the voucher type for each request kind.
type VoucherPolicy struct {
	FiscalYearStartMonth time.Month        `json:"fiscalYearStartMonth"`
	Types                map[string]string `json:"types"`
}

var voucherTypePattern = regexp.MustCompile(`^[A-Z0-9]{2}$`)

func (v VoucherPolicy) validate() error {
	if v.FiscalYearStartMonth < time.January || v.FiscalYearStartMonth > time.December {
		return invalid("accounting.vouchers.fiscalYearStartMonth", reasonImpossibleRange)
	}
	const setting = "accounting.vouchers.types"
	if len(v.Types) == 0 {
		return invalid(setting, reasonMissingCode)
	}
	for kind, code := range v.Types {
		if !lowerCodePattern.MatchString(kind) || !voucherTypePattern.MatchString(code) {
			return invalid(setting, reasonInconsistentFormat)
		}
	}
	return nil
}

// ChartAccount is a node in the chart. The loader derives Leaf from parent links.
type ChartAccount struct {
	Code          string `json:"code"`
	Name          string `json:"name"`
	Parent        string `json:"parent,omitempty"`
	Level         int    `json:"level"`
	Class         string `json:"class"`
	NormalSide    string `json:"normalSide"`
	GFSCode       string `json:"gfsCode"`
	TaxpayerLevel bool   `json:"taxpayerLevel,omitempty"`
	Component     string `json:"component,omitempty"`
	ManualAllowed bool   `json:"manualAllowed,omitempty"`
	Active        bool   `json:"active"`
	Leaf          bool   `json:"-"`
}

// BankAccount links a pack bank code to its cash account.
type BankAccount struct {
	Code            string `json:"code"`
	ChartAccount    string `json:"chartAccount"`
	Purpose         string `json:"purpose"`
	StatementFormat string `json:"statementFormat"`
}

// StatementPolicy selects the delivery channels and optional statement proof type.
type StatementPolicy struct {
	CredentialType   string   `json:"credentialType,omitempty"`
	DeliveryChannels []string `json:"deliveryChannels"`
}

var statementChannels = []string{"portal", ContactEmail, "post", "print"}

func (s StatementPolicy) validate() error {
	if strings.TrimSpace(s.CredentialType) != s.CredentialType || s.CredentialType == "VerifiableCredential" {
		return invalid("accounting.statements.credentialType", "expected a distinct statement credential type")
	}
	const setting = "accounting.statements.deliveryChannels"
	if len(s.DeliveryChannels) == 0 {
		return invalid(setting, reasonMissingCode)
	}
	seen := make(map[string]bool, len(s.DeliveryChannels))
	for _, channel := range s.DeliveryChannels {
		if !slices.Contains(statementChannels, channel) || seen[channel] {
			return invalid(setting, "unknown or repeated delivery channel")
		}
		seen[channel] = true
	}
	return nil
}

// BankReconciliationPolicy sets the automatic matching date tolerance, the
// unexplained difference tolerance, how often a reconciliation is due and
// whether a bank-evidenced return verifies its problem report.
type BankReconciliationPolicy struct {
	DateToleranceDays  int            `json:"dateToleranceDays"`
	AmountTolerance    domain.Decimal `json:"amountTolerance"`
	Frequency          string         `json:"frequency"`
	BankReturnVerifies bool           `json:"bankReturnVerifies"`
}

func (b BankReconciliationPolicy) validate(p *Pack) error {
	if b.DateToleranceDays < 0 || b.DateToleranceDays > 366 {
		return invalid(reconciliationSetting, reasonImpossibleRange)
	}
	if _, err := p.MoneyMinor(b.AmountTolerance.String()); err != nil {
		return invalid(reconciliationSetting, reasonInvalidThreshold)
	}
	if !slices.Contains([]string{"daily", "weekly", FrequencyMonthly}, b.Frequency) {
		return invalid(reconciliationSetting, reconciliationFrequency)
	}
	return nil
}

func (p *Pack) validateAllocationAndStatements() error {
	if err := p.Accounting.Allocation.validate(p.Accounting.Chart); err != nil {
		return err
	}
	if err := p.Accounting.Plans.validate(); err != nil {
		return err
	}
	return p.Accounting.Statements.validate()
}

func (p *Pack) checkAccounting() error {
	accounts, err := checkChart(p.Accounting.Chart)
	if err != nil {
		return err
	}
	if err := p.checkAccountingSettings(); err != nil {
		return err
	}
	if err := p.checkAgencyPayables(accounts); err != nil {
		return err
	}
	if err := p.checkWriteOffs(); err != nil {
		return err
	}
	if err := checkBankAccounts(p.Accounting.BankAccounts, accounts); err != nil {
		return err
	}
	if err := p.Accounting.BankReconciliation.validate(p); err != nil {
		return err
	}
	if err := p.validateAllocationAndStatements(); err != nil {
		return err
	}
	if err := p.checkAccountingLocksAndSetOff(accounts); err != nil {
		return err
	}
	if err := p.checkHolds(); err != nil {
		return err
	}
	if err := p.checkPostingRules(accounts); err != nil {
		return err
	}
	if err := p.checkPenalties(); err != nil {
		return err
	}
	if err := p.checkAccountingApprovals(); err != nil {
		return err
	}
	return p.Accounting.validateExpanded(p)
}

func (a AccountingPolicy) validateExpanded(p *Pack) error {
	if err := p.checkProblemPayments(); err != nil {
		return err
	}
	if err := a.FX.validate(p); err != nil {
		return err
	}
	if err := a.Reports.validate(); err != nil {
		return err
	}
	if err := a.Refunds.validate(p); err != nil {
		return err
	}
	return a.Interest.validate(p)
}

func (p *Pack) checkAccountingSettings() error {
	if p.Accounting.Suspense.AlertAfterDays < 1 {
		return invalid("accounting.suspense.alertAfterDays", reasonImpossibleRange)
	}
	if err := p.Accounting.Arrears.validate(); err != nil {
		return err
	}
	if err := p.Accounting.Impairment.validate(); err != nil {
		return err
	}
	const reasons = "accounting.adjustmentReasons"
	if len(p.Accounting.AdjustmentReasons) == 0 {
		return invalid(reasons, reasonMissingCode)
	}
	if err := unique(reasons, p.Accounting.AdjustmentReasons, strings.TrimSpace); err != nil {
		return err
	}
	if err := p.Accounting.Extensions.validate(); err != nil {
		return err
	}
	return p.Accounting.Vouchers.validate()
}

func checkChart(chart []ChartAccount) (map[string]*ChartAccount, error) {
	if err := unique(chartSetting, chart, func(a ChartAccount) string { return a.Code }); err != nil {
		return nil, err
	}
	accounts := make(map[string]*ChartAccount, len(chart))
	roots := 0
	for i := range chart {
		a := &chart[i]
		if !a.valid() {
			return nil, invalid(chartSetting, fmt.Sprintf("invalid account %q", a.Code))
		}
		a.Leaf = true
		accounts[a.Code] = a
		if a.Level == 1 {
			roots++
		}
	}
	if roots != 1 {
		return nil, invalid(chartSetting, "expected one root account")
	}
	// Every edge must decrease the level by one, ruling out cycles and gaps.
	for _, a := range chart {
		if a.Level == 1 {
			continue
		}
		parent := accounts[a.Parent]
		if parent == nil || parent.Level != a.Level-1 {
			return nil, invalid(chartSetting, fmt.Sprintf("invalid parent for account %q", a.Code))
		}
		parent.Leaf = false
	}
	return accounts, nil
}

func (p *Pack) checkAgencyPayables(accounts map[string]*ChartAccount) error {
	const setting = "accounting.agencyPayables"
	for code, accountCode := range p.Accounting.AgencyPayables {
		if !validDetailCode(code) || strings.ContainsAny(code, " \t\r\n") {
			return invalid(setting, "invalid agency code")
		}
		account := accounts[accountCode]
		if !account.postable() || account.Class != liabilityClass || account.TaxpayerLevel {
			return invalid(setting, "agency code must name an active general-ledger liability leaf")
		}
	}
	return nil
}

// AgencyPayableAccount returns the chart account configured for an agency code.
func (p *Pack) AgencyPayableAccount(code string) (string, bool) {
	if p == nil {
		return "", false
	}
	return p.Accounting.AgencyPayableAccount(code)
}

// AgencyPayableAccount returns the chart account mapped to one agency code.
func (a AccountingPolicy) AgencyPayableAccount(code string) (string, bool) {
	account, ok := a.AgencyPayables[code]
	if !ok || account == "" {
		return "", false
	}
	return account, true
}

func (a ChartAccount) valid() bool {
	return validDetailCode(a.Code) && strings.TrimSpace(a.Name) != "" &&
		a.Level >= 1 && a.Level <= 9 && (a.Level == 1) == (a.Parent == "") &&
		slices.Contains([]string{"asset", liabilityClass, "net_assets", "revenue", "expense"}, a.Class) &&
		(a.NormalSide == normalDebit || a.NormalSide == normalCredit) &&
		strings.TrimSpace(a.GFSCode) != "" && validComponent(a.Component)
}

// ACC-006 components. DUTIES is deferred until ad hoc duty returns are supported.
func validComponent(code string) bool {
	switch code {
	case "", "TAXLB", "INTRES", "LPPEN", "LRPEN", "LFPEN", "RPPISTL", "RPPIN", "PROPA", "PROASS", "SUSPS", "FEE":
		return true
	}
	return false
}

func checkBankAccounts(banks []BankAccount, accounts map[string]*ChartAccount) error {
	if len(banks) == 0 {
		return invalid(banksSetting, "missing bank accounts")
	}
	if err := unique(banksSetting, banks, func(b BankAccount) string { return b.Code }); err != nil {
		return err
	}
	for _, b := range banks {
		if !validDetailCode(b.Code) || !validStatementFormat(b.StatementFormat) ||
			!slices.Contains([]string{"collection", "refund", "cash_on_hand"}, b.Purpose) {
			return invalid(banksSetting, "invalid bank account")
		}
		a := accounts[b.ChartAccount]
		if !a.postable() || a.Class != "asset" || a.TaxpayerLevel {
			return invalid(banksSetting, "cash account must be an active asset leaf outside taxpayer accounts")
		}
	}
	return nil
}

func validStatementFormat(format string) bool {
	switch format {
	case "csv", "camt", "camt052", "camt053", "camt054", "mt940":
		return true
	}
	return false
}

func (a *ChartAccount) postable() bool {
	return a != nil && a.Active && a.Leaf
}
