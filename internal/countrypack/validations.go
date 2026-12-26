package countrypack

import (
	"fmt"
	"strconv"
	"strings"

	"github.com/mtjikuzu/civiclevy/internal/countrypack/celguard"
	"github.com/mtjikuzu/civiclevy/internal/domain"
)

// Validation tiers a return form rule may declare. Every failed rule is
// reported with its tier so callers can decide whether it blocks a filing.
const (
	ValidationTierBlocking   = "blocking"
	ValidationTierWarning    = "warning"
	ValidationTierPostFiling = "post_filing"
)

// Validation kinds evaluated by the Filing formula engine.
const (
	ValidationKindEqualsComputed        = "equals_computed"
	ValidationKindCompare               = "compare"
	ValidationKindScheduleSumEqual      = "schedule_sum_equals"
	ValidationKindRowCompare            = "row_compare"
	ValidationKindTINFormat             = "tin_format"
	ValidationKindGuard                 = "guard"
	ValidationKindHistoryAverage        = "history_average"
	ValidationKindMonthlyReconciliation = "monthly_reconciliation"
)

// ValidationModeAutoCorrect lets an equals_computed rule accept a difference
// within its tolerance and correct it at assessment.
const ValidationModeAutoCorrect = "auto_correct"

// Visibility of a post-filing finding. A taxpayer sees taxpayer findings and
// never sees officer-only findings.
const (
	ValidationVisibilityTaxpayer = "taxpayer"
	ValidationVisibilityOfficer  = "officer"
)

// ValidationRule declares one rule of a return form version. Every rule names
// its tier, reason code and pointer; guard rules also carry a named CEL
// expression whose money inputs are whole minor units. Post-filing rules
// declare whether their finding is visible to the taxpayer or only officers;
// history_average compares the field against the average of PriorPeriods
// accepted versions (default three). monthly_reconciliation compares Target
// with the sum of SourceField across the standing versions of
// SourceReturnType for the months of the return's period.
type ValidationRule struct {
	Kind             string         `json:"kind"`
	Mode             string         `json:"mode,omitempty"`
	Tier             string         `json:"tier"`
	Reason           string         `json:"reason"`
	Pointer          string         `json:"pointer"`
	Target           string         `json:"target,omitempty"`
	Tolerance        int64          `json:"tolerance,omitempty"`
	Left             string         `json:"left,omitempty"`
	Operator         string         `json:"operator,omitempty"`
	Right            string         `json:"right,omitempty"`
	Value            string         `json:"value,omitempty"`
	Schedule         string         `json:"schedule,omitempty"`
	Column           string         `json:"column,omitempty"`
	Name             string         `json:"name,omitempty"`
	Expression       string         `json:"expression,omitempty"`
	Visibility       string         `json:"visibility,omitempty"`
	Periods          int            `json:"periods,omitempty"`
	SourceReturnType string         `json:"sourceReturnType,omitempty"`
	SourceField      string         `json:"sourceField,omitempty"`
	Compiled         celguard.Guard `json:"-"`
}

func (p *Pack) checkDefinitionValidations(def *ReturnDefinition, setting string) error {
	fields := make(map[string]ReturnField, len(def.Fields))
	for _, field := range def.Fields {
		fields[field.ID] = field
	}
	computed := make(map[string]bool, len(def.Computations))
	for _, comp := range def.Computations {
		computed[comp.Target] = true
	}
	schedules := make(map[string]ReturnSchedule, len(def.Schedules))
	for _, schedule := range def.Schedules {
		schedules[schedule.Code] = schedule
	}
	reasons := make(map[string]bool, len(def.Validations))
	guardInputs := validationGuardInputs(def.Fields)
	for i := range def.Validations {
		rule := &def.Validations[i]
		if err := checkValidationHeader(*rule, reasons, setting); err != nil {
			return err
		}
		if err := p.checkValidationRule(rule, fields, computed, schedules, guardInputs, setting); err != nil {
			return err
		}
	}
	return nil
}

