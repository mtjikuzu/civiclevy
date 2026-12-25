package formula

import (
	"fmt"
	"math/big"
	"slices"
	"strconv"
	"strings"

	"github.com/mtjikuzu/civiclevy/internal/domain"
)

const guardCostLimit uint64 = 10000

// Validate evaluates every declared validation rule and returns every failed
// rule in declaration order. Missing field values skip the rules that need
// them so an incomplete draft can still be checked; required-field checks
// belong to the draft shape layer. Schedules holds row content keyed by
// schedule code. It never modifies its inputs.
func Validate(def Definition, inputs, computed map[string]any, schedules map[string][]map[string]any, policy Policy) ([]Issue, error) {
	return validate(def, inputs, computed, schedules, evidence{}, policy, false)
}

// ValidateAvailable evaluates every declared validation rule like Validate,
// but skips equals_computed rules whose computed value is unavailable because
// an input of the draft is missing. It never reports a false failure for an
// incomplete draft.
func ValidateAvailable(def Definition, inputs, computed map[string]any, schedules map[string][]map[string]any, policy Policy) ([]Issue, error) {
	return validate(def, inputs, computed, schedules, evidence{}, policy, true)
}

// ValidatePostFiling evaluates every declared rule against an accepted version
// with prior accepted values available to history_average rules and standing
// monthly totals available to monthly_reconciliation rules, and returns every
// failed post-filing rule in declaration order. Other tiers are ignored.
func ValidatePostFiling(def Definition, inputs, computed map[string]any,
	history map[string][]any, policy Policy, periods ...StandingPeriods,
) ([]Issue, error) {
	standing := make(map[string]StandingPeriods, len(periods))
	for _, period := range periods {
		standing[period.ReturnType] = period
	}
	all, err := validate(def, inputs, computed, nil,
		evidence{history: history, standing: standing}, policy, false)
	if err != nil {
		return nil, err
	}
	issues := make([]Issue, 0)
	for _, issue := range all {
		if issue.Tier == TierPostFiling {
			issues = append(issues, issue)
		}
	}
	return issues, nil
}

type evidence struct {
	history  map[string][]any
	standing map[string]StandingPeriods
}

func validate(def Definition, inputs, computed map[string]any, schedules map[string][]map[string]any,
	ev evidence, policy Policy, allowMissingComputed bool,
) ([]Issue, error) {
	_, fields, err := prepare(def, policy)
	if err != nil {
		return nil, err
	}
	if err := validateInputs(inputs, fields, policy); err != nil {
		return nil, err
	}
	computedTargets := computationTargets(def.Computations)
	if err := checkValidationRules(def.Validations, fields, computedTargets, policy); err != nil {
		return nil, err
	}
	vars, err := guardVariables(def.Fields, inputs, computed, policy)
	if err != nil {
		return nil, err
	}
	ctx := ruleContext{
		fields: fields, inputs: inputs, computed: computed, schedules: schedules,
		history: ev.history, standing: ev.standing, vars: vars, policy: policy,
		allowMissingComputed: allowMissingComputed,
	}
	issues := make([]Issue, 0)
	for _, rule := range def.Validations {
		found, err := evaluateRule(rule, ctx)
		if err != nil {
			return nil, err
		}
		issues = append(issues, found...)
	}
	return issues, nil
}

type ruleContext struct {
	fields               map[string]Field
	inputs               map[string]any
	computed             map[string]any
	schedules            map[string][]map[string]any
	history              map[string][]any
	standing             map[string]StandingPeriods
	vars                 map[string]any
	policy               Policy
	allowMissingComputed bool
}

func computationTargets(comps []Computation) map[string]bool {
	targets := make(map[string]bool, len(comps))
	for _, comp := range comps {
		targets[comp.Target] = true
	}
	return targets
}

func checkValidationRules(rules []ValidationRule, fields map[string]Field, computed map[string]bool, policy Policy) error {
	reasons := make(map[string]bool, len(rules))
	for _, rule := range rules {
		if err := checkValidationHeader(rule, reasons); err != nil {
			return err
		}
		if err := checkValidationKind(rule, fields, computed, policy); err != nil {
			return err
		}
	}
	return nil
}

