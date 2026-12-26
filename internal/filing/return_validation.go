package filing

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/api"
	"github.com/mtjikuzu/civiclevy/internal/auth"
	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/domain"
	"github.com/mtjikuzu/civiclevy/internal/filing/formula"
)

// ReturnValidationPath checks a saved draft without filing it.
const ReturnValidationPath = "/api/v1/returns/{return}/validation"

const requiredFieldDetail = "required field is missing"

// ReturnValidationWarning is one typed warning with the code the client sends
// back in acknowledged_warnings.
type ReturnValidationWarning struct {
	Code    string `json:"code"`
	Pointer string `json:"pointer"`
}

// ReturnValidation is the complete answer of one draft validation: every
// blocking issue, every warning and the computed values as wire strings.
type ReturnValidation struct {
	Issues   []api.FieldError          `json:"issues"`
	Warnings []ReturnValidationWarning `json:"warnings"`
	Computed map[string]any            `json:"computed"`
}

// ValidateDraft is the check endpoint and the first half of submission. It
// reads the saved draft and its pinned definition, runs the shared validation
// function and writes nothing.
func (s *ReturnService) ValidateDraft(ctx context.Context, actor auth.Principal,
	ref string,
) (ReturnValidation, error) {
	if err := s.requireAvailable(); err != nil {
		return ReturnValidation{}, err
	}
	record, err := loadReturnRead(ctx, s.store, ref)
	if err != nil {
		return ReturnValidation{}, err
	}
	if err := s.access(s.store).authorizeReturnRead(ctx, actor, record); err != nil {
		return ReturnValidation{}, err
	}
	if record.viewState == ViewBootstrapping {
		return ReturnValidation{}, registrationViewNotReady()
	}
	definition, err := pinnedReturnDefinition(s.pack, record)
	if err != nil {
		return ReturnValidation{}, err
	}
	content, err := decodeReturnDraftContent(record.draft.Content)
	if err != nil {
		return ReturnValidation{}, err
	}
	day, err := obligationPeriodStart(ctx, s.store, record.taxReturn.Obligation)
	if err != nil {
		return ReturnValidation{}, err
	}
	return validateDraftContentForPeriod(definition, s.pack, day, content)
}

func obligationPeriodStart(ctx context.Context, q ViewQueryer, ref string) (string, error) {
	if q == nil {
		return "", errors.New("filing obligation query unavailable")
	}
	var day string
	err := q.QueryRow(ctx, `SELECT period_start FROM obligation WHERE reference = $1`, ref).Scan(&day)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", domain.ErrNotFound
	}
	if err != nil {
		return "", fmt.Errorf("load period start of obligation %s: %w", ref, err)
	}
	return day, nil
}

// validateDraftForPeriod is the single validation path shared by the check
// endpoint and submission, so both answers cannot differ. Missing optional
// numeric fields read as zero. A computation blocked by a missing input is
// skipped and its dependent rule does not report a false failure.
func validateDraftForPeriod(definition countrypack.ReturnDefinition, pack *countrypack.Pack,
	day string, fields map[string]json.RawMessage,
) (ReturnValidation, error) {
	return validateDraftContentForPeriod(definition, pack, day,
		ReturnDraftContent{Fields: fields})
}

func validateDraftContentForPeriod(definition countrypack.ReturnDefinition,
	pack *countrypack.Pack, day string, content ReturnDraftContent,
) (ReturnValidation, error) {
	inputs, issues, err := draftInputs(definition, pack, content.Fields)
	if err != nil {
		return ReturnValidation{}, err
	}
	computed, err := formula.EvaluateAvailable(FormulaDefinition(definition), inputs, day, formulaPolicy(pack))
	if err != nil {
		return ReturnValidation{}, formulaError(err)
	}
	return validateAvailableContent(definition, pack, content, inputs, computed, issues)
}

func validateAvailableContent(definition countrypack.ReturnDefinition, pack *countrypack.Pack,
	content ReturnDraftContent, inputs, computed map[string]any, issues []api.FieldError,
) (ReturnValidation, error) {
	scheduleIssues, schedules, err := scheduleValidation(definition, pack, content.Schedules)
	if err != nil {
		return ReturnValidation{}, err
	}
	issues = append(issues, scheduleIssues...)
	policy := formulaPolicy(pack)
	formulaDef := FormulaDefinition(definition)
	ruleIssues, err := formula.ValidateAvailable(formulaDef, inputs, computed, schedules, policy)
	if err != nil {
		return ReturnValidation{}, formulaError(err)
	}
	warnings := make([]ReturnValidationWarning, 0)
	for _, issue := range ruleIssues {
		switch issue.Tier {
		case formula.TierBlocking:
			issues = append(issues, api.FieldError{
				Pointer: issue.Pointer, Reason: issue.Reason, Detail: issue.Detail,
			})
		case formula.TierWarning:
			warnings = append(warnings, ReturnValidationWarning{
				Code: issue.Code(), Pointer: issue.Pointer,
			})
		}
	}
	computedView, err := computedValuesForWire(definition, computed)
	if err != nil {
		return ReturnValidation{}, err
	}
	return ReturnValidation{Issues: issues, Warnings: warnings, Computed: computedView}, nil
}

