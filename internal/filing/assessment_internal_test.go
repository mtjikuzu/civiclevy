package filing

import (
	"context"
	"encoding/json"
	"errors"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/auth"
	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/domain"
)

func f1pInternalPack(t *testing.T) (*countrypack.Pack, countrypack.ReturnDefinition) {
	t.Helper()
	def := countrypack.ReturnDefinition{
		ReturnType: "mixed", Version: 1, Edition: "Mixed 1",
		EffectiveFrom: "2026-01-01", TaxDueField: "amount",
		Fields: []countrypack.ReturnField{
			{ID: "amount", Type: countrypack.FieldTypeMoney, Required: true},
			{ID: "whole", Type: countrypack.FieldTypeWholeNumber},
			{ID: "rate", Type: countrypack.FieldTypeRate},
			{ID: "day", Type: countrypack.FieldTypeDate},
			{ID: "note", Type: countrypack.FieldTypeText},
			{ID: "status", Type: countrypack.FieldTypeChoice, Choices: []string{"open", "closed"}},
			{ID: "flag", Type: countrypack.FieldTypeBoolean},
		},
	}
	pack := &countrypack.Pack{
		Edition: "TEST-1", Timezone: "UTC", Currency: "example",
		FractionalDigits: 2, Rounding: domain.HalfUp,
		Filing: countrypack.FilingPolicy{
			Definitions: []countrypack.ReturnDefinition{def},
			Refunds:     countrypack.FilingRefunds{VerifyAbove: "50000.00"},
		},
	}
	return pack, def
}

func f1pInternalMoney(t *testing.T, minor int64) domain.Money {
	t.Helper()
	money, err := domain.NewMoney("example", 2, minor)
	if err != nil {
		t.Fatalf("NewMoney: %v", err)
	}
	return money
}

func f1pInternalRate(t *testing.T, text string) domain.Decimal {
	t.Helper()
	rate, err := domain.ParseDecimal(text, 9)
	if err != nil {
		t.Fatalf("ParseDecimal: %v", err)
	}
	return rate
}