func checkValidationHeader(rule ValidationRule, reasons map[string]bool) error {
	switch rule.Tier {
	case TierBlocking, TierWarning, TierPostFiling:
	default:
		return fmt.Errorf("%w: validation %q has unknown tier", ErrInvalidDefinition, rule.Reason)
	}
	if strings.TrimSpace(rule.Reason) == "" {
		return fmt.Errorf("%w: validation rule missing reason", ErrInvalidDefinition)
	}
	if reasons[rule.Reason] {
		return fmt.Errorf("%w: validation reason %q repeats", ErrInvalidDefinition, rule.Reason)
	}
	reasons[rule.Reason] = true
	if strings.TrimSpace(rule.Pointer) == "" || !strings.HasPrefix(rule.Pointer, "/") {
		return fmt.Errorf("%w: validation %q missing pointer", ErrInvalidDefinition, rule.Reason)
	}
	if err := checkValidationVisibility(rule); err != nil {
		return err
	}
	switch rule.Kind {
	case ValidationEqualsComputed, ValidationCompare, ValidationScheduleSumEqual, ValidationRowCompare,
		ValidationTINFormat, ValidationGuard, ValidationHistoryAverage,
		ValidationMonthlyReconciliation:
	default:
		return fmt.Errorf("%w: validation %q has unknown kind", ErrInvalidDefinition, rule.Reason)
	}
	return checkValidationMode(rule)
}

func checkValidationMode(rule ValidationRule) error {
	if rule.Mode == "" {
		return nil
	}
	if rule.Mode != ValidationModeAutoCorrect {
		return fmt.Errorf("%w: validation %q has unknown mode", ErrInvalidDefinition, rule.Reason)
	}
	if rule.Kind != ValidationEqualsComputed {
		return fmt.Errorf("%w: validation %q mode applies only to equals_computed",
			ErrInvalidDefinition, rule.Reason)
	}
	if rule.Tier != TierBlocking {
		return fmt.Errorf("%w: validation %q auto_correct requires blocking tier",
			ErrInvalidDefinition, rule.Reason)
	}
	return nil
}

func checkValidationVisibility(rule ValidationRule) error {
	if rule.Tier == TierPostFiling {
		if rule.Visibility != VisibilityTaxpayer && rule.Visibility != VisibilityOfficer {
			return fmt.Errorf("%w: validation %q needs visibility taxpayer or officer",
				ErrInvalidDefinition, rule.Reason)
		}
		return nil
	}
	if rule.Visibility != "" {
		return fmt.Errorf("%w: validation %q visibility applies only to post-filing rules",
			ErrInvalidDefinition, rule.Reason)
	}
	return nil
}

func checkValidationKind(rule ValidationRule, fields map[string]Field, computed map[string]bool, policy Policy) error {
	if rule.Kind != ValidationHistoryAverage && rule.Periods != 0 {
		return fmt.Errorf("%w: validation %q has fields for another kind", ErrInvalidDefinition, rule.Reason)
	}
	if rule.Kind != ValidationMonthlyReconciliation &&
		(rule.SourceReturnType != "" || rule.SourceField != "") {
		return fmt.Errorf("%w: validation %q has fields for another kind", ErrInvalidDefinition, rule.Reason)
	}
	switch rule.Kind {
	case ValidationEqualsComputed:
		return checkEqualsKind(rule, fields, computed)
	case ValidationCompare:
		return checkCompareKind(rule, fields, policy)
	case ValidationScheduleSumEqual:
		return checkScheduleSumKind(rule, fields)
	case ValidationRowCompare:
		return checkRowCompareKind(rule)
	case ValidationTINFormat:
		return checkTINFormatKind(rule)
	case ValidationGuard:
		return checkGuardKind(rule)
	case ValidationHistoryAverage:
		return checkHistoryAverageKind(rule, fields)
	case ValidationMonthlyReconciliation:
		return checkMonthlyReconciliationKind(rule, fields)
	default:
		return nil
	}
}

func checkHistoryAverageKind(rule ValidationRule, fields map[string]Field) error {
	if rule.Tier != TierPostFiling {
		return fmt.Errorf("%w: validation %q history_average requires post-filing tier", ErrInvalidDefinition, rule.Reason)
	}
	if historyAverageHasForeignFields(rule) {
		return fmt.Errorf("%w: validation %q has fields for another kind", ErrInvalidDefinition, rule.Reason)
	}
	left, ok := fields[rule.Left]
	if rule.Left == "" || !ok {
		return fmt.Errorf("%w: validation %q names unknown left field", ErrInvalidDefinition, rule.Reason)
	}
	if left.Type != FieldTypeMoney && left.Type != FieldTypeWholeNumber {
		return fmt.Errorf("%w: validation %q history_average left field must be numeric", ErrInvalidDefinition, rule.Reason)
	}
	if !validOperator(rule.Operator, left.Type != FieldTypeBoolean) {
		return fmt.Errorf("%w: validation %q has unsupported operator", ErrInvalidDefinition, rule.Reason)
	}
	if rule.Periods < 0 {
		return fmt.Errorf("%w: validation %q has negative periods", ErrInvalidDefinition, rule.Reason)
	}
	return nil
}

