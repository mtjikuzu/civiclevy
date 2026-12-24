package filing

import (
	"encoding/json"
	"testing"

	"github.com/mtjikuzu/civiclevy/internal/api"
	"github.com/mtjikuzu/civiclevy/internal/countrypack"
)

func f1iTestPack() *countrypack.Pack {
	return &countrypack.Pack{Currency: "example", FractionalDigits: 2, Rounding: "half_up"}
}

func f1iTestDefinition() countrypack.ReturnDefinition {
	return countrypack.ReturnDefinition{
		ReturnType: "all_types",
		Version:    1,
		Fields: []countrypack.ReturnField{
			{ID: "amount", Type: countrypack.FieldTypeMoney},
			{ID: "count", Type: countrypack.FieldTypeWholeNumber},
			{ID: "percent", Type: countrypack.FieldTypeRate},
			{ID: "day", Type: countrypack.FieldTypeDate},
			{ID: "note", Type: countrypack.FieldTypeText},
			{ID: "status", Type: countrypack.FieldTypeChoice, Choices: []string{"open", "closed"}},
			{ID: "flag", Type: countrypack.FieldTypeBoolean},
		},
	}
}

func f1iRaw(value string) json.RawMessage { return json.RawMessage(value) }

func TestF1iValidateReturnFieldsAcceptsEveryFieldType(t *testing.T) {
	t.Parallel()
	fields := map[string]json.RawMessage{
		"amount":  f1iRaw(`"-10.50"`),
		"count":   f1iRaw(`42`),
		"percent": f1iRaw(`"7.125"`),
		"day":     f1iRaw(`"2027-01-20"`),
		"note":    f1iRaw(`"note"`),
		"status":  f1iRaw(`"open"`),
		"flag":    f1iRaw(`true`),
	}
	normalized, issues := validateReturnFields(f1iTestDefinition(), f1iTestPack(), fields)
	if len(issues) != 0 {
		t.Fatalf("issues = %+v, want none", issues)
	}
	if len(normalized) != len(fields) {
		t.Fatalf("normalized fields = %d, want %d", len(normalized), len(fields))
	}
	for id, raw := range fields {
		if string(normalized[id]) != string(raw) {
			t.Fatalf("normalized %s = %s, want %s", id, normalized[id], raw)
		}
	}
}

func TestF1iValidateReturnFieldsRefusesBadShapeFieldByField(t *testing.T) {
	t.Parallel()
	cases := []f1iBadShapeCase{
		{"money excess precision", map[string]json.RawMessage{"amount": f1iRaw(`"10.005"`)}, "/fields/amount", reasonFieldExcessPrecision},
		{"money wrong JSON type", map[string]json.RawMessage{"amount": f1iRaw(`10.00`)}, "/fields/amount", reasonFieldWrongType},
		{"money grouping", map[string]json.RawMessage{"amount": f1iRaw(`"1,000.00"`)}, "/fields/amount", reasonFieldWrongType},
		{"money exponent", map[string]json.RawMessage{"amount": f1iRaw(`"1e2"`)}, "/fields/amount", reasonFieldWrongType},
		{"money sign plus", map[string]json.RawMessage{"amount": f1iRaw(`"+1.00"`)}, "/fields/amount", reasonFieldWrongType},
		{"money empty", map[string]json.RawMessage{"amount": f1iRaw(`""`)}, "/fields/amount", reasonFieldWrongType},
		{"money fraction only", map[string]json.RawMessage{"amount": f1iRaw(`".50"`)}, "/fields/amount", reasonFieldWrongType},
		{"money trailing dot", map[string]json.RawMessage{"amount": f1iRaw(`"10."`)}, "/fields/amount", reasonFieldWrongType},
		{"money too many whole digits", map[string]json.RawMessage{"amount": f1iRaw(`"999999999999999.00"`)}, "/fields/amount", reasonFieldOutOfRange},
		{"money int64 overflow", map[string]json.RawMessage{"amount": f1iRaw(`"92233720368547758.08"`)}, "/fields/amount", reasonFieldOutOfRange},
		{"money max whole digits", map[string]json.RawMessage{"amount": f1iRaw(`"99999999999999.99"`)}, "", ""},
		{"money null", map[string]json.RawMessage{"amount": f1iRaw(`null`)}, "/fields/amount", reasonFieldRequired},
		{"whole fraction", map[string]json.RawMessage{"count": f1iRaw(`1.5`)}, "/fields/count", reasonFieldWrongType},
		{"whole string", map[string]json.RawMessage{"count": f1iRaw(`"42"`)}, "/fields/count", reasonFieldWrongType},
		{"whole overflow", map[string]json.RawMessage{"count": f1iRaw(`99999999999999999999`)}, "/fields/count", reasonFieldOutOfRange},
		{"whole negative", map[string]json.RawMessage{"count": f1iRaw(`-5`)}, "", ""},
		{"rate excess precision", map[string]json.RawMessage{"percent": f1iRaw(`"10.0000000001"`)}, "/fields/percent", reasonFieldExcessPrecision},
		{"rate negative", map[string]json.RawMessage{"percent": f1iRaw(`"-1"`)}, "/fields/percent", reasonFieldWrongType},
		{"rate number", map[string]json.RawMessage{"percent": f1iRaw(`10`)}, "/fields/percent", reasonFieldWrongType},
		{"rate out of range", map[string]json.RawMessage{"percent": f1iRaw(`"999999999999999.1"`)}, "/fields/percent", reasonFieldOutOfRange},
		{"date invalid day", map[string]json.RawMessage{"day": f1iRaw(`"2027-02-30"`)}, "/fields/day", reasonFieldOutOfRange},
		{"date unpadded", map[string]json.RawMessage{"day": f1iRaw(`"2027-1-1"`)}, "/fields/day", reasonFieldOutOfRange},
		{"date number", map[string]json.RawMessage{"day": f1iRaw(`20270120`)}, "/fields/day", reasonFieldWrongType},
		{"text number", map[string]json.RawMessage{"note": f1iRaw(`1`)}, "/fields/note", reasonFieldWrongType},
		{"choice unknown", map[string]json.RawMessage{"status": f1iRaw(`"pending"`)}, "/fields/status", reasonFieldNotAChoice},
		{"choice number", map[string]json.RawMessage{"status": f1iRaw(`1`)}, "/fields/status", reasonFieldWrongType},
		{"boolean string", map[string]json.RawMessage{"flag": f1iRaw(`"true"`)}, "/fields/flag", reasonFieldWrongType},
		{"boolean number", map[string]json.RawMessage{"flag": f1iRaw(`1`)}, "/fields/flag", reasonFieldWrongType},
		{"unknown field", map[string]json.RawMessage{"box_99": f1iRaw(`"x"`)}, "/fields/box_99", reasonFieldUnknown},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			assertF1iBadShapeCase(t, tc)
		})
	}
}