func checkValidationHeader(rule ValidationRule, reasons map[string]bool, setting string) error {
	switch rule.Tier {
	case ValidationTierBlocking, ValidationTierWarning, ValidationTierPostFiling:
	default:
		return invalid(setting, "validation tier is unknown")
	}
	if strings.TrimSpace(rule.Reason) == "" {
		return invalid(setting, "validation rule missing reason")
	}
	if reasons[rule.Reason] {
		return invalid(setting, fmt.Sprintf("validation reason %q repeats", rule.Reason))
	}
	reasons[rule.Reason] = true
	if strings.TrimSpace(rule.Pointer) == "" || !strings.HasPrefix(rule.Pointer, "/") {
		return invalid(setting, fmt.Sprintf("validation rule %q missing pointer", rule.Reason))
	}
	if err := checkValidationVisibility(rule, setting); err != nil {
		return err
	}
	switch rule.Kind {
	case ValidationKindEqualsComputed, ValidationKindCompare, ValidationKindScheduleSumEqual,
		ValidationKindRowCompare, ValidationKindTINFormat, ValidationKindGuard,
		ValidationKindHistoryAverage, ValidationKindMonthlyReconciliation:
		return nil
	default:
		return invalid(setting, fmt.Sprintf("validation rule %q has unknown kind", rule.Reason))
	}
}

func checkValidationMode(rule *ValidationRule, setting string) error {
	if rule.Mode == "" {
		return nil
	}
	label := validationLabel(rule)
	if rule.Mode != ValidationModeAutoCorrect {
		return invalid(setting, label+" has unknown mode")
	}
	if rule.Kind != ValidationKindEqualsComputed {
		return invalid(setting, label+" mode applies only to equals_computed")
	}
	if rule.Tier != ValidationTierBlocking {
		return invalid(setting, label+" auto_correct requires blocking tier")
	}
	return nil
}

func checkValidationVisibility(rule ValidationRule, setting string) error {
	if rule.Tier == ValidationTierPostFiling {
		if rule.Visibility != ValidationVisibilityTaxpayer &&
			rule.Visibility != ValidationVisibilityOfficer {
			return invalid(setting, fmt.Sprintf("validation rule %q needs visibility taxpayer or officer",
				rule.Reason))
		}
		return nil
	}
	if rule.Visibility != "" {
		return invalid(setting, fmt.Sprintf("validation rule %q visibility applies only to post-filing rules",
			rule.Reason))
	}
	return nil
}

func (p *Pack) checkValidationRule(rule *ValidationRule, fields map[string]ReturnField,
	computed map[string]bool, schedules map[string]ReturnSchedule,
	guardInputs []celguard.Input, setting string,
) error {
	if rule.Kind != ValidationKindHistoryAverage && rule.Periods != 0 {
		return invalid(setting, validationLabel(rule)+reasonFieldsForAnotherKind)
	}
	if err := checkValidationMode(rule, setting); err != nil {
		return err
	}
	if rule.Kind != ValidationKindMonthlyReconciliation &&
		(rule.SourceReturnType != "" || rule.SourceField != "") {
		return invalid(setting, validationLabel(rule)+reasonFieldsForAnotherKind)
	}
	switch rule.Kind {
	case ValidationKindEqualsComputed:
		return p.checkEqualsComputed(rule, fields, computed, setting)
	case ValidationKindCompare:
		return p.checkCompare(rule, fields, setting)
	case ValidationKindScheduleSumEqual:
		return p.checkScheduleSumEquals(rule, fields, schedules, setting)
	case ValidationKindRowCompare:
		return p.checkRowCompare(rule, schedules, setting)
	case ValidationKindTINFormat:
		return p.checkTINFormat(rule, schedules, setting)
	case ValidationKindHistoryAverage:
		return p.checkHistoryAverage(rule, fields, setting)
	case ValidationKindMonthlyReconciliation:
		return p.checkMonthlyReconciliation(rule, fields, setting)
	default:
		return p.checkGuard(rule, guardInputs, setting)
	}
}

func (p *Pack) checkHistoryAverage(rule *ValidationRule, fields map[string]ReturnField, setting string) error {
	label := validationLabel(rule)
	if rule.Tier != ValidationTierPostFiling {
		return invalid(setting, label+" history_average requires post-filing tier")
	}
	if historyAverageHasForeignFields(rule) {
		return invalid(setting, label+reasonFieldsForAnotherKind)
	}
	left, ok := fields[rule.Left]
	if rule.Left == "" || !ok {
		return invalid(setting, label+" names unknown left field")
	}
	if left.Type != FieldTypeMoney && left.Type != FieldTypeWholeNumber {
		return invalid(setting, label+" left field must be numeric")
	}
	if !validValidationOperator(rule.Operator, left.Type) {
		return invalid(setting, label+reasonUnsupportedOperator)
	}
	if rule.Periods < 0 {
		return invalid(setting, label+" has negative periods")
	}
	return nil
}