func historyAverageHasForeignFields(rule ValidationRule) bool {
	return rule.Target != "" || rule.Tolerance != 0 || rule.Right != "" || rule.Value != "" ||
		rule.Schedule != "" || rule.Column != "" || rule.Name != "" || rule.Expression != "" ||
		rule.SourceReturnType != "" || rule.SourceField != ""
}

func checkMonthlyReconciliationKind(rule ValidationRule, fields map[string]Field) error {
	if rule.Tier != TierPostFiling {
		return fmt.Errorf("%w: validation %q monthly_reconciliation requires post-filing tier",
			ErrInvalidDefinition, rule.Reason)
	}
	if monthlyReconciliationHasForeignFields(rule) {
		return fmt.Errorf("%w: validation %q has fields for another kind", ErrInvalidDefinition, rule.Reason)
	}
	target, ok := fields[rule.Target]
	if rule.Target == "" || !ok || target.Type != FieldTypeMoney {
		return fmt.Errorf("%w: validation %q needs money target field", ErrInvalidDefinition, rule.Reason)
	}
	if strings.TrimSpace(rule.SourceReturnType) == "" || strings.TrimSpace(rule.SourceField) == "" {
		return fmt.Errorf("%w: validation %q needs sourceReturnType and sourceField",
			ErrInvalidDefinition, rule.Reason)
	}
	return nil
}

func monthlyReconciliationHasForeignFields(rule ValidationRule) bool {
	return rule.Tolerance != 0 || rule.Left != "" || rule.Operator != "" || rule.Right != "" ||
		rule.Value != "" || rule.Schedule != "" || rule.Column != "" || rule.Name != "" ||
		rule.Expression != ""
}

func checkEqualsKind(rule ValidationRule, fields map[string]Field, computed map[string]bool) error {
	field, ok := fields[rule.Target]
	if rule.Target == "" || !ok || !computed[rule.Target] {
		return fmt.Errorf("%w: validation %q target is not a computed field", ErrInvalidDefinition, rule.Reason)
	}
	if field.Type != FieldTypeMoney || rule.Tolerance < 0 {
		return fmt.Errorf("%w: validation %q needs money target and non-negative tolerance", ErrInvalidDefinition, rule.Reason)
	}
	return nil
}

func checkCompareKind(rule ValidationRule, fields map[string]Field, policy Policy) error {
	left, ok := fields[rule.Left]
	if !ok {
		return fmt.Errorf("%w: validation %q names unknown left field", ErrInvalidDefinition, rule.Reason)
	}
	if (rule.Right == "") == (rule.Value == "") {
		return fmt.Errorf("%w: validation %q needs one right operand", ErrInvalidDefinition, rule.Reason)
	}
	if rule.Right != "" {
		right, ok := fields[rule.Right]
		if !ok || right.Type != left.Type {
			return fmt.Errorf("%w: validation %q compares different fields", ErrInvalidDefinition, rule.Reason)
		}
	} else if _, err := parseValidationLiteral(left.Type, rule.Value, policy); err != nil {
		return fmt.Errorf("%w: validation %q has invalid value", ErrInvalidDefinition, rule.Reason)
	}
	if !validOperator(rule.Operator, left.Type != FieldTypeBoolean) {
		return fmt.Errorf("%w: validation %q has unsupported operator", ErrInvalidDefinition, rule.Reason)
	}
	return nil
}

func checkScheduleSumKind(rule ValidationRule, fields map[string]Field) error {
	field, ok := fields[rule.Target]
	if !ok || field.Type != FieldTypeMoney && field.Type != FieldTypeWholeNumber {
		return fmt.Errorf("%w: validation %q needs numeric target", ErrInvalidDefinition, rule.Reason)
	}
	if rule.Schedule == "" || rule.Column == "" || rule.Tolerance < 0 ||
		field.Type == FieldTypeWholeNumber && rule.Tolerance != 0 {
		return fmt.Errorf("%w: validation %q has invalid schedule rule", ErrInvalidDefinition, rule.Reason)
	}
	return nil
}

func checkRowCompareKind(rule ValidationRule) error {
	if rule.Schedule == "" || rule.Left == "" || (rule.Right == "") == (rule.Value == "") ||
		!validOperator(rule.Operator, true) {
		return fmt.Errorf("%w: validation %q has invalid row rule", ErrInvalidDefinition, rule.Reason)
	}
	return nil
}

func checkTINFormatKind(rule ValidationRule) error {
	if rule.Tier != TierBlocking {
		return fmt.Errorf("%w: validation %q tin_format requires blocking tier",
			ErrInvalidDefinition, rule.Reason)
	}
	if rule.Target != "" || rule.Tolerance != 0 || rule.Left != "" || rule.Operator != "" ||
		rule.Right != "" || rule.Value != "" || rule.Name != "" || rule.Expression != "" {
		return fmt.Errorf("%w: validation %q has fields for another kind",
			ErrInvalidDefinition, rule.Reason)
	}
	if strings.TrimSpace(rule.Schedule) == "" || strings.TrimSpace(rule.Column) == "" {
		return fmt.Errorf("%w: validation %q needs schedule and column",
			ErrInvalidDefinition, rule.Reason)
	}
	return nil
}