func TestF1pCanonicalAndWireValuesCoverEveryFieldType(t *testing.T) {
	t.Parallel()
	_, def := f1pInternalPack(t)
	canonical, err := canonicalComputedValues(def, map[string]any{
		"amount": f1pInternalMoney(t, 12345),
		"whole":  int64(42),
		"rate":   f1pInternalRate(t, "12.5"),
		"day":    "2027-01-05",
		"note":   "note",
		"status": "open",
		"flag":   true,
	})
	if err != nil {
		t.Fatalf("canonicalComputedValues: %v", err)
	}
	if canonical["amount"] != int64(12345) || canonical["whole"] != int64(42) ||
		canonical["rate"] != "12.5" || canonical["day"] != "2027-01-05" ||
		canonical["note"] != "note" || canonical["status"] != "open" ||
		canonical["flag"] != true {
		t.Fatalf("canonical values = %+v", canonical)
	}
	wire := wireComputedValues(def, map[string]any{
		"amount": f1pInternalMoney(t, 12345),
		"whole":  int64(42),
		"rate":   f1pInternalRate(t, "12.5"),
		"day":    "2027-01-05",
		"note":   "note",
		"status": "open",
		"flag":   true,
	})
	if wire["amount"] != "123.45" || wire["whole"] != int64(42) ||
		wire["rate"] != "12.5" || wire["day"] != "2027-01-05" ||
		wire["note"] != "note" || wire["status"] != "open" ||
		wire["flag"] != true {
		t.Fatalf("wire values = %+v", wire)
	}
	for _, tc := range []struct {
		name      string
		fieldType string
		value     any
		want      any
	}{
		{"money wrong", countrypack.FieldTypeMoney, "123.45", "123.45"},
		{"rate wrong", countrypack.FieldTypeRate, int64(1), int64(1)},
		{"whole wrong", countrypack.FieldTypeWholeNumber, int64(1), int64(1)},
		{"boolean wrong", countrypack.FieldTypeBoolean, "true", "true"},
		{"text wrong", countrypack.FieldTypeText, int64(1), int64(1)},
		{"unknown", "unknown", "value", "value"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if got := wireComputedValue("f", tc.fieldType, tc.value); got != tc.want {
				t.Fatalf("wireComputedValue = %#v, want %#v", got, tc.want)
			}
		})
	}

	for _, tc := range []struct {
		name      string
		fieldType string
		value     any
		want      any
	}{
		{"money", countrypack.FieldTypeMoney, f1pInternalMoney(t, -123), int64(-123)},
		{"rate", countrypack.FieldTypeRate, f1pInternalRate(t, "9.125"), "9.125"},
		{"whole", countrypack.FieldTypeWholeNumber, int64(7), int64(7)},
		{"date", countrypack.FieldTypeDate, "2027-01-05", "2027-01-05"},
		{"text", countrypack.FieldTypeText, "text", "text"},
		{"choice", countrypack.FieldTypeChoice, "open", "open"},
		{"boolean", countrypack.FieldTypeBoolean, false, false},
	} {
		t.Run("canonical "+tc.name, func(t *testing.T) {
			t.Parallel()
			got, err := canonicalTypedValue("f", tc.fieldType, tc.value)
			if err != nil || got != tc.want {
				t.Fatalf("canonicalTypedValue = %#v, %v; want %#v", got, err, tc.want)
			}
			if _, err := canonicalTypedValue("f", tc.fieldType, struct{}{}); err == nil {
				t.Fatal("canonicalTypedValue accepted an invalid value")
			}
		})
	}
	if _, err := canonicalTypedValue("f", "unknown", "value"); err == nil {
		t.Fatal("canonicalTypedValue accepted an unsupported field type")
	}
	if _, err := canonicalComputedValues(def, map[string]any{"amount": "bad"}); err == nil {
		t.Fatal("canonicalComputedValues accepted invalid money")
	}
	if _, err := canonicalComputedValues(def, map[string]any{"missing": int64(1)}); err == nil {
		t.Fatal("canonicalComputedValues accepted an unknown field")
	}
	if _, err := assessmentInputsDigest(def, map[string]any{"amount": "bad"}, false, "2026-12-01"); err == nil {
		t.Fatal("assessmentInputsDigest accepted invalid money")
	}
	digest, err := assessmentInputsDigest(def, map[string]any{
		"amount": f1pInternalMoney(t, 12345),
		"rate":   f1pInternalRate(t, "12.5"),
		"whole":  int64(42),
		"day":    "2027-01-05",
		"note":   "note",
		"status": "open",
		"flag":   true,
	}, true, "2026-12-01")
	if err != nil || len(digest) != 64 {
		t.Fatalf("assessmentInputsDigest = %q, %v", digest, err)
	}
}

func TestF1pStoredComputedAndMoneyConversionsRefuseBadValues(t *testing.T) {
	t.Parallel()
	pack, def := f1pInternalPack(t)
	raw := []byte(`{
		"amount": 12345, "whole": 42, "rate": "12.5", "day": "2027-01-05",
		"note": "note", "status": "open", "flag": true
	}`)
	computed, err := storedAssessmentComputed(def, pack, raw)
	if err != nil {
		t.Fatalf("storedAssessmentComputed: %v", err)
	}
	if computed["amount"] != "123.45" || computed["whole"] != int64(42) ||
		computed["rate"] != "12.5" || computed["day"] != "2027-01-05" ||
		computed["note"] != "note" || computed["status"] != "open" ||
		computed["flag"] != true {
		t.Fatalf("stored computed wire = %+v", computed)
	}
	empty, err := storedAssessmentComputed(def, pack, []byte("null"))
	if err != nil || len(empty) != 0 {
		t.Fatalf("storedAssessmentComputed null = %v, %v", empty, err)
	}
	if _, err := storedAssessmentComputed(def, pack, []byte(`{`)); err == nil {
		t.Fatal("storedAssessmentComputed accepted malformed JSON")
	}
	if _, err := storedAssessmentComputed(def, pack, []byte(`{"missing":1}`)); err == nil {
		t.Fatal("storedAssessmentComputed accepted an unknown field")
	}
	for _, tc := range []struct {
		name      string
		fieldType string
		value     any
	}{
		{"money wrong", countrypack.FieldTypeMoney, "123.45"},
		{"money bad number", countrypack.FieldTypeMoney, json.Number("bad")},
		{"rate wrong", countrypack.FieldTypeRate, int64(1)},
		{"whole wrong", countrypack.FieldTypeWholeNumber, "42"},
		{"whole bad number", countrypack.FieldTypeWholeNumber, json.Number("bad")},
		{"boolean wrong", countrypack.FieldTypeBoolean, "true"},
		{"unknown", "unknown", "value"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if _, err := storedComputedWireValue("f", tc.fieldType, tc.value, pack); err == nil {
				t.Fatal("storedComputedWireValue accepted a bad value")
			}
		})
	}
	if got, err := assessmentMoney(12345, "example", pack); err != nil || got != "123.45" {
		t.Fatalf("assessmentMoney = %q, %v", got, err)
	}
	if _, err := assessmentMoney(12345, "", pack); err == nil {
		t.Fatal("assessmentMoney accepted an empty currency")
	}
	badPack := *pack
	badPack.FractionalDigits = -1
	if _, err := assessmentMoney(12345, "example", &badPack); err == nil {
		t.Fatal("assessmentMoney accepted an invalid pack scale")
	}
}