func historyAverageHasForeignFields(rule *ValidationRule) bool {
	return rule.Target != "" || rule.Tolerance != 0 || rule.Right != "" || rule.Value != "" ||
		rule.Schedule != "" || rule.Column != "" || rule.Name != "" || rule.Expression != "" ||
		rule.SourceReturnType != "" || rule.SourceField != ""
}

func (p *Pack) checkMonthlyReconciliation(rule *ValidationRule, fields map[string]ReturnField,
	setting string,
) error {
	label := validationLabel(rule)
	if rule.Tier != ValidationTierPostFiling {
		return invalid(setting, label+" monthly_reconciliation requires post-filing tier")
	}
	if monthlyReconciliationHasForeignFields(rule) {
		return invalid(setting, label+reasonFieldsForAnotherKind)
	}
	target, ok := fields[rule.Target]
	if rule.Target == "" || !ok {
		return invalid(setting, label+" names unknown target field")
	}
	if target.Type != FieldTypeMoney {
		return invalid(setting, label+" target field must be money")
	}
	if strings.TrimSpace(rule.SourceReturnType) == "" || strings.TrimSpace(rule.SourceField) == "" {
		return invalid(setting, label+" needs sourceReturnType and sourceField")
	}
	if _, ok := p.ReturnType(rule.SourceReturnType); !ok {
		return invalid(setting, label+" names unknown source return type")
	}
	if !p.sourceFieldIsMoney(rule.SourceReturnType, rule.SourceField) {
		return invalid(setting, label+" names unknown or non-money source field")
	}
	return nil
}

func monthlyReconciliationHasForeignFields(rule *ValidationRule) bool {
	return rule.Tolerance != 0 || rule.Left != "" || rule.Operator != "" || rule.Right != "" ||
		rule.Value != "" || rule.Schedule != "" || rule.Column != "" || rule.Name != "" ||
		rule.Expression != ""
}

func (p *Pack) sourceFieldIsMoney(returnType, fieldID string) bool {
	hasDefinition := false
	for _, def := range p.Filing.Definitions {
		if def.ReturnType != returnType {
			continue
		}
		hasDefinition = true
		for _, field := range def.Fields {
			if field.ID == fieldID {
				return field.Type == FieldTypeMoney
			}
		}
	}
	return !hasDefinition
}

func (p *Pack) checkEqualsComputed(rule *ValidationRule, fields map[string]ReturnField, computed map[string]bool, setting string) error {
	label := validationLabel(rule)
	if rule.Left != "" || rule.Operator != "" || rule.Right != "" || rule.Value != "" ||
		rule.Schedule != "" || rule.Column != "" || rule.Name != "" || rule.Expression != "" {
		return invalid(setting, label+reasonFieldsForAnotherKind)
	}
	if rule.Tolerance < 0 {
		return invalid(setting, label+" has negative tolerance")
	}
	field, ok := fields[rule.Target]
	if rule.Target == "" || !ok || !computed[rule.Target] {
		return invalid(setting, label+" target is not a computed field")
	}
	if field.Type != FieldTypeMoney {
		return invalid(setting, label+" target must be money")
	}
	return nil
}

func (p *Pack) checkCompare(rule *ValidationRule, fields map[string]ReturnField, setting string) error {
	label := validationLabel(rule)
	if rule.Target != "" || rule.Tolerance != 0 || rule.Schedule != "" || rule.Column != "" ||
		rule.Name != "" || rule.Expression != "" {
		return invalid(setting, label+reasonFieldsForAnotherKind)
	}
	left, ok := fields[rule.Left]
	if rule.Left == "" || !ok {
		return invalid(setting, label+" names unknown left field")
	}
	if err := checkCompareOperand(rule, left, fields, p, setting); err != nil {
		return err
	}
	return nil
}

func checkCompareOperand(rule *ValidationRule, left ReturnField, fields map[string]ReturnField, p *Pack, setting string) error {
	label := validationLabel(rule)
	if (rule.Right == "") == (rule.Value == "") {
		return invalid(setting, label+" needs exactly one right field or value")
	}
	var rightType string
	if rule.Right != "" {
		right, ok := fields[rule.Right]
		if !ok {
			return invalid(setting, label+" names unknown right field")
		}
		rightType = right.Type
	} else {
		if err := parseValidationValue(left.Type, rule.Value, p); err != nil {
			return invalid(setting, label+" has invalid value")
		}
		rightType = left.Type
	}
	if rightType != left.Type {
		return invalid(setting, label+" compares different field types")
	}
	if !validValidationOperator(rule.Operator, left.Type) {
		return invalid(setting, label+reasonUnsupportedOperator)
	}
	return nil
}