func checkGuardKind(rule ValidationRule) error {
	if rule.Name == "" || rule.Expression == "" || rule.Guard.Checked() == nil {
		return fmt.Errorf("%w: validation %q guard is not compiled", ErrInvalidDefinition, rule.Reason)
	}
	return nil
}

func evaluateRule(rule ValidationRule, ctx ruleContext) ([]Issue, error) {
	switch rule.Kind {
	case ValidationEqualsComputed:
		return evaluateEqualsComputed(rule, ctx.inputs, ctx.computed, ctx.allowMissingComputed)
	case ValidationCompare:
		return evaluateCompare(rule, ctx.fields, ctx.inputs, ctx.computed, ctx.policy)
	case ValidationScheduleSumEqual:
		return evaluateScheduleSumEquals(rule, ctx.fields, ctx.inputs, ctx.computed, ctx.schedules, ctx.policy)
	case ValidationRowCompare:
		return evaluateRowCompare(rule, ctx.schedules, ctx.policy)
	case ValidationTINFormat:
		return evaluateTINFormat(rule, ctx.schedules, ctx.policy)
	case ValidationGuard:
		return evaluateGuard(rule, ctx.fields, ctx.vars)
	case ValidationHistoryAverage:
		return evaluateHistoryAverage(rule, ctx.inputs, ctx.computed, ctx.history)
	case ValidationMonthlyReconciliation:
		return evaluateMonthlyReconciliation(rule, ctx.inputs, ctx.computed, ctx.standing)
	default:
		return nil, fmt.Errorf("%w: validation %q has unknown kind", ErrInvalidDefinition, rule.Reason)
	}
}

func evaluateEqualsComputed(rule ValidationRule, inputs, computed map[string]any, allowMissingComputed bool) ([]Issue, error) {
	declaredRaw, ok := inputs[rule.Target]
	if !ok {
		return nil, nil
	}
	computedRaw, ok := computed[rule.Target]
	if !ok {
		if allowMissingComputed {
			return nil, nil
		}
		return nil, fmt.Errorf("%w: missing computed value for %s", ErrInvalidValue, rule.Target)
	}
	declared, ok := declaredRaw.(domain.Money)
	if !ok {
		return nil, fmt.Errorf("%w: %s is not money", ErrInvalidValue, rule.Target)
	}
	target, ok := computedRaw.(domain.Money)
	if !ok {
		return nil, fmt.Errorf("%w: computed %s is not money", ErrInvalidValue, rule.Target)
	}
	difference, err := absoluteMoneyDifference(declared, target)
	if err != nil {
		return nil, err
	}
	if difference.MinorUnits() > rule.Tolerance {
		return []Issue{newIssue(rule, rule.Pointer)}, nil
	}
	return nil, nil
}

func absoluteMoneyDifference(a, b domain.Money) (domain.Money, error) {
	if order, err := a.Compare(b); err == nil && order >= 0 {
		return a.Sub(b)
	} else if err != nil {
		return domain.Money{}, err
	}
	return b.Sub(a)
}

func evaluateCompare(rule ValidationRule, fields map[string]Field, inputs, computed map[string]any, policy Policy) ([]Issue, error) {
	leftField, ok := fields[rule.Left]
	if !ok {
		return nil, fmt.Errorf("%w: validation %q names unknown field", ErrInvalidDefinition, rule.Reason)
	}
	left, ok := resolveFieldValue(rule.Left, inputs, computed)
	if !ok {
		return nil, nil
	}
	right, present, err := resolveCompareRight(rule, leftField.Type, inputs, computed, policy)
	if err != nil || !present {
		return nil, err
	}
	holds, err := holdsOperator(rule.Operator, left, right)
	if err != nil {
		return nil, err
	}
	if holds {
		return nil, nil
	}
	return []Issue{newIssue(rule, rule.Pointer)}, nil
}

func resolveCompareRight(rule ValidationRule, fieldType string, inputs, computed map[string]any, policy Policy) (any, bool, error) {
	if rule.Right != "" {
		value, ok := resolveFieldValue(rule.Right, inputs, computed)
		return value, ok, nil
	}
	value, err := parseValidationLiteral(fieldType, rule.Value, policy)
	if err != nil {
		return nil, false, fmt.Errorf("%w: validation %q has invalid value", ErrInvalidDefinition, rule.Reason)
	}
	return value, true, nil
}

