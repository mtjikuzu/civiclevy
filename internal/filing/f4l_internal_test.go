package filing

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/domain"
)

type f4lInternalPort struct {
	known map[string]bool
	err   error
	tins  []string
}

func (p *f4lInternalPort) KnownTINs(_ context.Context,
	tins []string,
) (map[string]bool, error) {
	p.tins = append([]string(nil), tins...)
	if p.err != nil {
		return nil, p.err
	}
	out := make(map[string]bool, len(tins))
	for _, tin := range tins {
		out[tin] = p.known[tin]
	}
	return out, nil
}

func f4lInternalDefinition() countrypack.ReturnDefinition {
	return countrypack.ReturnDefinition{
		ReturnType: "paye_monthly", Version: 1,
		Validations: []countrypack.ValidationRule{{
			Kind: countrypack.ValidationKindTINFormat, Tier: countrypack.ValidationTierBlocking,
			Reason:   "tin_format",
			Pointer:  "/schedules/paye_emp_list/rows/{row}/employee_tin",
			Schedule: "paye_emp_list", Column: "employee_tin",
		}},
	}
}

func f4lInternalContent(tins ...string) ReturnVersionContent {
	rows := make([]map[string]json.RawMessage, 0, len(tins))
	for _, tin := range tins {
		rows = append(rows, map[string]json.RawMessage{
			"employee_tin": json.RawMessage(`"` + tin + `"`),
		})
	}
	return ReturnVersionContent{Schedules: map[string][]map[string]json.RawMessage{
		"paye_emp_list": rows,
	}}
}

func TestF4lInternalFormulaPolicyCarriesPackTINRule(t *testing.T) {
	t.Parallel()
	if got := formulaPolicy(nil); got.Currency != "" || got.TINValid != nil {
		t.Fatalf("nil pack policy = %+v, want zero", got)
	}
	pack := &countrypack.Pack{
		Currency: "example", FractionalDigits: 2, Rounding: domain.HalfUp,
		TIN: countrypack.TIN{
			SerialDigits: 8, MinSerial: 1, MaxSerial: 99999999,
			Algorithm: countrypack.AlgorithmMod11,
			Weights:   []int{9, 8, 7, 6, 5, 4, 3, 2},
		},
	}
	got := formulaPolicy(pack)
	if got.Currency != "example" || got.Scale != 2 || got.Rounding != domain.HalfUp ||
		got.TINValid == nil || !got.TINValid("000000012") || got.TINValid("bad") {
		t.Fatalf("pack policy = %+v, want pack TIN validator", got)
	}
}

func TestF4lInternalScheduleTINExtraction(t *testing.T) {
	t.Parallel()
	def := f4lInternalDefinition()
	entries, err := scheduleTINEntries(def, f4lInternalContent("000000012", "000000024"))
	if err != nil || len(entries) != 2 || entries[0].row != 1 || entries[1].row != 2 ||
		entries[0].schedule != "paye_emp_list" || entries[0].column != "employee_tin" ||
		entries[0].tin != "000000012" || entries[1].tin != "000000024" {
		t.Fatalf("entries = %+v, %v", entries, err)
	}
	duplicate := def
	duplicate.Validations = append(duplicate.Validations, def.Validations[0])
	entries, err = scheduleTINEntries(duplicate, f4lInternalContent("000000012"))
	if err != nil || len(entries) != 1 {
		t.Fatalf("duplicate rule entries = %+v, %v; want one", entries, err)
	}
	if got, err := scheduleTINEntries(countrypack.ReturnDefinition{}, f4lInternalContent()); err != nil || len(got) != 0 {
		t.Fatalf("no TIN rules = %+v, %v; want none", got, err)
	}
	missing := ReturnVersionContent{Schedules: map[string][]map[string]json.RawMessage{
		"paye_emp_list": {{}},
	}}
	if _, err := scheduleTINEntries(def, missing); err == nil || !strings.Contains(err.Error(), "missing TIN") {
		t.Fatalf("missing TIN cell error = %v", err)
	}
	null := ReturnVersionContent{Schedules: map[string][]map[string]json.RawMessage{
		"paye_emp_list": {{"employee_tin": json.RawMessage(`null`)}},
	}}
	if _, err := scheduleTINEntries(def, null); err == nil || !strings.Contains(err.Error(), "missing TIN") {
		t.Fatalf("null TIN cell error = %v", err)
	}
	notText := ReturnVersionContent{Schedules: map[string][]map[string]json.RawMessage{
		"paye_emp_list": {{"employee_tin": json.RawMessage(`1`)}},
	}}
	if _, err := scheduleTINEntries(def, notText); err == nil || !strings.Contains(err.Error(), "not text") {
		t.Fatalf("non-text TIN cell error = %v", err)
	}
}

func TestF4lInternalUnknownTINFindings(t *testing.T) {
	t.Parallel()
	def := f4lInternalDefinition()
	service := &PostFilingService{}
	if got, err := service.unknownTINFindings(context.Background(), def,
		ReturnVersionContent{}); err != nil || len(got) != 0 {
		t.Fatalf("no entries findings = %+v, %v; want none", got, err)
	}
	if _, err := service.unknownTINFindings(context.Background(), def,
		f4lInternalContent("000000012")); err == nil || !strings.Contains(err.Error(), "unavailable") {
		t.Fatalf("nil port error = %v", err)
	}
	service.knownTINs = &f4lInternalPort{err: errors.New("down")}
	if _, err := service.unknownTINFindings(context.Background(), def,
		f4lInternalContent("000000012")); err == nil || !strings.Contains(err.Error(), "down") {
		t.Fatalf("failing port error = %v", err)
	}
	port := &f4lInternalPort{known: map[string]bool{"000000012": true}}
	service.knownTINs = port
	findings, err := service.unknownTINFindings(context.Background(), def,
		f4lInternalContent("000000012", "000000024", "000000024"))
	if err != nil || len(findings) != 2 {
		t.Fatalf("findings = %+v, %v; want two for repeated unknown TIN", findings, err)
	}
	if len(port.tins) != 2 || port.tins[0] != "000000012" || port.tins[1] != "000000024" {
		t.Fatalf("port asked about %v, want deduplicated TIN list", port.tins)
	}
	if findings[0].rule != "tin_unknown:paye_emp_list:2:employee_tin" ||
		!strings.Contains(findings[0].detail, "row 2") ||
		!strings.Contains(findings[0].detail, "/schedules/paye_emp_list/rows/2/employee_tin") {
		t.Fatalf("first finding = %+v", findings[0])
	}
}

func TestF4lInternalOptionsAndFindingVisibility(t *testing.T) {
	t.Parallel()
	port := &f4lInternalPort{}
	service := NewPostFilingService(nil, nil, nil, WithKnownTINs(port))
	if service.knownTINs == nil {
		t.Fatal("WithKnownTINs did not install the port")
	}
	daily := &Daily{}
	WithDailyKnownTINs(port)(daily)
	if daily.knownTINs == nil {
		t.Fatal("WithDailyKnownTINs did not install the port")
	}
	err := service.recordFindingValues(context.Background(), nil,
		postFilingVersionRecord{returnRef: "return-1", versionNo: 1},
		postFilingFindingInput{rule: "rule", reason: "reason", visibility: "public"},
		time.Date(2027, 1, 5, 9, 0, 0, 0, time.UTC))
	if err == nil || !strings.Contains(err.Error(), "invalid visibility") {
		t.Fatalf("invalid visibility error = %v", err)
	}
}