type f1iBadShapeCase struct {
	name    string
	fields  map[string]json.RawMessage
	pointer string
	reason  string
}

func assertF1iBadShapeCase(t *testing.T, tc f1iBadShapeCase) {
	t.Helper()
	normalized, issues := validateReturnFields(f1iTestDefinition(), f1iTestPack(), tc.fields)
	if tc.reason == "" {
		if len(issues) != 0 || len(normalized) != len(tc.fields) {
			t.Fatalf("valid case normalized=%v issues=%+v", normalized, issues)
		}
		return
	}
	if len(issues) != 1 || issues[0].Pointer != tc.pointer || issues[0].Reason != tc.reason ||
		issues[0].Detail == "" {
		t.Fatalf("issues = %+v, want one %s %s with detail", issues, tc.pointer, tc.reason)
	}
	if len(normalized) != len(tc.fields)-1 {
		t.Fatalf("normalized invalid field: %v", normalized)
	}
}

func TestF1iValidateReturnFieldsReportsEveryIssueInOrder(t *testing.T) {
	t.Parallel()
	fields := map[string]json.RawMessage{
		"amount": f1iRaw(`"10.005"`),
		"status": f1iRaw(`"pending"`),
		"box_99": f1iRaw(`1`),
		"box_02": f1iRaw(`2`),
	}
	_, issues := validateReturnFields(f1iTestDefinition(), f1iTestPack(), fields)
	want := []api.FieldError{
		{Pointer: "/fields/amount", Reason: reasonFieldExcessPrecision},
		{Pointer: "/fields/status", Reason: reasonFieldNotAChoice},
		{Pointer: "/fields/box_02", Reason: reasonFieldUnknown},
		{Pointer: "/fields/box_99", Reason: reasonFieldUnknown},
	}
	if len(issues) != len(want) {
		t.Fatalf("issues = %+v, want %+v", issues, want)
	}
	for i := range want {
		if issues[i].Pointer != want[i].Pointer || issues[i].Reason != want[i].Reason || issues[i].Detail == "" {
			t.Fatalf("issue %d = %+v, want %s %s", i, issues[i], want[i].Pointer, want[i].Reason)
		}
	}
}

