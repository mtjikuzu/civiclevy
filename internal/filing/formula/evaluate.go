package formula

import (
	"fmt"
	"math"
	"math/big"
	"strconv"
	"time"

	"github.com/mtjikuzu/civiclevy/internal/domain"
)

// Evaluate computes every declared computation over the supplied typed
// values. Money values are domain.Money, whole numbers are int64, rates are
// domain.Decimal, dates and text are strings and booleans are bool. The day
// selects dated rate rows. On any refusal it returns no computed value.
func Evaluate(def Definition, inputs map[string]any, day string, policy Policy) (map[string]any, error) {
	computed, _, err := evaluate(def, inputs, day, policy, false)
	return computed, err
}

// EvaluatePinned computes every declared computation like Evaluate and also
// returns, in evaluation order, the dated rate and bracket rows it used.
func EvaluatePinned(def Definition, inputs map[string]any, day string, policy Policy) (map[string]any, []RuleRow, error) {
	return evaluate(def, inputs, day, policy, false)
}

// EvaluateAvailable computes every declared computation whose inputs are
// present. A computation blocked by a missing input is skipped so an
// incomplete draft can still be checked; a present input or a missing dated
// rule is still refused. It never returns a partial map on a refusal.
func EvaluateAvailable(def Definition, inputs map[string]any, day string, policy Policy) (map[string]any, error) {
	computed, _, err := EvaluateAvailablePinned(def, inputs, day, policy)
	return computed, err
}

// EvaluateAvailablePinned preserves the rows used to check incomplete captures.
func EvaluateAvailablePinned(def Definition, inputs map[string]any, day string, policy Policy) (map[string]any, []RuleRow, error) {
	return evaluate(def, inputs, day, policy, true)
}

func evaluate(def Definition, inputs map[string]any, day string, policy Policy, allowMissing bool) (map[string]any, []RuleRow, error) {
	ordered, fields, err := prepare(def, policy)
	if err != nil {
		return nil, nil, err
	}
	if err := validateInputs(inputs, fields, policy); err != nil {
		return nil, nil, err
	}
	state := make(map[string]any, len(inputs)+len(ordered))
	for id, value := range inputs {
		state[id] = value
	}
	computed := make(map[string]any, len(ordered))
	rules := make([]RuleRow, 0)
	for _, comp := range ordered {
		if allowMissing && !inputsReady(comp.Inputs, state) {
			continue
		}
		value, err := evalComputation(comp, fields[comp.Target], state, def, day, policy, &rules)
		if err != nil {
			return nil, nil, err
		}
		state[comp.Target] = value
		computed[comp.Target] = value
	}
	return computed, rules, nil
}

func inputsReady(inputs []string, state map[string]any) bool {
	for _, input := range inputs {
		if _, ok := state[input]; !ok {
			return false
		}
	}
	return true
}

func prepare(def Definition, policy Policy) ([]Computation, map[string]Field, error) {
	if err := validatePolicy(policy); err != nil {
		return nil, nil, err
	}
	fields, err := indexFields(def.Fields)
	if err != nil {
		return nil, nil, err
	}
	targets := make(map[string]bool, len(def.Computations))
	for _, comp := range def.Computations {
		if err := validateReferences(comp, fields, targets); err != nil {
			return nil, nil, err
		}
		targets[comp.Target] = true
	}
	ordered, err := orderComputations(def.Computations, targets)
	if err != nil {
		return nil, nil, err
	}
	return ordered, fields, nil
}

func validatePolicy(policy Policy) error {
	if _, err := domain.NewMoney(policy.Currency, policy.Scale, 0); err != nil {
		return fmt.Errorf("%w: %w", ErrInvalidDefinition, err)
	}
	if policy.Rounding != domain.HalfUp {
		return fmt.Errorf("%w: unsupported rounding", ErrInvalidDefinition)
	}
	return nil
}

func indexFields(fields []Field) (map[string]Field, error) {
	index := make(map[string]Field, len(fields))
	for _, field := range fields {
		if field.ID == "" {
			return nil, fmt.Errorf("%w: field id missing", ErrInvalidDefinition)
		}
		if _, exists := index[field.ID]; exists {
			return nil, fmt.Errorf("%w: duplicate field %s", ErrInvalidDefinition, field.ID)
		}
		switch field.Type {
		case FieldTypeMoney, FieldTypeWholeNumber, FieldTypeRate, FieldTypeDate,
			FieldTypeText, FieldTypeChoice, FieldTypeBoolean:
		default:
			return nil, fmt.Errorf("%w: unknown field type", ErrInvalidDefinition)
		}
		index[field.ID] = field
	}
	return index, nil
}

