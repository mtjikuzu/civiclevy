package filing

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/mtjikuzu/civiclevy/internal/auth"
	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/domain"
	"github.com/mtjikuzu/civiclevy/internal/store"
	"github.com/mtjikuzu/civiclevy/internal/testpack"
)

type canonicalFieldCase struct {
	name  string
	field countrypack.ReturnField
	raw   string
	want  any
}

func TestF1lCanonicalFieldValueCoversEveryFieldType(t *testing.T) {
	t.Parallel()
	pack, err := testpack.Default(fixedSubmissionTestClock{})
	if err != nil {
		t.Fatalf("load default pack: %v", err)
	}
	money, err := domain.NewMoney(pack.Currency, pack.FractionalDigits, 12345)
	if err != nil {
		t.Fatal(err)
	}
	tests := []canonicalFieldCase{
		{"money", countrypack.ReturnField{ID: "m", Type: countrypack.FieldTypeMoney}, `"123.45"`, money},
		{"whole number", countrypack.ReturnField{ID: "n", Type: countrypack.FieldTypeWholeNumber}, `42`, int64(42)},
		{"rate", countrypack.ReturnField{ID: "r", Type: countrypack.FieldTypeRate}, `"12.5"`, "12.5"},
		{"date", countrypack.ReturnField{ID: "d", Type: countrypack.FieldTypeDate}, `"2027-01-05"`, "2027-01-05"},
		{"text", countrypack.ReturnField{ID: "t", Type: countrypack.FieldTypeText}, `"note"`, "note"},
		{"choice", countrypack.ReturnField{ID: "c", Type: countrypack.FieldTypeChoice}, `"yes"`, "yes"},
		{"boolean", countrypack.ReturnField{ID: "b", Type: countrypack.FieldTypeBoolean}, `true`, true},
	}
	assertCanonicalFieldValues(t, pack, tests)
	assertCanonicalFieldRejections(t, pack)
}

func assertCanonicalFieldValues(t *testing.T, pack *countrypack.Pack, tests []canonicalFieldCase) {
	t.Helper()
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got, err := canonicalFieldValue(tc.field, pack, json.RawMessage(tc.raw))
			if err != nil {
				t.Fatalf("canonicalFieldValue = %v", err)
			}
			if tc.name == "money" {
				if got.(domain.Money) != tc.want.(domain.Money) {
					t.Fatalf("money = %v, want %v", got, tc.want)
				}
				return
			}
			if got != tc.want {
				t.Fatalf("canonicalFieldValue = %#v, want %#v", got, tc.want)
			}
		})
	}
}

func assertCanonicalFieldRejections(t *testing.T, pack *countrypack.Pack) {
	t.Helper()
	for _, tc := range []struct {
		field countrypack.ReturnField
		raw   string
	}{
		{countrypack.ReturnField{ID: "m", Type: countrypack.FieldTypeMoney}, `"bad"`},
		{countrypack.ReturnField{ID: "n", Type: countrypack.FieldTypeWholeNumber}, `"bad"`},
		{countrypack.ReturnField{ID: "r", Type: countrypack.FieldTypeRate}, `{`},
		{countrypack.ReturnField{ID: "b", Type: countrypack.FieldTypeBoolean}, `"bad"`},
		{countrypack.ReturnField{ID: "x", Type: "unknown"}, `"bad"`},
	} {
		if _, err := canonicalFieldValue(tc.field, pack, json.RawMessage(tc.raw)); err == nil {
			t.Fatalf("canonicalFieldValue accepted invalid %s value", tc.field.Type)
		}
	}
	if _, err := canonicalFieldValue(countrypack.ReturnField{ID: "m", Type: countrypack.FieldTypeMoney},
		pack, json.RawMessage(`"1.999"`)); err == nil {
		t.Fatal("canonicalFieldValue accepted excess precision")
	}
}

type fixedSubmissionTestClock struct{}

func (fixedSubmissionTestClock) Now() time.Time {
	return time.Date(2026, 12, 15, 12, 0, 0, 0, time.UTC)
}

func TestF1lSubmittedFieldWireCoversEveryFieldType(t *testing.T) {
	t.Parallel()
	pack, err := testpack.Default(fixedSubmissionTestClock{})
	if err != nil {
		t.Fatalf("load default pack: %v", err)
	}
	tests := []struct {
		name  string
		field countrypack.ReturnField
		value any
		want  string
	}{
		{"money", countrypack.ReturnField{ID: "m", Type: countrypack.FieldTypeMoney}, json.Number("12345"), `"123.45"`},
		{"whole number", countrypack.ReturnField{ID: "n", Type: countrypack.FieldTypeWholeNumber}, json.Number("42"), `42`},
		{"rate", countrypack.ReturnField{ID: "r", Type: countrypack.FieldTypeRate}, "12.5", `"12.5"`},
		{"date", countrypack.ReturnField{ID: "d", Type: countrypack.FieldTypeDate}, "2027-01-05", `"2027-01-05"`},
		{"text", countrypack.ReturnField{ID: "t", Type: countrypack.FieldTypeText}, "note", `"note"`},
		{"choice", countrypack.ReturnField{ID: "c", Type: countrypack.FieldTypeChoice}, "yes", `"yes"`},
		{"boolean", countrypack.ReturnField{ID: "b", Type: countrypack.FieldTypeBoolean}, true, `true`},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got, err := submittedFieldWire(tc.field, pack, tc.value)
			if err != nil {
				t.Fatalf("submittedFieldWire = %v", err)
			}
			if string(got) != tc.want {
				t.Fatalf("submittedFieldWire = %s, want %s", got, tc.want)
			}
		})
	}
	for _, tc := range []struct {
		field countrypack.ReturnField
		value any
	}{
		{countrypack.ReturnField{ID: "m", Type: countrypack.FieldTypeMoney}, "not-number"},
		{countrypack.ReturnField{ID: "m", Type: countrypack.FieldTypeMoney}, json.Number("99999999999999999999")},
		{countrypack.ReturnField{ID: "n", Type: countrypack.FieldTypeWholeNumber}, "not-number"},
		{countrypack.ReturnField{ID: "n", Type: countrypack.FieldTypeWholeNumber}, json.Number("1.5")},
		{countrypack.ReturnField{ID: "r", Type: countrypack.FieldTypeRate}, json.Number("1")},
		{countrypack.ReturnField{ID: "b", Type: countrypack.FieldTypeBoolean}, "true"},
		{countrypack.ReturnField{ID: "x", Type: "unknown"}, "value"},
	} {
		if _, err := submittedFieldWire(tc.field, pack, tc.value); err == nil {
			t.Fatalf("submittedFieldWire accepted %s of type %T", tc.field.Type, tc.value)
		}
	}
}