func (p *Pack) checkScheduleSumEquals(rule *ValidationRule, fields map[string]ReturnField,
	schedules map[string]ReturnSchedule, setting string,
) error {
	label := validationLabel(rule)
	if err := checkScheduleSumShape(rule, label, setting); err != nil {
		return err
	}
	field, ok := fields[rule.Target]
	if rule.Target == "" || !ok {
		return invalid(setting, label+" names unknown target field")
	}
	if field.Type != FieldTypeMoney && field.Type != FieldTypeWholeNumber {
		return invalid(setting, label+" target must be numeric")
	}
	if field.Type == FieldTypeWholeNumber && rule.Tolerance != 0 {
		return invalid(setting, label+" tolerance applies to money only")
	}
	schedule, ok := schedules[rule.Schedule]
	if !ok {
		return invalid(setting, label+reasonUnknownSchedule)
	}
	column, ok := scheduleColumn(schedule, rule.Column)
	if !ok {
		return invalid(setting, label+" names unknown column")
	}
	if column.Type != field.Type {
		return invalid(setting, label+" column type does not match target")
	}
	return nil
}

func scheduleColumn(schedule ReturnSchedule, id string) (ReturnColumn, bool) {
	for _, column := range schedule.Columns {
		if column.ID == id {
			return column, true
		}
	}
	return ReturnColumn{}, false
}

func checkScheduleSumShape(rule *ValidationRule, label, setting string) error {
	if rule.Left != "" || rule.Operator != "" || rule.Right != "" || rule.Value != "" ||
		rule.Name != "" || rule.Expression != "" {
		return invalid(setting, label+reasonFieldsForAnotherKind)
	}
	if rule.Tolerance < 0 {
		return invalid(setting, label+" has negative tolerance")
	}
	if strings.TrimSpace(rule.Schedule) == "" || strings.TrimSpace(rule.Column) == "" {
		return invalid(setting, label+" needs schedule and column")
	}
	return nil
}

func (p *Pack) checkRowCompare(rule *ValidationRule, schedules map[string]ReturnSchedule, setting string) error {
	label := validationLabel(rule)
	if rule.Target != "" || rule.Tolerance != 0 || rule.Column != "" || rule.Name != "" || rule.Expression != "" {
		return invalid(setting, label+reasonFieldsForAnotherKind)
	}
	if strings.TrimSpace(rule.Schedule) == "" || strings.TrimSpace(rule.Left) == "" {
		return invalid(setting, label+" needs schedule and left column")
	}
	if (rule.Right == "") == (rule.Value == "") {
		return invalid(setting, label+" needs exactly one right column or value")
	}
	if !validValidationOperator(rule.Operator, "") {
		return invalid(setting, label+reasonUnsupportedOperator)
	}
	schedule, ok := schedules[rule.Schedule]
	if !ok {
		return invalid(setting, label+reasonUnknownSchedule)
	}
	left, ok := scheduleColumn(schedule, rule.Left)
	if !ok {
		return invalid(setting, label+" names unknown left column")
	}
	if !validValidationOperator(rule.Operator, left.Type) {
		return invalid(setting, label+" has unsupported operator")
	}
	return p.checkRowCompareRight(rule, left, schedule, label, setting)
}

func (p *Pack) checkTINFormat(rule *ValidationRule, schedules map[string]ReturnSchedule,
	setting string,
) error {
	label := validationLabel(rule)
	if rule.Tier != ValidationTierBlocking {
		return invalid(setting, label+" tin_format requires blocking tier")
	}
	if rule.Target != "" || rule.Tolerance != 0 || rule.Left != "" || rule.Operator != "" ||
		rule.Right != "" || rule.Value != "" || rule.Name != "" || rule.Expression != "" {
		return invalid(setting, label+reasonFieldsForAnotherKind)
	}
	if strings.TrimSpace(rule.Schedule) == "" || strings.TrimSpace(rule.Column) == "" {
		return invalid(setting, label+" needs schedule and column")
	}
	schedule, ok := schedules[rule.Schedule]
	if !ok {
		return invalid(setting, label+reasonUnknownSchedule)
	}
	column, ok := scheduleColumn(schedule, rule.Column)
	if !ok {
		return invalid(setting, label+" names unknown column")
	}
	if column.Type != FieldTypeText {
		return invalid(setting, label+" column must be text")
	}
	return nil
}