func resolveFieldValue(id string, inputs, computed map[string]any) (any, bool) {
	if value, ok := inputs[id]; ok {
		return value, true
	}
	value, ok := computed[id]
	return value, ok
}

func evaluateScheduleSumEquals(rule ValidationRule, fields map[string]Field, inputs, computed map[string]any, schedules map[string][]map[string]any, policy Policy) ([]Issue, error) {
	targetField, ok := fields[rule.Target]
	if !ok {
		return nil, fmt.Errorf("%w: validation %q names unknown target", ErrInvalidDefinition, rule.Reason)
	}
	rows, present := schedules[rule.Schedule]
	if !present {
		return nil, nil
	}
	target, ok := resolveFieldValue(rule.Target, inputs, computed)
	if !ok {
		return nil, nil
	}
	sum, err := sumScheduleColumn(targetField.Type, rows, rule.Column, policy)
	if err != nil {
		return nil, err
	}
	within, err := compareWithinTolerance(targetField.Type, target, sum, rule.Tolerance)
	if err != nil {
		return nil, err
	}
	if within {
		return nil, nil
	}
	return []Issue{newIssue(rule, rule.Pointer)}, nil
}

func sumScheduleColumn(fieldType string, rows []map[string]any, column string, policy Policy) (any, error) {
	switch fieldType {
	case FieldTypeMoney:
		return sumMoneyColumn(rows, column, policy)
	case FieldTypeWholeNumber:
		return sumWholeColumn(rows, column)
	default:
		return nil, fmt.Errorf("%w: schedule target is not numeric", ErrInvalidDefinition)
	}
}

func sumMoneyColumn(rows []map[string]any, column string, policy Policy) (any, error) {
	total, err := domain.NewMoney(policy.Currency, policy.Scale, 0)
	if err != nil {
		return nil, fmt.Errorf("%w: %w", ErrInvalidDefinition, err)
	}
	for _, row := range rows {
		value, ok := row[column].(domain.Money)
		if !ok {
			return nil, fmt.Errorf("%w: schedule column %s is not money", ErrInvalidValue, column)
		}
		total, err = total.Add(value)
		if err != nil {
			return nil, fmt.Errorf("%w: %w", ErrInvalidValue, err)
		}
	}
	return total, nil
}

func sumWholeColumn(rows []map[string]any, column string) (any, error) {
	var total int64
	for _, row := range rows {
		value, ok := row[column].(int64)
		if !ok {
			return nil, fmt.Errorf("%w: schedule column %s is not a whole number", ErrInvalidValue, column)
		}
		next, err := checkedAdd(total, value)
		if err != nil {
			return nil, err
		}
		total = next
	}
	return total, nil
}

func compareWithinTolerance(fieldType string, target, sum any, tolerance int64) (bool, error) {
	switch fieldType {
	case FieldTypeMoney:
		targetMoney, ok := target.(domain.Money)
		if !ok {
			return false, fmt.Errorf("%w: target is not money", ErrInvalidValue)
		}
		sumMoney, ok := sum.(domain.Money)
		if !ok {
			return false, fmt.Errorf("%w: schedule sum is not money", ErrInvalidValue)
		}
		difference, err := absoluteMoneyDifference(targetMoney, sumMoney)
		if err != nil {
			return false, err
		}
		return difference.MinorUnits() <= tolerance, nil
	case FieldTypeWholeNumber:
		targetWhole, ok := target.(int64)
		if !ok {
			return false, fmt.Errorf("%w: target is not a whole number", ErrInvalidValue)
		}
		sumWhole, ok := sum.(int64)
		if !ok {
			return false, fmt.Errorf("%w: schedule sum is not a whole number", ErrInvalidValue)
		}
		return targetWhole == sumWhole, nil
	default:
		return false, fmt.Errorf("%w: target is not numeric", ErrInvalidDefinition)
	}
}

func evaluateRowCompare(rule ValidationRule, schedules map[string][]map[string]any, policy Policy) ([]Issue, error) {
	rows, present := schedules[rule.Schedule]
	if !present {
		return nil, nil
	}
	issues := make([]Issue, 0)
	for i, row := range rows {
		left, ok := row[rule.Left]
		if !ok {
			return nil, fmt.Errorf("%w: row %d missing %s", ErrInvalidValue, i+1, rule.Left)
		}
		right, err := rowCompareRight(rule, left, row, policy)
		if err != nil {
			return nil, err
		}
		holds, err := holdsOperator(rule.Operator, left, right)
		if err != nil {
			return nil, err
		}
		if !holds {
			pointer := strings.ReplaceAll(rule.Pointer, "{row}", strconv.Itoa(i+1))
			issues = append(issues, newIssue(rule, pointer))
		}
	}
	return issues, nil
}

