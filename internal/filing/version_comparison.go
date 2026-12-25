package filing

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sort"

	"github.com/mtjikuzu/civiclevy/internal/auth"
	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/domain"
)

const (
	comparisonWithPointer         = "/with"
	reasonComparisonInvalidFormat = "invalid_format"
)

// ReturnComparison is the field-by-field difference between two return
// versions. The version in the path is the revised side and with is the
// original side; every difference and tax_due_change is revised minus original.
type ReturnComparison struct {
	Return       string         `json:"return"`
	Version      int            `json:"version"`
	With         int            `json:"with"`
	Currency     string         `json:"currency"`
	Changes      []ReturnChange `json:"changes"`
	TaxDueChange string         `json:"tax_due_change,omitempty"`
}

// ReturnChange is one changed box or schedule cell. Original and Revised carry
// the wire values each version filed, or null when the box or cell is absent
// there. Difference is the signed decimal change for a money value.
type ReturnChange struct {
	Pointer    string          `json:"pointer"`
	Original   json.RawMessage `json:"original"`
	Revised    json.RawMessage `json:"revised"`
	Difference string          `json:"difference,omitempty"`
}

// CompareVersions returns the differences between two versions of a return.
// The path version is compared against the with version.
func (s *ReturnService) CompareVersions(ctx context.Context, actor auth.Principal,
	ref string, version, with int,
) (ReturnComparison, error) {
	if err := s.requireAvailable(); err != nil {
		return ReturnComparison{}, err
	}
	record, err := loadReturnAccessRecord(ctx, s.store, ref)
	if err != nil {
		return ReturnComparison{}, err
	}
	if err := s.access(s.store).authorizeReturnRead(ctx, actor, record); err != nil {
		return ReturnComparison{}, err
	}
	if record.viewState == ViewBootstrapping {
		return ReturnComparison{}, registrationViewNotReady()
	}
	from, err := loadReturnVersion(ctx, s.store, s.pack, ref, with, false)
	if err != nil {
		return ReturnComparison{}, err
	}
	to, err := loadReturnVersion(ctx, s.store, s.pack, ref, version, false)
	if err != nil {
		return ReturnComparison{}, err
	}
	fromDef, err := comparisonDefinition(s.pack, from)
	if err != nil {
		return ReturnComparison{}, err
	}
	toDef, err := comparisonDefinition(s.pack, to)
	if err != nil {
		return ReturnComparison{}, err
	}
	changes, taxDueChange, err := CompareReturnContent(s.pack, from.Content, to.Content,
		fromDef, toDef)
	if err != nil {
		return ReturnComparison{}, fmt.Errorf("compare versions %s/v%d with v%d: %w",
			ref, version, with, err)
	}
	return ReturnComparison{
		Return:       ref,
		Version:      version,
		With:         with,
		Currency:     s.pack.Currency,
		Changes:      changes,
		TaxDueChange: taxDueChange,
	}, nil
}

func comparisonDefinition(pack *countrypack.Pack,
	view ReturnVersionView,
) (countrypack.ReturnDefinition, error) {
	definition, found := returnDefinitionVersion(pack, view.DefinitionCode,
		view.DefinitionVersion)
	if !found {
		return countrypack.ReturnDefinition{}, fmt.Errorf(
			"return version %s/v%d pins missing definition %s version %d",
			view.Return, view.Version, view.DefinitionCode, view.DefinitionVersion)
	}
	return definition, nil
}

// CompareReturnContent diffs two wire-form return contents field by field and
// schedule cell by schedule cell. Unchanged values are omitted, changes are
// ordered by field then schedule, and tax_due_change is the signed change in
// each form's tax due box. Both definitions may name different form versions.
func CompareReturnContent(pack *countrypack.Pack, from, to ReturnVersionContent,
	fromDef, toDef countrypack.ReturnDefinition,
) ([]ReturnChange, string, error) {
	changes := make([]ReturnChange, 0)
	fieldChanges, err := compareReturnFields(pack, from.Fields, to.Fields, fromDef, toDef)
	if err != nil {
		return nil, "", err
	}
	changes = append(changes, fieldChanges...)
	scheduleChanges, err := compareReturnSchedules(pack, from.Schedules, to.Schedules,
		fromDef, toDef)
	if err != nil {
		return nil, "", err
	}
	changes = append(changes, scheduleChanges...)
	taxDueChange, err := compareTaxDue(pack, from.Fields, to.Fields, fromDef, toDef)
	if err != nil {
		return nil, "", err
	}
	return changes, taxDueChange, nil
}

func compareReturnFields(pack *countrypack.Pack,
	from, to map[string]json.RawMessage,
	fromDef, toDef countrypack.ReturnDefinition,
) ([]ReturnChange, error) {
	fromTypes := returnFieldTypes(fromDef)
	toTypes := returnFieldTypes(toDef)
	changes := make([]ReturnChange, 0)
	for _, id := range unionKeys(from, to) {
		original, hasOriginal := from[id]
		revised, hasRevised := to[id]
		if hasOriginal && hasRevised && sameWireValue(original, revised) {
			continue
		}
		change := ReturnChange{
			Pointer:  fieldPointer(id),
			Original: wireOrNull(original, hasOriginal),
			Revised:  wireOrNull(revised, hasRevised),
		}
		if hasOriginal && hasRevised &&
			fromTypes[id] == countrypack.FieldTypeMoney &&
			toTypes[id] == countrypack.FieldTypeMoney {
			difference, err := moneyDifference(pack, original, revised)
			if err != nil {
				return nil, fmt.Errorf("compare field %s: %w", id, err)
			}
			change.Difference = difference
		}
		changes = append(changes, change)
	}
	return changes, nil
}

