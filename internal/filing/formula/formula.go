package formula

import (
	"errors"
	"fmt"

	"github.com/mtjikuzu/civiclevy/internal/countrypack/celguard"
	"github.com/mtjikuzu/civiclevy/internal/domain"
)

// Formula kinds evaluated by this package.
const (
	KindSum          = "sum"
	KindSubtract     = "subtract"
	KindMultiplyRate = "multiply_rate"
	KindClamp        = "clamp"
	KindBracket      = "bracket"
)

// Validation tiers. Every failed rule is reported with its tier.
const (
	TierBlocking   = "blocking"
	TierWarning    = "warning"
	TierPostFiling = "post_filing"
)

// Validation kinds evaluated by this package.
const (
	ValidationEqualsComputed        = "equals_computed"
	ValidationCompare               = "compare"
	ValidationScheduleSumEqual      = "schedule_sum_equals"
	ValidationRowCompare            = "row_compare"
	ValidationTINFormat             = "tin_format"
	ValidationGuard                 = "guard"
	ValidationHistoryAverage        = "history_average"
	ValidationMonthlyReconciliation = "monthly_reconciliation"
)

// ValidationModeAutoCorrect lets an equals_computed rule correct a declared
// total within its tolerance at assessment.
const ValidationModeAutoCorrect = "auto_correct"

// Visibility of a post-filing finding. A taxpayer sees taxpayer findings and
// never sees officer-only findings.
const (
	VisibilityTaxpayer = "taxpayer"
	VisibilityOfficer  = "officer"
)

// Field types a return form may declare.
const (
	FieldTypeMoney       = "money"
	FieldTypeWholeNumber = "whole_number"
	FieldTypeRate        = "rate"
	FieldTypeDate        = "date"
	FieldTypeText        = "text"
	FieldTypeChoice      = "choice"
	FieldTypeBoolean     = "boolean"
)

const (
	maxRateFractionDigits = 9
	dayLayout             = "2006-01-02"
)

// Field declares one named value of a return form.
type Field struct {
	ID   string
	Type string
}

// Computation declares one computed target field. Inputs name declared fields
// or targets of other computations. Min and Max are clamp bounds encoded as
// decimal strings; RateTable names a dated table used by multiply_rate and
// BracketTable names a dated progressive band table used by bracket.
type Computation struct {
	Target       string
	Kind         string
	Inputs       []string
	RateTable    string
	BracketTable string
	Min          string
	Max          string
}

// RateTable holds dated rate rows. From is inclusive and Until is exclusive;
// an empty Until runs to the end of the form's life.
type RateTable struct {
	Rows []RateRow
}

// RateRow is one dated rate.
type RateRow struct {
	From  string
	Until string
	Rate  string
}

// BracketTable holds dated progressive band schedules. From is inclusive and
// Until is exclusive; an empty Until runs to the end of the form's life.
type BracketTable struct {
	Rows []BracketRow
}

// BracketRow is one dated progressive band schedule.
type BracketRow struct {
	From  string
	Until string
	Bands []BracketBand
}

// BracketBand is one progressive slice. UpTo is the inclusive upper bound in
// the pack money scale; an empty UpTo on the final band covers every amount
// above the previous band. Rate is a percentage.
type BracketBand struct {
	UpTo string
	Rate string
}

// ValidationRule declares one validation rule. Reason is the unique reason
// code of the rule within a form version. Tolerance is in whole minor units of
// money and applies to money comparisons. Post-filing rules declare their
// finding's Visibility to the taxpayer or officers only. Periods bounds a
// history_average comparison (zero means the last three accepted versions).
// monthly_reconciliation compares Target with the sum of SourceField across
// the standing versions of the SourceReturnType return for the same months.
type ValidationRule struct {
	Kind             string
	Mode             string
	Tier             string
	Reason           string
	Pointer          string
	Target           string
	Tolerance        int64
	Left             string
	Operator         string
	Right            string
	Value            string
	Schedule         string
	Column           string
	Name             string
	Expression       string
	Visibility       string
	Periods          int
	SourceReturnType string
	SourceField      string
	Guard            celguard.Guard
}

// StandingPeriods supplies the summed standing versions of another return
// type for the months of the return being checked, and names months that have
// no standing version.
type StandingPeriods struct {
	ReturnType    string
	Sums          map[string]any
	MissingMonths []string
}

// Issue is one failed validation rule.
type Issue struct {
	Reason     string
	Tier       string
	Pointer    string
	Detail     string
	Visibility string
}

// Code returns the rule's reason code. Warnings expose the same code to the
// HTTP layer.
func (i Issue) Code() string { return i.Reason }

// Definition is the subset of a return form needed to evaluate its
// computations and validations.
type Definition struct {
	Fields        []Field
	Computations  []Computation
	Validations   []ValidationRule
	RateTables    map[string]RateTable
	BracketTables map[string]BracketTable
}

// EngineVersion identifies the formula evaluator semantics pinned by every
// assessment. Bump it when a computation or validation kind changes meaning.
const EngineVersion = 1

// Rule rows report which dated rule row each table-backed computation used.
const (
	RuleRowKindRate    = "rate"
	RuleRowKindBracket = "bracket"
)

// RuleBand is one pinned progressive band.
type RuleBand struct {
	UpTo string `json:"up_to,omitempty"`
	Rate string `json:"rate"`
}

// RuleRow pins one dated rate or bracket row used while evaluating a form.
type RuleRow struct {
	Table  string     `json:"table"`
	Kind   string     `json:"kind"`
	Target string     `json:"target"`
	From   string     `json:"from"`
	Until  string     `json:"until,omitempty"`
	Rate   string     `json:"rate,omitempty"`
	Bands  []RuleBand `json:"bands,omitempty"`
}

// Policy supplies the pack's unit of account, money scale and rounding rule.
type Policy struct {
	Currency string
	Scale    int
	Rounding string
	// TINValid reports whether a value satisfies the pack's TIN format and
	// check digit. A definition that declares tin_format requires it.
	TINValid func(string) bool
}

// ErrRuleMissing marks a typed refusal when a rate table has no row in force
// on the evaluation day.
var ErrRuleMissing = errors.New("formula: rule_missing")

// ErrInvalidDefinition rejects a formula definition that cannot be evaluated.
var ErrInvalidDefinition = errors.New("formula: invalid definition")

// ErrInvalidValue rejects an input value missing, mistyped or outside the
// pack's money unit.
var ErrInvalidValue = errors.New("formula: invalid value")

// RuleMissingError is the typed refusal for a missing dated rate row.
type RuleMissingError struct {
	Target string
	Table  string
	Day    string
}

func (e *RuleMissingError) Error() string {
	return fmt.Sprintf("%s: no %s rate row in force on %s", ErrRuleMissing.Error(), e.Table, e.Day)
}

// Unwrap matches errors.Is(err, ErrRuleMissing).
func (e *RuleMissingError) Unwrap() error { return ErrRuleMissing }

// Conflict reports the stable 409 reason for the missing rule.
func (e *RuleMissingError) Conflict() domain.ConflictInfo {
	return domain.ConflictInfo{
		Pointer: "/fields/" + e.Target,
		Reason:  domain.ReasonRuleMissing,
		Detail:  "no rate row is in force for that day",
	}
}