func validateReferences(comp Computation, fields map[string]Field, targets map[string]bool) error {
	if _, ok := fields[comp.Target]; !ok {
		return fmt.Errorf("%w: unknown field %q", ErrInvalidDefinition, comp.Target)
	}
	if targets[comp.Target] {
		return fmt.Errorf("%w: duplicate computation target %q", ErrInvalidDefinition, comp.Target)
	}
	seen := make(map[string]bool, len(comp.Inputs))
	for _, input := range comp.Inputs {
		if _, ok := fields[input]; !ok {
			return fmt.Errorf("%w: unknown field %q", ErrInvalidDefinition, input)
		}
		if seen[input] {
			return fmt.Errorf("%w: duplicate input %q", ErrInvalidDefinition, input)
		}
		seen[input] = true
	}
	return nil
}

func orderComputations(comps []Computation, targets map[string]bool) ([]Computation, error) {
	byTarget := make(map[string]Computation, len(comps))
	for _, comp := range comps {
		byTarget[comp.Target] = comp
	}
	order := &computationOrder{targets: targets, byTarget: byTarget, state: map[string]int{}}
	for _, comp := range comps {
		if err := order.visit(comp.Target); err != nil {
			return nil, err
		}
	}
	return order.ordered, nil
}

type computationOrder struct {
	targets  map[string]bool
	byTarget map[string]Computation
	state    map[string]int
	ordered  []Computation
}

func (o *computationOrder) visit(target string) error {
	switch o.state[target] {
	case 1:
		return fmt.Errorf("%w: computation cycle at %q", ErrInvalidDefinition, target)
	case 2:
		return nil
	}
	o.state[target] = 1
	for _, input := range o.byTarget[target].Inputs {
		if !o.targets[input] {
			continue
		}
		if err := o.visit(input); err != nil {
			return err
		}
	}
	o.state[target] = 2
	o.ordered = append(o.ordered, o.byTarget[target])
	return nil
}

func validateInputs(inputs map[string]any, fields map[string]Field, policy Policy) error {
	zero, err := domain.NewMoney(policy.Currency, policy.Scale, 0)
	if err != nil {
		return fmt.Errorf("%w: %w", ErrInvalidDefinition, err)
	}
	for id, value := range inputs {
		field, ok := fields[id]
		if !ok {
			return fmt.Errorf("%w: unknown field %q", ErrInvalidValue, id)
		}
		if err := checkFieldValue(field, value, zero); err != nil {
			return err
		}
	}
	return nil
}

func checkFieldValue(field Field, value any, zero domain.Money) error {
	valid := false
	switch field.Type {
	case FieldTypeMoney:
		money, ok := value.(domain.Money)
		valid = ok && compatibleUnit(money, zero)
	case FieldTypeWholeNumber:
		_, valid = value.(int64)
	case FieldTypeRate:
		_, valid = value.(domain.Decimal)
	case FieldTypeDate:
		day, ok := value.(string)
		valid = ok && validDay(day)
	case FieldTypeText, FieldTypeChoice:
		_, valid = value.(string)
	case FieldTypeBoolean:
		_, valid = value.(bool)
	default:
		return fmt.Errorf("%w: unknown field type", ErrInvalidDefinition)
	}
	if !valid {
		return fmt.Errorf("%w: field %s has wrong type or money unit", ErrInvalidValue, field.ID)
	}
	return nil
}

func compatibleUnit(money, zero domain.Money) bool {
	_, err := money.Compare(zero)
	return err == nil
}

func evalComputation(comp Computation, target Field, state map[string]any, def Definition, day string, policy Policy, rules *[]RuleRow) (any, error) {
	switch comp.Kind {
	case KindSum:
		return evalSum(comp, target, state)
	case KindSubtract:
		return evalSubtract(comp, target, state)
	case KindMultiplyRate:
		return evalMultiplyRate(comp, target, state, def, day, policy, rules)
	case KindClamp:
		return evalClamp(comp, target, state, policy)
	case KindBracket:
		return evalBracket(comp, target, state, def, day, policy, rules)
	default:
		return nil, fmt.Errorf("%w: unknown computation kind", ErrInvalidDefinition)
	}
}