func (p *Pack) checkRowCompareRight(rule *ValidationRule, left ReturnColumn,
	schedule ReturnSchedule, label, setting string,
) error {
	if rule.Right != "" {
		right, ok := scheduleColumn(schedule, rule.Right)
		if !ok {
			return invalid(setting, label+" names unknown right column")
		}
		if right.Type != left.Type {
			return invalid(setting, label+" compares different column types")
		}
		return nil
	}
	if err := parseValidationValue(left.Type, rule.Value, p); err != nil {
		return invalid(setting, label+" has invalid value")
	}
	return nil
}

func (p *Pack) checkGuard(rule *ValidationRule, guardInputs []celguard.Input, setting string) error {
	label := validationLabel(rule)
	if rule.Target != "" || rule.Tolerance != 0 || rule.Left != "" || rule.Operator != "" ||
		rule.Right != "" || rule.Value != "" || rule.Schedule != "" || rule.Column != "" {
		return invalid(setting, label+reasonFieldsForAnotherKind)
	}
	if strings.TrimSpace(rule.Name) == "" || strings.TrimSpace(rule.Expression) == "" {
		return invalid(setting, label+" guard needs name and expression")
	}
	compiled, err := celguard.Compile(guardInputs, []celguard.Guard{{Name: rule.Name, Expression: rule.Expression}})
	if err != nil {
		return invalid(setting, fmt.Sprintf("%s: %s", label, err.Error()))
	}
	rule.Compiled = compiled[0]
	return nil
}

func validationLabel(rule *ValidationRule) string {
	if rule.Name != "" && rule.Name != rule.Reason {
		return fmt.Sprintf("validation %q (guard %q)", rule.Reason, rule.Name)
	}
	return fmt.Sprintf("validation %q", rule.Reason)
}

func validationGuardInputs(fields []ReturnField) []celguard.Input {
	inputs := make([]celguard.Input, 0, len(fields))
	for _, field := range fields {
		inputs = append(inputs, celguard.Input{Name: field.ID, Type: validationGuardType(field.Type)})
	}
	return inputs
}

const (
	celGuardStringType         = "string"
	reasonFieldsForAnotherKind = " has fields for another kind"
	reasonUnsupportedOperator  = " has unsupported operator"
	reasonUnknownSchedule      = " names unknown schedule"
)

func validationGuardType(fieldType string) string {
	switch fieldType {
	case FieldTypeMoney, FieldTypeWholeNumber:
		return "int"
	case FieldTypeBoolean:
		return "bool"
	default:
		return celGuardStringType
	}
}

func validValidationOperator(operator, fieldType string) bool {
	switch operator {
	case "eq", "ne":
		return true
	case "lt", "lte", "gt", "gte":
		return fieldType != FieldTypeBoolean
	default:
		return false
	}
}

func parseValidationValue(fieldType, raw string, p *Pack) error {
	switch fieldType {
	case FieldTypeMoney:
		negative := strings.HasPrefix(raw, "-")
		text := strings.TrimPrefix(raw, "-")
		_, minor, err := domain.ParseMoneyInput(text, p.FractionalDigits)
		if err != nil {
			return err
		}
		if negative {
			minor = -minor
		}
		_, err = domain.NewMoney(p.Currency, p.FractionalDigits, minor)
		return err
	case FieldTypeWholeNumber:
		_, err := strconv.ParseInt(raw, 10, 64)
		return err
	case FieldTypeRate:
		_, err := domain.ParseDecimal(raw, maxRateFractionDigits)
		return err
	case FieldTypeDate:
		if !validDay(raw) {
			return fmt.Errorf("invalid date")
		}
		return nil
	case FieldTypeBoolean:
		if raw != "true" && raw != "false" {
			return fmt.Errorf("invalid boolean")
		}
		return nil
	default:
		return nil
	}
}

// RestoreReturnValidations rechecks an archived form's rules and recompiles
// the CEL guards omitted from the pack's JSON representation.
func (p *Pack) RestoreReturnValidations(def *ReturnDefinition) error {
	return p.checkDefinitionValidations(def, def.ReturnType)
}
