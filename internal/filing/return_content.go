package filing

import (
	"bytes"
	"encoding/json"
	"math"
	"math/big"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/mtjikuzu/civiclevy/internal/api"
	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/domain"
)

// Fixed field reasons for the shape of return content.
const (
	reasonFieldRequired        = "required"
	reasonFieldUnknown         = "unknown_field"
	reasonFieldWrongType       = "wrong_type"
	reasonFieldOutOfRange      = "out_of_range"
	reasonFieldNotAChoice      = "not_a_choice"
	reasonFieldExcessPrecision = "excess_precision"
	reasonFieldCurrency        = "currency_mismatch"
)

const maxRateFractionDigits = 9

const pointerRevision = "/revision"

// ReturnValidationError carries every shape issue of one refused return
// command in field order.
type ReturnValidationError struct {
	Issues []api.FieldError
}

func (e *ReturnValidationError) Error() string { return "return validation failed" }

// saveDraftInput is one decoded PUT draft body before the definition is
// applied. Its issues are the top-level shape issues, reported before field
// issues once the caller and revision are checked.
type saveDraftInput struct {
	revision       int
	revisionIssue  *api.FieldError
	fields         map[string]json.RawMessage
	fieldsIssue    *api.FieldError
	schedules      map[string]json.RawMessage
	schedulesIssue *api.FieldError
	currency       string
	currencyIssue  *api.FieldError
	topIssues      []api.FieldError
}

func (in saveDraftInput) preFieldIssues() []api.FieldError {
	issues := make([]api.FieldError, 0, len(in.topIssues)+4)
	issues = append(issues, in.topIssues...)
	for _, issue := range []*api.FieldError{
		in.revisionIssue, in.fieldsIssue, in.currencyIssue, in.schedulesIssue,
	} {
		if issue != nil {
			issues = append(issues, *issue)
		}
	}
	return issues
}

func parseSaveDraftInput(raw map[string]json.RawMessage, packCurrency string) saveDraftInput {
	in := saveDraftInput{}
	for _, key := range sortedJSONKeys(raw) {
		if key != "revision" && key != "fields" && key != "currency" && key != "schedules" {
			in.topIssues = append(in.topIssues, api.FieldError{
				Pointer: "/" + escapePointerToken(key),
				Reason:  reasonFieldUnknown,
				Detail:  "field is not part of a draft request",
			})
		}
	}
	parseDraftRevision(raw, &in)
	parseDraftFields(raw, &in)
	parseDraftCurrency(raw, packCurrency, &in)
	parseDraftSchedules(raw, &in)
	return in
}

func parseDraftRevision(raw map[string]json.RawMessage, in *saveDraftInput) {
	value, ok := raw["revision"]
	if !ok || isJSONNull(value) {
		in.revisionIssue = newFieldIssue(pointerRevision, reasonFieldRequired, "revision is required")
		return
	}
	revision, issue := parseJSONRevision(value)
	if issue != nil {
		in.revisionIssue = issue
		return
	}
	in.revision = revision
}

func parseJSONRevision(raw json.RawMessage) (int, *api.FieldError) {
	text := strings.TrimSpace(string(raw))
	if !validIntegerToken(text) {
		return 0, newFieldIssue(pointerRevision, reasonFieldWrongType, "revision must be an integer")
	}
	revision, err := strconv.ParseInt(text, 10, 32)
	if err != nil || revision < 1 {
		return 0, newFieldIssue(pointerRevision, reasonFieldOutOfRange, "revision must be a positive integer")
	}
	return int(revision), nil
}

func parseDraftFields(raw map[string]json.RawMessage, in *saveDraftInput) {
	value, ok := raw["fields"]
	if !ok || isJSONNull(value) {
		in.fieldsIssue = newFieldIssue("/fields", reasonFieldRequired, "fields is required")
		return
	}
	fields := map[string]json.RawMessage{}
	if err := json.Unmarshal(value, &fields); err != nil {
		in.fieldsIssue = newFieldIssue("/fields", reasonFieldWrongType, "fields must be an object")
		return
	}
	if fields == nil {
		fields = map[string]json.RawMessage{}
	}
	in.fields = fields
}

func parseDraftSchedules(raw map[string]json.RawMessage, in *saveDraftInput) {
	value, ok := raw["schedules"]
	if !ok {
		return
	}
	if isJSONNull(value) {
		in.schedulesIssue = newFieldIssue("/schedules", reasonFieldWrongType,
			"schedules must be an object")
		return
	}
	schedules := map[string]json.RawMessage{}
	if err := json.Unmarshal(value, &schedules); err != nil {
		in.schedulesIssue = newFieldIssue("/schedules", reasonFieldWrongType,
			"schedules must be an object")
		return
	}
	in.schedules = schedules
}