func evalSum(comp Computation, target Field, state map[string]any) (any, error) {
	if len(comp.Inputs) == 0 {
		return nil, fmt.Errorf("%w: sum needs inputs", ErrInvalidDefinition)
	}
	switch target.Type {
	case FieldTypeMoney:
		return sumMoney(comp.Inputs, state)
	case FieldTypeWholeNumber:
		return sumWhole(comp.Inputs, state)
	default:
		return nil, fmt.Errorf("%w: sum requires a numeric target", ErrInvalidDefinition)
	}
}

func evalSubtract(comp Computation, target Field, state map[string]any) (any, error) {
	if len(comp.Inputs) == 0 {
		return nil, fmt.Errorf("%w: subtract needs inputs", ErrInvalidDefinition)
	}
	switch target.Type {
	case FieldTypeMoney:
		return subtractMoney(comp.Inputs, state)
	case FieldTypeWholeNumber:
		return subtractWhole(comp.Inputs, state)
	default:
		return nil, fmt.Errorf("%w: subtract requires a numeric target", ErrInvalidDefinition)
	}
}

func sumMoney(inputs []string, state map[string]any) (any, error) {
	total, err := moneyInput(state, inputs[0])
	if err != nil {
		return nil, err
	}
	for _, input := range inputs[1:] {
		value, err := moneyInput(state, input)
		if err != nil {
			return nil, err
		}
		total, err = total.Add(value)
		if err != nil {
			return nil, fmt.Errorf("formula: sum %s: %w", input, err)
		}
	}
	return total, nil
}

func subtractMoney(inputs []string, state map[string]any) (any, error) {
	total, err := moneyInput(state, inputs[0])
	if err != nil {
		return nil, err
	}
	for _, input := range inputs[1:] {
		value, err := moneyInput(state, input)
		if err != nil {
			return nil, err
		}
		total, err = total.Sub(value)
		if err != nil {
			return nil, fmt.Errorf("formula: subtract %s: %w", input, err)
		}
	}
	return total, nil
}

func sumWhole(inputs []string, state map[string]any) (any, error) {
	total, err := wholeInput(state, inputs[0])
	if err != nil {
		return nil, err
	}
	for _, input := range inputs[1:] {
		value, err := wholeInput(state, input)
		if err != nil {
			return nil, err
		}
		total, err = checkedAdd(total, value)
		if err != nil {
			return nil, err
		}
	}
	return total, nil
}

func subtractWhole(inputs []string, state map[string]any) (any, error) {
	total, err := wholeInput(state, inputs[0])
	if err != nil {
		return nil, err
	}
	for _, input := range inputs[1:] {
		value, err := wholeInput(state, input)
		if err != nil {
			return nil, err
		}
		total, err = checkedSub(total, value)
		if err != nil {
			return nil, err
		}
	}
	return total, nil
}

func checkedAdd(a, b int64) (int64, error) {
	if b > 0 && a > math.MaxInt64-b || b < 0 && a < math.MinInt64-b {
		return 0, fmt.Errorf("%w: whole number overflow", ErrInvalidValue)
	}
	return a + b, nil
}

func checkedSub(a, b int64) (int64, error) {
	if b > 0 && a < math.MinInt64+b || b < 0 && a > math.MaxInt64+b {
		return 0, fmt.Errorf("%w: whole number overflow", ErrInvalidValue)
	}
	return a - b, nil
}

func evalMultiplyRate(comp Computation, target Field, state map[string]any, def Definition, day string, policy Policy, rules *[]RuleRow) (any, error) {
	if target.Type != FieldTypeMoney {
		return nil, fmt.Errorf("%w: multiply_rate requires money target", ErrInvalidDefinition)
	}
	if len(comp.Inputs) != 1 {
		return nil, fmt.Errorf("%w: multiply_rate needs one input", ErrInvalidDefinition)
	}
	amount, err := moneyInput(state, comp.Inputs[0])
	if err != nil {
		return nil, err
	}
	table, ok := def.RateTables[comp.RateTable]
	if !ok || comp.RateTable == "" {
		return nil, fmt.Errorf("%w: unknown rate table", ErrInvalidDefinition)
	}
	row, ok, err := lookupRate(table, day)
	if err != nil {
		return nil, err
	}
	if !ok {
		return nil, &RuleMissingError{Target: comp.Target, Table: comp.RateTable, Day: day}
	}
	*rules = append(*rules, RuleRow{
		Table: comp.RateTable, Kind: RuleRowKindRate, Target: comp.Target,
		From: row.From, Until: row.Until, Rate: row.Rate,
	})
	rate, err := domain.ParseDecimal(row.Rate, maxRateFractionDigits)
	if err != nil {
		return nil, fmt.Errorf("%w: invalid rate", ErrInvalidDefinition)
	}
	product, err := multiplyPercent(amount, rate, policy)
	if err != nil {
		return nil, fmt.Errorf("formula: multiply_rate %s: %w", comp.Target, err)
	}
	return product, nil
}