func TestF1pAssessmentHelpersRefuseImpossibleTaxDueInputs(t *testing.T) {
	t.Parallel()
	_, def := f1pInternalPack(t)
	record := assessmentVersionRecord{returnRef: "return-1", versionNo: 1}
	inputs := map[string]any{"amount": f1pInternalMoney(t, 1500000), "note": "text"}
	if _, err := assessmentDeclaredTaxDue(def, inputs, record); err != nil {
		t.Fatalf("assessmentDeclaredTaxDue: %v", err)
	}
	noField := def
	noField.TaxDueField = ""
	if _, err := assessmentDeclaredTaxDue(noField, inputs, record); err == nil {
		t.Fatal("assessmentDeclaredTaxDue accepted a definition without a tax due field")
	}
	missing := def
	missing.TaxDueField = "absent"
	if _, err := assessmentDeclaredTaxDue(missing, inputs, record); err == nil {
		t.Fatal("assessmentDeclaredTaxDue accepted a missing field")
	}
	notMoney := def
	notMoney.TaxDueField = "note"
	if _, err := assessmentDeclaredTaxDue(notMoney, inputs, record); err == nil {
		t.Fatal("assessmentDeclaredTaxDue accepted a non-money field")
	}
	declared := f1pInternalMoney(t, 1500000)
	if got, err := assessmentComputedTaxDue(def, map[string]any{}, declared, record); err != nil ||
		got != declared {
		t.Fatalf("assessmentComputedTaxDue fallback = %v, %v", got, err)
	}
	if got, err := assessmentComputedTaxDue(def,
		map[string]any{"amount": f1pInternalMoney(t, 1600000)}, declared, record); err != nil ||
		got.MinorUnits() != 1600000 {
		t.Fatalf("assessmentComputedTaxDue = %v, %v", got, err)
	}
	if _, err := assessmentComputedTaxDue(def,
		map[string]any{"amount": "not-money"}, declared, record); err == nil {
		t.Fatal("assessmentComputedTaxDue accepted a non-money computed value")
	}
}