func formulaPolicy(pack *countrypack.Pack) formula.Policy {
	policy := formula.Policy{}
	if pack == nil {
		return policy
	}
	policy.Currency, policy.Scale, policy.Rounding = pack.Currency, pack.FractionalDigits, pack.Rounding
	policy.TINValid = pack.TINRule().ValidTIN
	return policy
}

func formulaError(err error) error {
	var missing *formula.RuleMissingError
	if errors.As(err, &missing) {
		info := missing.Conflict()
		return domain.NewConflict(info.Reason, info.Pointer, info.Detail)
	}
	return err
}

func draftInputs(definition countrypack.ReturnDefinition, pack *countrypack.Pack,
	fields map[string]json.RawMessage,
) (map[string]any, []api.FieldError, error) {
	issues := make([]api.FieldError, 0)
	inputs := make(map[string]any, len(definition.Fields))
	for _, field := range definition.Fields {
		raw, present := fields[field.ID]
		issue, value, err := draftFieldInput(field, pack, raw, present)
		if err != nil {
			return nil, nil, err
		}
		if issue != nil {
			issues = append(issues, *issue)
			continue
		}
		if value != nil {
			inputs[field.ID] = value
		}
	}
	return inputs, issues, nil
}

func draftFieldInput(field countrypack.ReturnField, pack *countrypack.Pack,
	raw json.RawMessage, present bool,
) (*api.FieldError, any, error) {
	if !present {
		return missingDraftField(field, pack)
	}
	value, issue, err := savedDraftField(field, pack, raw)
	if err != nil || issue != nil {
		return issue, nil, err
	}
	return nil, value, nil
}

func missingDraftField(field countrypack.ReturnField, pack *countrypack.Pack) (*api.FieldError, any, error) {
	if field.Required {
		return newFieldIssue(fieldPointer(field.ID), reasonFieldRequired, requiredFieldDetail), nil, nil
	}
	switch field.Type {
	case countrypack.FieldTypeMoney:
		zero, err := domain.NewMoney(pack.Currency, pack.FractionalDigits, 0)
		if err != nil {
			return nil, nil, fmt.Errorf("formula policy for %s: %w", field.ID, err)
		}
		return nil, zero, nil
	case countrypack.FieldTypeWholeNumber:
		return nil, int64(0), nil
	default:
		return nil, nil, nil
	}
}

func savedDraftField(field countrypack.ReturnField, pack *countrypack.Pack,
	raw json.RawMessage,
) (any, *api.FieldError, error) {
	value, reason, detail := decodeReturnField(field, pack, raw)
	if reason != "" {
		return nil, newFieldIssue(fieldPointer(field.ID), reason, detail), nil
	}
	typed, err := formulaFieldValue(field, value, pack)
	if err != nil {
		return nil, nil, fmt.Errorf("convert saved field %s: %w", field.ID, err)
	}
	return typed, nil, nil
}

func formulaFieldValue(field countrypack.ReturnField, value any, pack *countrypack.Pack) (any, error) {
	switch field.Type {
	case countrypack.FieldTypeMoney:
		text, ok := value.(string)
		if !ok {
			return nil, fmt.Errorf("money value has type %T", value)
		}
		return parseDraftMoney(text, pack)
	case countrypack.FieldTypeRate:
		text, ok := value.(string)
		if !ok {
			return nil, fmt.Errorf("rate value has type %T", value)
		}
		return domain.ParseDecimal(text, maxRateFractionDigits)
	default:
		return value, nil
	}
}

func parseDraftMoney(text string, pack *countrypack.Pack) (domain.Money, error) {
	negative := strings.HasPrefix(text, "-")
	positive := strings.TrimPrefix(text, "-")
	_, minor, err := domain.ParseMoneyInput(positive, pack.FractionalDigits)
	if err != nil {
		return domain.Money{}, err
	}
	if negative {
		minor = -minor
	}
	return domain.NewMoney(pack.Currency, pack.FractionalDigits, minor)
}

func computedValuesForWire(definition countrypack.ReturnDefinition,
	computed map[string]any,
) (map[string]any, error) {
	types := make(map[string]string, len(definition.Fields))
	for _, field := range definition.Fields {
		types[field.ID] = field.Type
	}
	out := make(map[string]any, len(computed))
	for id, value := range computed {
		wire, err := computedValueForWire(id, types[id], value)
		if err != nil {
			return nil, err
		}
		out[id] = wire
	}
	return out, nil
}

func computedValueForWire(id, fieldType string, value any) (any, error) {
	switch fieldType {
	case countrypack.FieldTypeMoney:
		money, ok := value.(domain.Money)
		if !ok {
			return nil, fmt.Errorf("computed %s is not money", id)
		}
		return money.String(), nil
	case countrypack.FieldTypeRate:
		rate, ok := value.(domain.Decimal)
		if !ok {
			return nil, fmt.Errorf("computed %s is not a rate", id)
		}
		return rate.String(), nil
	case countrypack.FieldTypeWholeNumber:
		whole, ok := value.(int64)
		if !ok {
			return nil, fmt.Errorf("computed %s is not a whole number", id)
		}
		return whole, nil
	case countrypack.FieldTypeBoolean:
		flag, ok := value.(bool)
		if !ok {
			return nil, fmt.Errorf("computed %s is not a boolean", id)
		}
		return flag, nil
	default:
		return value, nil
	}
}