func parseDraftCurrency(raw map[string]json.RawMessage, packCurrency string, in *saveDraftInput) {
	value, ok := raw["currency"]
	if !ok {
		return
	}
	var currency string
	if isJSONNull(value) || json.Unmarshal(value, &currency) != nil {
		in.currencyIssue = newFieldIssue("/currency", reasonFieldWrongType, "currency must be a string")
		return
	}
	in.currency = currency
	if packCurrency != "" && currency != packCurrency {
		in.currencyIssue = newFieldIssue("/currency", reasonFieldCurrency,
			"currency does not match the pack currency")
	}
}

// NormalizeImportedFields checks return content with the same shape rules as a
// draft import: every present field is validated against the pinned form
// definition and normalized into wire form. Unknown fields, wrong JSON types,
// out-of-range values, unknown choices and excess decimal precision are
// reported together, never only the first. Missing fields stay allowed because
// an import may be an incomplete return.
func NormalizeImportedFields(def countrypack.ReturnDefinition, pack *countrypack.Pack,
	fields map[string]json.RawMessage,
) (map[string]json.RawMessage, []api.FieldError) {
	return validateReturnFields(def, pack, fields)
}

// validateReturnFields checks every present field against the pinned form
// definition. Unknown fields, wrong JSON types, out-of-range values, unknown
// choices and excess decimal precision are reported together, never only the
// first. Missing fields stay allowed because a draft may be incomplete.
func validateReturnFields(def countrypack.ReturnDefinition, pack *countrypack.Pack,
	fields map[string]json.RawMessage,
) (map[string]json.RawMessage, []api.FieldError) {
	normalized := make(map[string]json.RawMessage, len(fields))
	known := make(map[string]bool, len(def.Fields))
	issues := make([]api.FieldError, 0)
	for _, field := range def.Fields {
		known[field.ID] = true
		raw, present := fields[field.ID]
		if !present {
			continue
		}
		value, issue := validateReturnField(field, pack, raw)
		if issue != nil {
			issues = append(issues, *issue)
			continue
		}
		encoded, err := json.Marshal(value)
		if err != nil {
			issues = append(issues, *newFieldIssue(fieldPointer(field.ID),
				reasonFieldWrongType, "field value cannot be encoded"))
			continue
		}
		normalized[field.ID] = encoded
	}
	for _, id := range sortedJSONKeys(fields) {
		if known[id] {
			continue
		}
		issues = append(issues, *newFieldIssue(fieldPointer(id), reasonFieldUnknown,
			"field is not defined by the return definition"))
	}
	return normalized, issues
}

func validateReturnField(field countrypack.ReturnField, pack *countrypack.Pack,
	raw json.RawMessage,
) (any, *api.FieldError) {
	if isJSONNull(raw) {
		return nil, newFieldIssue(fieldPointer(field.ID), reasonFieldRequired,
			"field value must not be null")
	}
	value, reason, detail := decodeReturnField(field, pack, raw)
	if reason != "" {
		return nil, newFieldIssue(fieldPointer(field.ID), reason, detail)
	}
	return value, nil
}

func decodeReturnField(field countrypack.ReturnField, pack *countrypack.Pack,
	raw json.RawMessage,
) (any, string, string) {
	switch field.Type {
	case countrypack.FieldTypeMoney:
		return decodeMoneyField(raw, pack)
	case countrypack.FieldTypeWholeNumber:
		return decodeWholeNumberField(raw)
	case countrypack.FieldTypeRate:
		return decodeRateField(raw)
	case countrypack.FieldTypeDate:
		return decodeDateField(raw)
	case countrypack.FieldTypeText:
		value, ok := decodeString(raw)
		if !ok {
			return nil, reasonFieldWrongType, "field must be a string"
		}
		return value, "", ""
	case countrypack.FieldTypeChoice:
		return decodeChoiceField(field, raw)
	case countrypack.FieldTypeBoolean:
		var value bool
		if isJSONNull(raw) || json.Unmarshal(raw, &value) != nil {
			return nil, reasonFieldWrongType, "field must be a boolean"
		}
		return value, "", ""
	default:
		return nil, reasonFieldWrongType, "field type is not supported"
	}
}

func decodeMoneyField(raw json.RawMessage, pack *countrypack.Pack) (any, string, string) {
	value, ok := decodeString(raw)
	if !ok {
		return nil, reasonFieldWrongType, "money must be a decimal string"
	}
	if pack == nil {
		return nil, reasonFieldWrongType, "money scale is unavailable"
	}
	reason, detail := checkDecimalToken(value, pack.FractionalDigits, true)
	if reason != "" {
		return nil, reason, detail
	}
	return value, "", ""
}

func decodeWholeNumberField(raw json.RawMessage) (any, string, string) {
	text := strings.TrimSpace(string(raw))
	if !validIntegerToken(text) {
		return nil, reasonFieldWrongType, "field must be a whole number"
	}
	value, err := strconv.ParseInt(text, 10, 64)
	if err != nil {
		return nil, reasonFieldOutOfRange, "whole number is out of range"
	}
	return value, "", ""
}

func decodeRateField(raw json.RawMessage) (any, string, string) {
	value, ok := decodeString(raw)
	if !ok {
		return nil, reasonFieldWrongType, "rate must be a decimal string"
	}
	reason, detail := checkDecimalToken(value, maxRateFractionDigits, false)
	if reason != "" {
		return nil, reason, detail
	}
	return value, "", ""
}