// multiplyPercent applies a percentage rate to money with one half-up
// rounding at the pack scale. The rate row is a percent, so 10 means 10
// percent.
func multiplyPercent(amount domain.Money, rate domain.Decimal, policy Policy) (domain.Money, error) {
	factor, ok := new(big.Rat).SetString(rate.String())
	if !ok {
		return domain.Money{}, fmt.Errorf("%w: invalid rate", ErrInvalidDefinition)
	}
	product := factor.Mul(factor, new(big.Rat).SetInt64(amount.MinorUnits()))
	product.Quo(product, big.NewRat(100, 1))
	remainder := new(big.Int)
	whole, _ := new(big.Int).QuoRem(product.Num(), product.Denom(), remainder)
	remainder.Abs(remainder).Lsh(remainder, 1)
	if remainder.Cmp(product.Denom()) >= 0 {
		whole.Add(whole, big.NewInt(int64(product.Sign())))
	}
	if !whole.IsInt64() {
		return domain.Money{}, fmt.Errorf("money out of range")
	}
	return domain.NewMoney(policy.Currency, policy.Scale, whole.Int64())
}

func evalBracket(comp Computation, target Field, state map[string]any, def Definition, day string, policy Policy, rules *[]RuleRow) (any, error) {
	if target.Type != FieldTypeMoney {
		return nil, fmt.Errorf("%w: bracket requires money target", ErrInvalidDefinition)
	}
	if len(comp.Inputs) != 1 {
		return nil, fmt.Errorf("%w: bracket needs one input", ErrInvalidDefinition)
	}
	amount, err := moneyInput(state, comp.Inputs[0])
	if err != nil {
		return nil, err
	}
	table, ok := def.BracketTables[comp.BracketTable]
	if !ok || comp.BracketTable == "" {
		return nil, fmt.Errorf("%w: unknown bracket table", ErrInvalidDefinition)
	}
	row, ok, err := lookupBracket(table, day)
	if err != nil {
		return nil, err
	}
	if !ok {
		return nil, &RuleMissingError{Target: comp.Target, Table: comp.BracketTable, Day: day}
	}
	bandsPin := make([]RuleBand, 0, len(row.Bands))
	for _, band := range row.Bands {
		bandsPin = append(bandsPin, RuleBand(band))
	}
	*rules = append(*rules, RuleRow{
		Table: comp.BracketTable, Kind: RuleRowKindBracket, Target: comp.Target,
		From: row.From, Until: row.Until, Bands: bandsPin,
	})
	parsed, err := parseBracketBands(row.Bands, policy)
	if err != nil {
		return nil, err
	}
	tax, err := bracketTax(amount, parsed, policy)
	if err != nil {
		return nil, fmt.Errorf("formula: bracket %s: %w", comp.Target, err)
	}
	return tax, nil
}

type parsedBand struct {
	upper    domain.Money
	hasUpper bool
	rate     domain.Decimal
}

func parseBracketBands(bands []BracketBand, policy Policy) ([]parsedBand, error) {
	if len(bands) == 0 {
		return nil, fmt.Errorf("%w: bracket table has no bands", ErrInvalidDefinition)
	}
	lower, err := domain.NewMoney(policy.Currency, policy.Scale, 0)
	if err != nil {
		return nil, fmt.Errorf("%w: %w", ErrInvalidDefinition, err)
	}
	parsed := make([]parsedBand, 0, len(bands))
	for i, band := range bands {
		next, nextLower, err := parseBracketBand(band, i == len(bands)-1, lower, policy)
		if err != nil {
			return nil, err
		}
		parsed = append(parsed, next)
		lower = nextLower
	}
	return parsed, nil
}