func evaluateTINFormat(rule ValidationRule, schedules map[string][]map[string]any,
	policy Policy,
) ([]Issue, error) {
	rows, present := schedules[rule.Schedule]
	if !present {
		return nil, nil
	}
	if policy.TINValid == nil {
		return nil, fmt.Errorf("%w: validation %q needs a TIN validator",
			ErrInvalidDefinition, rule.Reason)
	}
	issues := make([]Issue, 0)
	for i, row := range rows {
		value, ok := row[rule.Column]
		if !ok {
			return nil, fmt.Errorf("%w: row %d missing %s", ErrInvalidValue, i+1, rule.Column)
		}
		text, ok := value.(string)
		if !ok {
			return nil, fmt.Errorf("%w: row %d %s is not text", ErrInvalidValue, i+1, rule.Column)
		}
		if policy.TINValid(text) {
			continue
		}
		pointer := strings.ReplaceAll(rule.Pointer, "{row}", strconv.Itoa(i+1))
		issues = append(issues, newIssue(rule, pointer))
	}
	return issues, nil
}

func rowCompareRight(rule ValidationRule, left any, row map[string]any, policy Policy) (any, error) {
	if rule.Right != "" {
		right, ok := row[rule.Right]
		if !ok {
			return nil, fmt.Errorf("%w: row missing %s", ErrInvalidValue, rule.Right)
		}
		return right, nil
	}
	fieldType := dynamicFieldType(left)
	value, err := parseValidationLiteral(fieldType, rule.Value, policy)
	if err != nil {
		return nil, fmt.Errorf("%w: validation %q has invalid value", ErrInvalidDefinition, rule.Reason)
	}
	return value, nil
}

func dynamicFieldType(value any) string {
	switch value.(type) {
	case domain.Money:
		return FieldTypeMoney
	case int64:
		return FieldTypeWholeNumber
	case domain.Decimal:
		return FieldTypeRate
	case bool:
		return FieldTypeBoolean
	default:
		return FieldTypeText
	}
}

func evaluateMonthlyReconciliation(rule ValidationRule, inputs, computed map[string]any,
	standing map[string]StandingPeriods,
) ([]Issue, error) {
	annualRaw, ok := resolveFieldValue(rule.Target, inputs, computed)
	if !ok {
		return nil, nil
	}
	period, ok := standing[rule.SourceReturnType]
	if !ok {
		return nil, nil
	}
	annual, ok := annualRaw.(domain.Money)
	if !ok {
		return nil, fmt.Errorf("%w: %s is not money", ErrInvalidValue, rule.Target)
	}
	sumRaw, ok := period.Sums[rule.SourceField]
	if !ok {
		zero, err := annual.Sub(annual)
		if err != nil {
			return nil, err
		}
		sumRaw = zero
	}
	sum, ok := sumRaw.(domain.Money)
	if !ok {
		return nil, fmt.Errorf("%w: standing sum for %s is not money", ErrInvalidValue, rule.SourceField)
	}
	difference, err := absoluteMoneyDifference(annual, sum)
	if err != nil {
		return nil, err
	}
	missing := slices.Clone(period.MissingMonths)
	slices.Sort(missing)
	if difference.MinorUnits() == 0 && len(missing) == 0 {
		return nil, nil
	}
	issue := newIssue(rule, rule.Pointer)
	issue.Detail = monthlyReconciliationDetail(rule.Target, annual, sum, difference, missing)
	return []Issue{issue}, nil
}

func monthlyReconciliationDetail(target string, annual, sum, difference domain.Money,
	missing []string,
) string {
	detail := fmt.Sprintf("annual %s %s matches the standing monthly total %s",
		target, annual.String(), sum.String())
	if difference.MinorUnits() != 0 {
		detail = fmt.Sprintf("annual %s %s differs from the standing monthly total %s by %s",
			target, annual.String(), sum.String(), difference.String())
	}
	if len(missing) > 0 {
		detail += "; missing monthly returns: " + strings.Join(missing, ", ")
	}
	return detail
}

func evaluateHistoryAverage(rule ValidationRule, inputs, computed map[string]any,
	history map[string][]any,
) ([]Issue, error) {
	current, ok := resolveFieldValue(rule.Left, inputs, computed)
	if !ok {
		return nil, nil
	}
	periods := rule.Periods
	if periods == 0 {
		periods = 3
	}
	values := history[rule.Left]
	if periods < 1 || len(values) < periods {
		return nil, nil
	}
	order, err := compareHistoryAverage(rule.Left, current, values[:periods], periods)
	if err != nil {
		return nil, err
	}
	holds, err := applyOrder(rule.Operator, order)
	if err != nil {
		return nil, err
	}
	if holds {
		return nil, nil
	}
	issue := newIssue(rule, rule.Pointer)
	issue.Detail = fmt.Sprintf("%s tripped %s against the average of the last %d accepted versions",
		rule.Left, rule.Reason, periods)
	return []Issue{issue}, nil
}