func TestF1pComputeAssessmentRefusesBadStoredContentAndFallsBackToDeclared(t *testing.T) {
	t.Parallel()
	pack, def := f1pInternalPack(t)
	service := NewAssessmentService(nil, pack, nil)
	now := time.Date(2027, 1, 5, 9, 0, 0, 0, time.UTC)
	valid := `{"fields":{"amount":1500000,"whole":42,"rate":"12.5","day":"2027-01-05",` +
		`"note":"note","status":"open","flag":true},"nil":false}`
	record := assessmentVersionRecord{
		returnRef: "return-1", versionNo: 1, definitionCode: "mixed",
		definitionVersion: 1, content: json.RawMessage(valid), nil: true,
		filedOn: "2027-01-05", periodStart: "2026-12-01",
		effectiveDueDate: "2027-02-20", registrationReference: "typereg-1",
		subjectRevision: 1,
	}
	input, err := service.computeAssessment(def, record, now)
	if err != nil {
		t.Fatalf("computeAssessment: %v", err)
	}
	if input.view.AssessedTaxDue != "15000.00" || input.view.DeclaredTaxDue != "15000.00" ||
		input.assessedMinor != 1500000 || input.declaredMinor != 1500000 ||
		len(input.view.Computed) != 0 || len(input.view.RuleRows) != 0 ||
		len(input.view.InputsDigest) != 64 || input.view.Outcome != AssessmentOutcomePassed {
		t.Fatalf("computed assessment input = %+v", input)
	}

	bad := []struct {
		name    string
		content string
	}{
		{"malformed content", `{`},
		{"shape issue", `{"fields":{},"nil":false}`},
	}
	for _, tc := range bad {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			broken := record
			broken.content = json.RawMessage(tc.content)
			if _, err := service.computeAssessment(def, broken, now); err == nil {
				t.Fatal("computeAssessment accepted invalid stored content")
			}
		})
	}
	notMoney := def
	notMoney.TaxDueField = "note"
	broken := record
	if _, err := service.computeAssessment(notMoney, broken, now); err == nil {
		t.Fatal("computeAssessment accepted a non-money tax due field")
	}
}

type f1pFakeRow struct {
	scan func(dest ...any) error
}

func (r f1pFakeRow) Scan(dest ...any) error { return r.scan(dest...) }

type f1pFakeQueryer struct {
	row pgx.Row
}

func (q f1pFakeQueryer) QueryRow(context.Context, string, ...any) pgx.Row { return q.row }

func f1pAssessmentRow(t *testing.T, view AssessmentView, ruleRows, computed string,
	declared, assessed int64,
) pgx.Row {
	t.Helper()
	return f1pFakeRow{scan: func(dest ...any) error {
		if len(dest) != 18 {
			t.Fatalf("assessment scan destinations = %d, want 18", len(dest))
		}
		*dest[0].(*string) = view.Return
		*dest[1].(*int) = view.Version
		*dest[2].(*string) = view.Outcome
		*dest[3].(*string) = view.DefinitionCode
		*dest[4].(*int) = view.DefinitionVersion
		*dest[5].(*string) = view.PackEdition
		*dest[6].(*string) = view.PackChecksum
		*dest[7].(*int) = view.EngineVersion
		*dest[8].(*[]byte) = []byte(ruleRows)
		*dest[9].(*string) = view.InputsDigest
		*dest[10].(*[]byte) = []byte(computed)
		*dest[11].(*int64) = declared
		*dest[12].(*int64) = assessed
		*dest[13].(*string) = view.Currency
		*dest[14].(*string) = view.DueDate
		*dest[15].(*string) = view.FiledOn
		*dest[16].(*int) = view.DaysLate
		*dest[17].(*[]byte) = []byte(`{"days_late":0,"nil":false,"deemed":false,"late_filings_in_lookback":0}`)
		return nil
	}}
}

func f1pValidAssessmentView() AssessmentView {
	return AssessmentView{
		Return: "return-1", Version: 1, Outcome: AssessmentOutcomePassed,
		DefinitionCode: "mixed", DefinitionVersion: 1,
		PackEdition: "TEST-1", PackChecksum: "checksum", EngineVersion: 1,
		InputsDigest: "digest", Currency: "example", DueDate: "2027-02-20",
		FiledOn: "2027-01-05",
	}
}