func parseBracketBand(band BracketBand, last bool, lower domain.Money, policy Policy) (parsedBand, domain.Money, error) {
	rate, err := domain.ParseDecimal(band.Rate, maxRateFractionDigits)
	if err != nil {
		return parsedBand{}, lower, fmt.Errorf("%w: invalid bracket rate", ErrInvalidDefinition)
	}
	if band.UpTo == "" {
		if !last {
			return parsedBand{}, lower, fmt.Errorf("%w: open bracket band must be last", ErrInvalidDefinition)
		}
		return parsedBand{rate: rate}, lower, nil
	}
	if last {
		return parsedBand{}, lower, fmt.Errorf("%w: last bracket band must be open-ended", ErrInvalidDefinition)
	}
	bound, err := moneyBound(band.UpTo, policy)
	if err != nil {
		return parsedBand{}, lower, fmt.Errorf("%w: invalid bracket bound", ErrInvalidDefinition)
	}
	order, err := bound.Compare(lower)
	if err != nil || order <= 0 {
		return parsedBand{}, lower, fmt.Errorf("%w: bracket bounds must increase", ErrInvalidDefinition)
	}
	return parsedBand{upper: bound, hasUpper: true, rate: rate}, bound, nil
}

func bracketTax(amount domain.Money, bands []parsedBand, policy Policy) (domain.Money, error) {
	zero, err := domain.NewMoney(policy.Currency, policy.Scale, 0)
	if err != nil {
		return domain.Money{}, fmt.Errorf("%w: %w", ErrInvalidDefinition, err)
	}
	order, err := amount.Compare(zero)
	if err != nil {
		return domain.Money{}, fmt.Errorf("%w: bracket input unit", ErrInvalidValue)
	}
	if order <= 0 {
		return zero, nil
	}
	lower := zero
	total := zero
	for _, band := range bands {
		slice, reached, err := bracketSlice(amount, lower, band)
		if err != nil {
			return domain.Money{}, err
		}
		total, err = addBracketSlice(total, slice, band.rate, policy)
		if err != nil {
			return domain.Money{}, err
		}
		if !band.hasUpper || reached {
			return total, nil
		}
		lower = band.upper
	}
	return total, nil
}

func bracketSlice(amount, lower domain.Money, band parsedBand) (domain.Money, bool, error) {
	upper, reached := amount, true
	if band.hasUpper {
		order, err := amount.Compare(band.upper)
		if err != nil {
			return domain.Money{}, false, fmt.Errorf("%w: bracket band unit", ErrInvalidValue)
		}
		if order > 0 {
			upper = band.upper
			reached = false
		}
	}
	slice, err := upper.Sub(lower)
	if err != nil {
		return domain.Money{}, false, fmt.Errorf("%w: bracket slice", ErrInvalidValue)
	}
	return slice, reached, nil
}

func addBracketSlice(total, slice domain.Money, rate domain.Decimal, policy Policy) (domain.Money, error) {
	if slice.MinorUnits() <= 0 {
		return total, nil
	}
	sliceTax, err := multiplyPercent(slice, rate, policy)
	if err != nil {
		return domain.Money{}, err
	}
	tax, err := total.Add(sliceTax)
	if err != nil {
		return domain.Money{}, fmt.Errorf("%w: bracket total", ErrInvalidValue)
	}
	return tax, nil
}

func lookupBracket(table BracketTable, day string) (BracketRow, bool, error) {
	if !validDay(day) {
		return BracketRow{}, false, fmt.Errorf("%w: invalid bracket day", ErrInvalidValue)
	}
	for _, row := range table.Rows {
		if !validDay(row.From) || row.Until != "" && (!validDay(row.Until) || row.Until <= row.From) {
			return BracketRow{}, false, fmt.Errorf("%w: invalid bracket row dates", ErrInvalidDefinition)
		}
		if day >= row.From && (row.Until == "" || day < row.Until) {
			return row, true, nil
		}
	}
	return BracketRow{}, false, nil
}

func lookupRate(table RateTable, day string) (RateRow, bool, error) {
	if !validDay(day) {
		return RateRow{}, false, fmt.Errorf("%w: invalid rate day", ErrInvalidValue)
	}
	for _, row := range table.Rows {
		if !validDay(row.From) || row.Until != "" && (!validDay(row.Until) || row.Until <= row.From) {
			return RateRow{}, false, fmt.Errorf("%w: invalid rate row dates", ErrInvalidDefinition)
		}
		if day >= row.From && (row.Until == "" || day < row.Until) {
			return row, true, nil
		}
	}
	return RateRow{}, false, nil
}