func compareHistoryAverage(fieldID string, current any, values []any,
	periods int,
) (int, error) {
	switch left := current.(type) {
	case domain.Money:
		return compareMoneyHistory(fieldID, left, values, periods)
	case int64:
		return compareWholeHistory(fieldID, left, values, periods)
	default:
		return 0, fmt.Errorf("%w: history_average field %s is not numeric", ErrInvalidValue, fieldID)
	}
}

func compareMoneyHistory(fieldID string, left domain.Money, values []any,
	periods int,
) (int, error) {
	sum := new(big.Int)
	for _, raw := range values {
		value, ok := raw.(domain.Money)
		if !ok {
			return 0, fmt.Errorf("%w: history for %s is not money", ErrInvalidValue, fieldID)
		}
		if _, err := value.Compare(left); err != nil {
			return 0, fmt.Errorf("%w: history for %s has wrong unit", ErrInvalidValue, fieldID)
		}
		sum.Add(sum, big.NewInt(value.MinorUnits()))
	}
	lhs := new(big.Int).Mul(big.NewInt(left.MinorUnits()), big.NewInt(int64(periods)))
	return lhs.Cmp(sum), nil
}

func compareWholeHistory(fieldID string, left int64, values []any,
	periods int,
) (int, error) {
	sum := new(big.Int)
	for _, raw := range values {
		value, ok := raw.(int64)
		if !ok {
			return 0, fmt.Errorf("%w: history for %s is not a whole number", ErrInvalidValue, fieldID)
		}
		sum.Add(sum, big.NewInt(value))
	}
	lhs := new(big.Int).Mul(big.NewInt(left), big.NewInt(int64(periods)))
	return lhs.Cmp(sum), nil
}

func evaluateGuard(rule ValidationRule, fields map[string]Field, vars map[string]any) ([]Issue, error) {
	for _, identifier := range rule.Guard.Identifiers() {
		if _, declared := fields[identifier]; !declared {
			continue
		}
		if _, present := vars[identifier]; !present {
			return nil, nil
		}
	}
	result, err := rule.Guard.Evaluate(vars, guardCostLimit)
	if err != nil {
		return nil, err
	}
	if result.Passed {
		return nil, nil
	}
	return []Issue{newIssue(rule, rule.Pointer)}, nil
}

func guardVariables(fields []Field, inputs, computed map[string]any, policy Policy) (map[string]any, error) {
	vars := make(map[string]any, len(fields))
	for _, field := range fields {
		value, ok := resolveFieldValue(field.ID, inputs, computed)
		if !ok {
			continue
		}
		converted, err := guardValue(field, value, policy)
		if err != nil {
			return nil, err
		}
		vars[field.ID] = converted
	}
	return vars, nil
}

func guardValue(field Field, value any, policy Policy) (any, error) {
	switch field.Type {
	case FieldTypeMoney:
		money, ok := value.(domain.Money)
		if !ok {
			return nil, fmt.Errorf("%w: field %s is not money", ErrInvalidValue, field.ID)
		}
		zero, err := domain.NewMoney(policy.Currency, policy.Scale, 0)
		if err != nil {
			return nil, fmt.Errorf("%w: %w", ErrInvalidDefinition, err)
		}
		if _, err := money.Compare(zero); err != nil {
			return nil, fmt.Errorf("%w: field %s has wrong unit", ErrInvalidValue, field.ID)
		}
		return money.MinorUnits(), nil
	case FieldTypeWholeNumber:
		whole, ok := value.(int64)
		if !ok {
			return nil, fmt.Errorf("%w: field %s is not a whole number", ErrInvalidValue, field.ID)
		}
		return whole, nil
	case FieldTypeRate:
		rate, ok := value.(domain.Decimal)
		if !ok {
			return nil, fmt.Errorf("%w: field %s is not a rate", ErrInvalidValue, field.ID)
		}
		return rate.String(), nil
	case FieldTypeDate, FieldTypeText, FieldTypeChoice:
		text, ok := value.(string)
		if !ok {
			return nil, fmt.Errorf("%w: field %s is not text", ErrInvalidValue, field.ID)
		}
		return text, nil
	case FieldTypeBoolean:
		flag, ok := value.(bool)
		if !ok {
			return nil, fmt.Errorf("%w: field %s is not boolean", ErrInvalidValue, field.ID)
		}
		return flag, nil
	default:
		return nil, fmt.Errorf("%w: unknown field type", ErrInvalidDefinition)
	}
}