func compareReturnSchedules(pack *countrypack.Pack,
	from, to map[string][]map[string]json.RawMessage,
	fromDef, toDef countrypack.ReturnDefinition,
) ([]ReturnChange, error) {
	changes := make([]ReturnChange, 0, len(from)+len(to))
	for _, code := range unionKeys(from, to) {
		codeChanges, err := compareScheduleCode(pack, code, from[code], to[code],
			fromDef, toDef)
		if err != nil {
			return nil, err
		}
		changes = append(changes, codeChanges...)
	}
	return changes, nil
}

func compareScheduleCode(pack *countrypack.Pack, code string,
	fromRows, toRows []map[string]json.RawMessage,
	fromDef, toDef countrypack.ReturnDefinition,
) ([]ReturnChange, error) {
	changes := make([]ReturnChange, 0)
	moneyColumns := scheduleMoneyColumns(fromDef, toDef, code)
	for rowNo := 1; rowNo <= max(len(fromRows), len(toRows)); rowNo++ {
		fromRow := scheduleRowAt(fromRows, rowNo)
		toRow := scheduleRowAt(toRows, rowNo)
		for _, column := range unionKeys(fromRow, toRow) {
			original, hasOriginal := fromRow[column]
			revised, hasRevised := toRow[column]
			if hasOriginal && hasRevised && sameWireValue(original, revised) {
				continue
			}
			change := ReturnChange{
				Pointer:  scheduleRowPointer(code, rowNo, column),
				Original: wireOrNull(original, hasOriginal),
				Revised:  wireOrNull(revised, hasRevised),
			}
			if hasOriginal && hasRevised && moneyColumns[column] {
				difference, err := moneyDifference(pack, original, revised)
				if err != nil {
					return nil, fmt.Errorf("compare schedule %s row %d column %s: %w",
						code, rowNo, column, err)
				}
				change.Difference = difference
			}
			changes = append(changes, change)
		}
	}
	return changes, nil
}

func compareTaxDue(pack *countrypack.Pack,
	from, to map[string]json.RawMessage,
	fromDef, toDef countrypack.ReturnDefinition,
) (string, error) {
	original, hasOriginal := from[fromDef.TaxDueField]
	revised, hasRevised := to[toDef.TaxDueField]
	if !hasOriginal || !hasRevised {
		return "", nil
	}
	difference, err := moneyDifference(pack, original, revised)
	if err != nil {
		return "", fmt.Errorf("compare tax due field: %w", err)
	}
	return difference, nil
}

func moneyDifference(pack *countrypack.Pack, original, revised json.RawMessage) (string, error) {
	from, err := wireMoney(pack, original)
	if err != nil {
		return "", err
	}
	to, err := wireMoney(pack, revised)
	if err != nil {
		return "", err
	}
	difference, err := to.Sub(from)
	if err != nil {
		return "", err
	}
	return difference.String(), nil
}

func wireMoney(pack *countrypack.Pack, raw json.RawMessage) (domain.Money, error) {
	var text string
	if err := json.Unmarshal(raw, &text); err != nil {
		return domain.Money{}, errors.New("money value is not a decimal string")
	}
	return parseDraftMoney(text, pack)
}

func returnFieldTypes(def countrypack.ReturnDefinition) map[string]string {
	types := make(map[string]string, len(def.Fields))
	for _, field := range def.Fields {
		types[field.ID] = field.Type
	}
	return types
}

func scheduleMoneyColumns(fromDef, toDef countrypack.ReturnDefinition,
	code string,
) map[string]bool {
	fromColumns := scheduleColumnTypes(fromDef, code)
	toColumns := scheduleColumnTypes(toDef, code)
	money := make(map[string]bool)
	for id, fieldType := range fromColumns {
		if fieldType == countrypack.FieldTypeMoney &&
			toColumns[id] == countrypack.FieldTypeMoney {
			money[id] = true
		}
	}
	return money
}

func scheduleColumnTypes(def countrypack.ReturnDefinition, code string) map[string]string {
	schedule, found := findSchedule(def, code)
	if !found {
		return nil
	}
	types := make(map[string]string, len(schedule.Columns))
	for _, column := range schedule.Columns {
		types[column.ID] = column.Type
	}
	return types
}

func scheduleRowAt(rows []map[string]json.RawMessage, rowNo int) map[string]json.RawMessage {
	if rowNo >= 1 && rowNo <= len(rows) {
		return rows[rowNo-1]
	}
	return nil
}

func unionKeys[V any](left, right map[string]V) []string {
	keys := make([]string, 0, len(left)+len(right))
	seen := make(map[string]bool, len(left)+len(right))
	for key := range left {
		seen[key] = true
		keys = append(keys, key)
	}
	for key := range right {
		if !seen[key] {
			keys = append(keys, key)
		}
	}
	sort.Strings(keys)
	return keys
}

func sameWireValue(left, right json.RawMessage) bool {
	return bytes.Equal(bytes.TrimSpace(left), bytes.TrimSpace(right))
}

func wireOrNull(raw json.RawMessage, present bool) json.RawMessage {
	if !present {
		return nil
	}
	return raw
}