func validDay(day string) bool {
	if len(day) != len(dayLayout) {
		return false
	}
	_, err := time.Parse(dayLayout, day)
	return err == nil
}

func evalClamp(comp Computation, target Field, state map[string]any, policy Policy) (any, error) {
	if len(comp.Inputs) != 1 {
		return nil, fmt.Errorf("%w: clamp needs one input", ErrInvalidDefinition)
	}
	if comp.Min == "" && comp.Max == "" {
		return nil, fmt.Errorf("%w: clamp needs a bound", ErrInvalidDefinition)
	}
	if target.Type == FieldTypeMoney {
		return clampMoney(comp, state, policy)
	}
	if target.Type == FieldTypeWholeNumber {
		return clampWhole(comp, state)
	}
	return nil, fmt.Errorf("%w: clamp requires a numeric target", ErrInvalidDefinition)
}

func clampMoney(comp Computation, state map[string]any, policy Policy) (any, error) {
	value, err := moneyInput(state, comp.Inputs[0])
	if err != nil {
		return nil, err
	}
	if comp.Min != "" {
		bound, err := moneyBound(comp.Min, policy)
		if err != nil {
			return nil, err
		}
		value, err = clampMoneyAtLeast(value, bound)
		if err != nil {
			return nil, err
		}
	}
	if comp.Max != "" {
		bound, err := moneyBound(comp.Max, policy)
		if err != nil {
			return nil, err
		}
		value, err = clampMoneyAtMost(value, bound)
		if err != nil {
			return nil, err
		}
	}
	return value, nil
}

func moneyBound(raw string, policy Policy) (domain.Money, error) {
	_, minor, err := domain.ParseMoneyInput(raw, policy.Scale)
	if err != nil {
		return domain.Money{}, fmt.Errorf("%w: invalid clamp bound", ErrInvalidDefinition)
	}
	return domain.NewMoney(policy.Currency, policy.Scale, minor)
}

func clampMoneyAtLeast(value, bound domain.Money) (domain.Money, error) {
	order, err := value.Compare(bound)
	if err != nil {
		return domain.Money{}, fmt.Errorf("%w: clamp bound unit", ErrInvalidDefinition)
	}
	if order < 0 {
		return bound, nil
	}
	return value, nil
}

func clampMoneyAtMost(value, bound domain.Money) (domain.Money, error) {
	order, err := value.Compare(bound)
	if err != nil {
		return domain.Money{}, fmt.Errorf("%w: clamp bound unit", ErrInvalidDefinition)
	}
	if order > 0 {
		return bound, nil
	}
	return value, nil
}

func clampWhole(comp Computation, state map[string]any) (any, error) {
	value, err := wholeInput(state, comp.Inputs[0])
	if err != nil {
		return nil, err
	}
	if comp.Min != "" {
		bound, err := strconv.ParseInt(comp.Min, 10, 64)
		if err != nil {
			return nil, fmt.Errorf("%w: invalid clamp bound", ErrInvalidDefinition)
		}
		if value < bound {
			value = bound
		}
	}
	if comp.Max != "" {
		bound, err := strconv.ParseInt(comp.Max, 10, 64)
		if err != nil {
			return nil, fmt.Errorf("%w: invalid clamp bound", ErrInvalidDefinition)
		}
		if value > bound {
			value = bound
		}
	}
	return value, nil
}

func moneyInput(state map[string]any, name string) (domain.Money, error) {
	value, ok := state[name]
	if !ok {
		return domain.Money{}, fmt.Errorf("%w: missing value for %s", ErrInvalidValue, name)
	}
	money, ok := value.(domain.Money)
	if !ok {
		return domain.Money{}, fmt.Errorf("%w: %s is not money", ErrInvalidValue, name)
	}
	return money, nil
}

func wholeInput(state map[string]any, name string) (int64, error) {
	value, ok := state[name]
	if !ok {
		return 0, fmt.Errorf("%w: missing value for %s", ErrInvalidValue, name)
	}
	number, ok := value.(int64)
	if !ok {
		return 0, fmt.Errorf("%w: %s is not a whole number", ErrInvalidValue, name)
	}
	return number, nil
}