func TestF1iValidateReturnFieldsHandlesMissingPackAndUnknownType(t *testing.T) {
	t.Parallel()
	def := f1iTestDefinition()
	def.Fields = append(def.Fields, countrypack.ReturnField{ID: "weird", Type: "unknown"})
	fields := map[string]json.RawMessage{
		"amount": f1iRaw(`"1.00"`),
		"weird":  f1iRaw(`"x"`),
	}
	_, issues := validateReturnFields(def, nil, fields)
	if len(issues) != 2 {
		t.Fatalf("issues = %+v, want money scale and unknown type refusals", issues)
	}
}

func TestF1iParseSaveDraftInputReadsTopLevelShape(t *testing.T) {
	t.Parallel()
	valid := map[string]json.RawMessage{
		"revision": f1iRaw(`2`),
		"currency": f1iRaw(`"example"`),
		"fields":   f1iRaw(`{"amount":"1.00"}`),
	}
	input := parseSaveDraftInput(valid, "example")
	if len(input.preFieldIssues()) != 0 || input.revision != 2 ||
		input.currency != "example" || len(input.fields) != 1 {
		t.Fatalf("valid input = %+v issues=%+v", input, input.preFieldIssues())
	}

	cases := []struct {
		name    string
		raw     map[string]json.RawMessage
		pointer string
		reason  string
	}{
		{"revision missing", map[string]json.RawMessage{"fields": f1iRaw(`{}`)}, "/revision", reasonFieldRequired},
		{"revision null", map[string]json.RawMessage{"revision": f1iRaw(`null`), "fields": f1iRaw(`{}`)}, "/revision", reasonFieldRequired},
		{"revision string", map[string]json.RawMessage{"revision": f1iRaw(`"1"`), "fields": f1iRaw(`{}`)}, "/revision", reasonFieldWrongType},
		{"revision fraction", map[string]json.RawMessage{"revision": f1iRaw(`1.5`), "fields": f1iRaw(`{}`)}, "/revision", reasonFieldWrongType},
		{"revision zero", map[string]json.RawMessage{"revision": f1iRaw(`0`), "fields": f1iRaw(`{}`)}, "/revision", reasonFieldOutOfRange},
		{"revision negative", map[string]json.RawMessage{"revision": f1iRaw(`-1`), "fields": f1iRaw(`{}`)}, "/revision", reasonFieldOutOfRange},
		{"revision overflow", map[string]json.RawMessage{"revision": f1iRaw(`99999999999999999999`), "fields": f1iRaw(`{}`)}, "/revision", reasonFieldOutOfRange},
		{"fields missing", map[string]json.RawMessage{"revision": f1iRaw(`1`)}, "/fields", reasonFieldRequired},
		{"fields null", map[string]json.RawMessage{"revision": f1iRaw(`1`), "fields": f1iRaw(`null`)}, "/fields", reasonFieldRequired},
		{"fields array", map[string]json.RawMessage{"revision": f1iRaw(`1`), "fields": f1iRaw(`[]`)}, "/fields", reasonFieldWrongType},
		{"currency number", map[string]json.RawMessage{"revision": f1iRaw(`1`), "fields": f1iRaw(`{}`), "currency": f1iRaw(`1`)}, "/currency", reasonFieldWrongType},
		{"currency null", map[string]json.RawMessage{"revision": f1iRaw(`1`), "fields": f1iRaw(`{}`), "currency": f1iRaw(`null`)}, "/currency", reasonFieldWrongType},
		{"currency mismatch", map[string]json.RawMessage{"revision": f1iRaw(`1`), "fields": f1iRaw(`{}`), "currency": f1iRaw(`"other"`)}, "/currency", reasonFieldCurrency},
		{"unknown top field", map[string]json.RawMessage{"revision": f1iRaw(`1`), "fields": f1iRaw(`{}`), "extra": f1iRaw(`true`)}, "/extra", reasonFieldUnknown},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			input := parseSaveDraftInput(tc.raw, "example")
			issues := input.preFieldIssues()
			found := false
			for _, issue := range issues {
				if issue.Pointer == tc.pointer && issue.Reason == tc.reason && issue.Detail != "" {
					found = true
				}
			}
			if !found {
				t.Fatalf("issues = %+v, want %s %s", issues, tc.pointer, tc.reason)
			}
		})
	}
}

func TestF1iEmptyFieldsDecodeAsEmptyObjectAndPointerEscapes(t *testing.T) {
	t.Parallel()
	input := parseSaveDraftInput(map[string]json.RawMessage{
		"revision": f1iRaw(`1`),
		"fields":   f1iRaw(`{}`),
	}, "example")
	if input.fields == nil || len(input.fields) != 0 || len(input.preFieldIssues()) != 0 {
		t.Fatalf("empty fields input = %+v", input)
	}
	if got := fieldPointer("a/b~c"); got != "/fields/a~1b~0c" {
		t.Fatalf("fieldPointer = %q, want escaped pointer", got)
	}
}