func TestF1pLoadAssessmentViewRefusesMalformedStoredPins(t *testing.T) {
	t.Parallel()
	pack, _ := f1pInternalPack(t)
	valid := f1pValidAssessmentView()
	ruleRows := `[{"table":"standard","kind":"rate","target":"amount","from":"2026-01-01","rate":"10"}]`
	computed := `{"amount":12345,"whole":42,"rate":"12.5","day":"2027-01-05",` +
		`"note":"note","status":"open","flag":true}`
	got, err := loadAssessmentView(t.Context(),
		f1pFakeQueryer{row: f1pAssessmentRow(t, valid, ruleRows, computed, 12345, 12345)},
		pack, "return-1", 1)
	if err != nil {
		t.Fatalf("loadAssessmentView: %v", err)
	}
	if len(got.RuleRows) != 1 || got.RuleRows[0].Table != "standard" ||
		got.Computed["amount"] != "123.45" || got.DeclaredTaxDue != "123.45" ||
		got.AssessedTaxDue != "123.45" {
		t.Fatalf("loaded assessment = %+v", got)
	}
	got, err = loadAssessmentView(t.Context(),
		f1pFakeQueryer{row: f1pAssessmentRow(t, valid, "null", computed, 0, 999)},
		pack, "return-1", 1)
	if err != nil || got.RuleRows == nil || len(got.RuleRows) != 0 ||
		got.DeclaredTaxDue != "0.00" || got.AssessedTaxDue != "9.99" {
		t.Fatalf("null rule rows = %+v, %v; want empty slice and decoded money", got, err)
	}

	noRows := f1pFakeRow{scan: func(...any) error { return pgx.ErrNoRows }}
	if _, err := loadAssessmentView(t.Context(), f1pFakeQueryer{row: noRows},
		pack, "return-1", 1); !errors.Is(err, domain.ErrNotFound) {
		t.Fatalf("missing assessment error = %v, want ErrNotFound", err)
	}
	scanErr := errors.New("scan failed")
	if _, err := loadAssessmentView(t.Context(), f1pFakeQueryer{
		row: f1pFakeRow{scan: func(...any) error { return scanErr }},
	}, pack, "return-1", 1); !errors.Is(err, scanErr) {
		t.Fatalf("scan refusal = %v, want scan failed", err)
	}
	missingDef := valid
	missingDef.DefinitionCode = "missing"
	if _, err := loadAssessmentView(t.Context(),
		f1pFakeQueryer{row: f1pAssessmentRow(t, missingDef, ruleRows, computed, 12345, 12345)},
		pack, "return-1", 1); err == nil {
		t.Fatal("loadAssessmentView accepted a missing definition")
	}
	for _, tc := range []struct {
		name     string
		ruleRows string
		computed string
		currency string
	}{
		{"bad rule rows", `{`, computed, "example"},
		{"bad computed", ruleRows, `{`, "example"},
		{"unknown computed field", ruleRows, `{"missing":1}`, "example"},
		{"bad currency", ruleRows, computed, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			view := valid
			view.Currency = tc.currency
			if _, err := loadAssessmentView(t.Context(), f1pFakeQueryer{
				row: f1pAssessmentRow(t, view, tc.ruleRows, tc.computed, 12345, 12345),
			}, pack, "return-1", 1); err == nil {
				t.Fatal("loadAssessmentView accepted malformed stored data")
			}
		})
	}
}

func TestF1pAssessmentServiceAfterSubmissionIgnoresMissingInputs(t *testing.T) {
	t.Parallel()
	service := NewAssessmentService(nil, &countrypack.Pack{}, nil)
	service.AfterSubmission(t.Context(), "", 0)
	service.AfterSubmission(t.Context(), "return-1", 0)
	service.AfterSubmission(t.Context(), "", 1)
	var nilService *AssessmentService
	nilService.AfterSubmission(t.Context(), "return-1", 1)
	if err := (&AssessmentService{}).Sweep(t.Context()); err == nil {
		t.Fatal("Sweep without store succeeded")
	}
	var zero *ReturnService
	if _, err := zero.GetAssessment(t.Context(), auth.Principal{}, "return-1", 1); err == nil {
		t.Fatal("nil ReturnService GetAssessment succeeded")
	}
	noAssessment := &ReturnService{store: nil, pack: nil}
	if _, err := noAssessment.GetAssessment(t.Context(), auth.Principal{}, "return-1", 1); err == nil {
		t.Fatal("unavailable ReturnService GetAssessment succeeded")
	}
	if _, err := (&AssessmentService{store: nil, pack: &countrypack.Pack{}}).Get(
		t.Context(), auth.Principal{}, "return-1", 1); err == nil {
		t.Fatal("AssessmentService without store Get succeeded")
	}
}