func decodeDateField(raw json.RawMessage) (any, string, string) {
	value, ok := decodeString(raw)
	if !ok {
		return nil, reasonFieldWrongType, "date must be a string"
	}
	parsed, err := time.Parse(time.DateOnly, value)
	if err != nil || len(value) != len(time.DateOnly) || parsed.Format(time.DateOnly) != value {
		return nil, reasonFieldOutOfRange, "date must be a valid YYYY-MM-DD day"
	}
	return value, "", ""
}

func decodeChoiceField(field countrypack.ReturnField, raw json.RawMessage) (any, string, string) {
	value, ok := decodeString(raw)
	if !ok {
		return nil, reasonFieldWrongType, "choice must be a string"
	}
	if !slices.Contains(field.Choices, value) {
		return nil, reasonFieldNotAChoice, "value is not one of the declared choices"
	}
	return value, "", ""
}

func checkDecimalToken(value string, scale int, allowNegative bool) (string, string) {
	digits := value
	if allowNegative && strings.HasPrefix(digits, "-") {
		digits = strings.TrimPrefix(digits, "-")
	}
	intPart, fracPart, hasFraction := strings.Cut(digits, ".")
	if !decimalPartsValid(intPart, fracPart, hasFraction) {
		return reasonFieldWrongType, "field must be a plain decimal string"
	}
	if hasFraction && len(fracPart) > scale {
		return reasonFieldExcessPrecision, "decimal has more fractional digits than the pack scale"
	}
	if len(intPart) > domain.MaxDecimalWholeDigits ||
		scaledDecimalOutOfRange(intPart, fracPart, scale) {
		return reasonFieldOutOfRange, "decimal amount is out of range"
	}
	return "", ""
}

func decimalPartsValid(intPart, fracPart string, hasFraction bool) bool {
	if intPart == "" || !allDigits(intPart) {
		return false
	}
	if !hasFraction {
		return true
	}
	return fracPart != "" && allDigits(fracPart)
}

func scaledDecimalOutOfRange(intPart, fracPart string, scale int) bool {
	digits := intPart + fracPart + strings.Repeat("0", scale-len(fracPart))
	magnitude, ok := new(big.Int).SetString(digits, 10)
	if !ok {
		return true
	}
	return magnitude.Cmp(big.NewInt(math.MaxInt64)) > 0
}

func allDigits(s string) bool {
	for _, r := range s {
		if r < '0' || r > '9' {
			return false
		}
	}
	return true
}

func validIntegerToken(text string) bool {
	digits := strings.TrimPrefix(text, "-")
	return digits != "" && allDigits(digits)
}

func decodeString(raw json.RawMessage) (string, bool) {
	if isJSONNull(raw) {
		return "", false
	}
	var value string
	if err := json.Unmarshal(raw, &value); err != nil {
		return "", false
	}
	return value, true
}

func isJSONNull(raw json.RawMessage) bool {
	return bytes.Equal(bytes.TrimSpace(raw), []byte("null"))
}

func newFieldIssue(pointer, reason, detail string) *api.FieldError {
	return &api.FieldError{Pointer: pointer, Reason: reason, Detail: detail}
}

func fieldPointer(id string) string {
	return "/fields/" + escapePointerToken(id)
}

func escapePointerToken(token string) string {
	return strings.ReplaceAll(strings.ReplaceAll(token, "~", "~0"), "/", "~1")
}

func sortedJSONKeys(raw map[string]json.RawMessage) []string {
	keys := make([]string, 0, len(raw))
	for key := range raw {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	return keys
}

// ValidateImportedSchedules checks that each supplied schedule can be
// addressed by row and column, using the same shape rules as a draft.
func ValidateImportedSchedules(def countrypack.ReturnDefinition, pack *countrypack.Pack,
	raw map[string]json.RawMessage,
) []api.FieldError {
	_, issues := validateDraftSchedules(def, pack, raw)
	return issues
}

// NormalizeImportedValue checks a replacement for one box or schedule cell
// against the return definition. The pointer comes from the stored difference.
func NormalizeImportedValue(def countrypack.ReturnDefinition, pack *countrypack.Pack,
	pointer string, raw json.RawMessage,
) (json.RawMessage, *api.FieldError) {
	for _, field := range def.Fields {
		if fieldPointer(field.ID) == pointer {
			return normalizeCell(field, pack, raw, pointer)
		}
	}
	for _, schedule := range def.Schedules {
		suffix, ok := strings.CutPrefix(pointer, schedulePointer(schedule.Code)+scheduleRowsPointerPart)
		if !ok {
			continue
		}
		_, id, _ := strings.Cut(suffix, "/")
		for _, column := range schedule.Columns {
			if escapePointerToken(column.ID) == id {
				return normalizeCell(columnField(column), pack, raw, pointer)
			}
		}
	}
	return nil, newFieldIssue(pointer, reasonFieldUnknown, "field is not defined by the return definition")
}