func TestF1lDecodeSubmittedContentAndDefinitionRefusals(t *testing.T) {
	t.Parallel()
	pack, err := testpack.Default(fixedSubmissionTestClock{})
	if err != nil {
		t.Fatalf("load default pack: %v", err)
	}
	definition := countrypack.ReturnDefinition{
		ReturnType: "mixed", Version: 1,
		Fields: []countrypack.ReturnField{
			{ID: "m", Type: countrypack.FieldTypeMoney},
			{ID: "n", Type: countrypack.FieldTypeWholeNumber},
			{ID: "t", Type: countrypack.FieldTypeText},
			{ID: "b", Type: countrypack.FieldTypeBoolean},
		},
	}
	content, err := decodeSubmittedContent(json.RawMessage(
		`{"fields":{"m":12345,"n":42,"t":"note","b":true},"nil":false}`), definition, pack)
	if err != nil {
		t.Fatalf("decodeSubmittedContent = %v", err)
	}
	if string(content.Fields["m"]) != `"123.45"` || string(content.Fields["n"]) != `42` ||
		string(content.Fields["t"]) != `"note"` || string(content.Fields["b"]) != `true` ||
		content.Nil {
		t.Fatalf("decoded submitted content = %+v", content)
	}
	if _, err := decodeSubmittedContent(json.RawMessage(`{`), definition, pack); err == nil {
		t.Fatal("decodeSubmittedContent accepted malformed JSON")
	}
	if _, err := submittedFieldWire(countrypack.ReturnField{ID: "m", Type: countrypack.FieldTypeMoney},
		&countrypack.Pack{Currency: "example", FractionalDigits: -1}, json.Number("1")); err == nil {
		t.Fatal("submittedFieldWire accepted an invalid pack money scale")
	}
	if _, err := returnVersionView(pack, returnVersionRecord{
		Return: "return-1", Version: 1, DefinitionCode: "missing", DefinitionVersion: 1,
		Content: json.RawMessage(`{"fields":{}}`),
	}, nil, nil); err == nil {
		t.Fatal("returnVersionView accepted a missing definition")
	}
	if _, err := returnVersionView(pack, returnVersionRecord{
		Return: "return-1", Version: 1, DefinitionCode: "vat_monthly", DefinitionVersion: 1,
		Content: json.RawMessage(`{`),
	}, nil, nil); err == nil {
		t.Fatal("returnVersionView accepted malformed stored content")
	}
	var nilService *ReturnService
	if _, err := nilService.Submit(t.Context(), auth.Principal{}, "return-1",
		ReturnSubmissionInput{}); err == nil {
		t.Fatal("nil ReturnService Submit succeeded")
	}
	badZone := &ReturnService{store: new(store.Store), pack: &countrypack.Pack{Timezone: "Not/AZone"},
		clock: fixedSubmissionTestClock{}}
	if _, err := badZone.Submit(t.Context(), auth.Principal{ID: "principal-owner"},
		"return-1", ReturnSubmissionInput{}); err == nil {
		t.Fatal("Submit with invalid pack timezone succeeded")
	}
	bad := countrypack.ReturnDefinition{
		ReturnType: "mixed", Version: 1,
		Fields: []countrypack.ReturnField{{ID: "m", Type: countrypack.FieldTypeMoney}},
	}
	if _, err := decodeSubmittedContent(json.RawMessage(`{"fields":{"m":"12.00"},"nil":false}`),
		bad, pack); err == nil {
		t.Fatal("decodeSubmittedContent accepted money stored as a wire string")
	}

	if filedFromObligationState(obligationStateScheduled) ||
		!filedFromObligationState(obligationStateOpen) ||
		!filedFromObligationState(obligationStateOverdue) ||
		!filedFromObligationState(obligationStateEscalated) {
		t.Fatal("filedFromObligationState accepted the wrong states")
	}
	record := returnSubmissionRecord{taxReturn: Return{ReturnType: "mixed"},
		draft: ReturnDraft{DefinitionVersion: 9}}
	if _, err := submissionDefinition(pack, record); err == nil {
		t.Fatal("submissionDefinition accepted a missing definition version")
	}
}