func holdsOperator(operator string, left, right any) (bool, error) {
	switch leftValue := left.(type) {
	case domain.Money:
		return holdsMoneyOperator(operator, leftValue, right)
	case int64:
		return holdsWholeOperator(operator, leftValue, right)
	case string:
		return holdsTextOperator(operator, leftValue, right)
	case domain.Decimal:
		return holdsRateOperator(operator, leftValue, right)
	case bool:
		return holdsBoolOperator(operator, leftValue, right)
	default:
		return false, fmt.Errorf("%w: unsupported compared value", ErrInvalidValue)
	}
}

func holdsMoneyOperator(operator string, left domain.Money, right any) (bool, error) {
	rightValue, ok := right.(domain.Money)
	if !ok {
		return false, fmt.Errorf("%w: compared values are different types", ErrInvalidValue)
	}
	order, err := left.Compare(rightValue)
	if err != nil {
		return false, fmt.Errorf("%w: %w", ErrInvalidValue, err)
	}
	return applyOrder(operator, order)
}

func holdsWholeOperator(operator string, left int64, right any) (bool, error) {
	rightValue, ok := right.(int64)
	if !ok {
		return false, fmt.Errorf("%w: compared values are different types", ErrInvalidValue)
	}
	return applyOrder(operator, compareInt64(left, rightValue))
}

func holdsTextOperator(operator, left string, right any) (bool, error) {
	rightValue, ok := right.(string)
	if !ok {
		return false, fmt.Errorf("%w: compared values are different types", ErrInvalidValue)
	}
	return applyOrder(operator, strings.Compare(left, rightValue))
}

func holdsRateOperator(operator string, left domain.Decimal, right any) (bool, error) {
	rightValue, ok := right.(domain.Decimal)
	if !ok {
		return false, fmt.Errorf("%w: compared values are different types", ErrInvalidValue)
	}
	order, err := compareDecimal(left, rightValue)
	if err != nil {
		return false, err
	}
	return applyOrder(operator, order)
}

func holdsBoolOperator(operator string, left bool, right any) (bool, error) {
	rightValue, ok := right.(bool)
	if !ok || operator != "eq" && operator != "ne" {
		return false, fmt.Errorf("%w: boolean comparison is invalid", ErrInvalidValue)
	}
	if operator == "eq" {
		return left == rightValue, nil
	}
	return left != rightValue, nil
}

func applyOrder(operator string, order int) (bool, error) {
	switch operator {
	case "eq":
		return order == 0, nil
	case "ne":
		return order != 0, nil
	case "lt":
		return order < 0, nil
	case "lte":
		return order <= 0, nil
	case "gt":
		return order > 0, nil
	case "gte":
		return order >= 0, nil
	default:
		return false, fmt.Errorf("%w: unknown validation operator", ErrInvalidDefinition)
	}
}

func compareInt64(a, b int64) int {
	switch {
	case a < b:
		return -1
	case a > b:
		return 1
	default:
		return 0
	}
}

func compareDecimal(a, b domain.Decimal) (int, error) {
	left, ok := new(big.Rat).SetString(a.String())
	if !ok {
		return 0, fmt.Errorf("%w: invalid rate", ErrInvalidValue)
	}
	right, ok := new(big.Rat).SetString(b.String())
	if !ok {
		return 0, fmt.Errorf("%w: invalid rate", ErrInvalidValue)
	}
	return left.Cmp(right), nil
}

func validOperator(operator string, ordered bool) bool {
	switch operator {
	case "eq", "ne":
		return true
	case "lt", "lte", "gt", "gte":
		return ordered
	default:
		return false
	}
}

func parseValidationLiteral(fieldType, raw string, policy Policy) (any, error) {
	switch fieldType {
	case FieldTypeMoney:
		negative := strings.HasPrefix(raw, "-")
		text := strings.TrimPrefix(raw, "-")
		_, minor, err := domain.ParseMoneyInput(text, policy.Scale)
		if err != nil {
			return nil, err
		}
		if negative {
			minor = -minor
		}
		return domain.NewMoney(policy.Currency, policy.Scale, minor)
	case FieldTypeWholeNumber:
		return strconv.ParseInt(raw, 10, 64)
	case FieldTypeRate:
		return domain.ParseDecimal(raw, maxRateFractionDigits)
	case FieldTypeDate:
		if !validDay(raw) {
			return nil, fmt.Errorf("invalid date")
		}
		return raw, nil
	case FieldTypeBoolean:
		if raw != "true" && raw != "false" {
			return nil, fmt.Errorf("invalid boolean")
		}
		return raw == "true", nil
	default:
		return raw, nil
	}
}

func newIssue(rule ValidationRule, pointer string) Issue {
	return Issue{
		Reason:     rule.Reason,
		Tier:       rule.Tier,
		Pointer:    pointer,
		Detail:     "validation rule " + rule.Reason + " failed",
		Visibility: rule.Visibility,
	}
}
