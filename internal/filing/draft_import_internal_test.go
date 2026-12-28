package filing

import (
	"encoding/csv"
	"errors"
	"net/http"
	"testing"
	"time"

	"github.com/mtjikuzu/civiclevy/internal/auth"
	"github.com/mtjikuzu/civiclevy/internal/clock"
	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/testpack"
)

const f4gInternalCSV = "box_01_std_sales,box_02_output_vat,box_03_input_vat," +
	"box_04_import_vat,box_05_net_tax_due\n" +
	"250000.00,25000.00,9000.00,1000.00,15000.00\n"

func f4gInternalPack(t *testing.T) *countrypack.Pack {
	t.Helper()
	pack, err := testpack.Default(clock.NewFixedClock(time.Date(2027, 1, 5, 9, 0, 0, 0, time.UTC)))
	if err != nil {
		t.Fatalf("load reference pack: %v", err)
	}
	return pack
}

func TestF4gInternalDraftImportFormatDetection(t *testing.T) {
	t.Parallel()
	valid := f4gInternalPack(t)
	def, ok := valid.ReturnDefinition("vat_monthly", "2026-12-01")
	if !ok {
		t.Fatal("reference pack has no vat_monthly definition")
	}
	cases := []struct {
		name  string
		input draftImportInput
		want  string
	}{
		{"json extension", draftImportInput{fileName: "draft.JSON"}, draftImportFormatJSON},
		{"csv extension", draftImportInput{fileName: "draft.csv"}, draftImportFormatCSV},
		{"json media", draftImportInput{contentType: "application/json; charset=utf-8"}, draftImportFormatJSON},
		{"csv media", draftImportInput{contentType: "text/csv; charset=utf-8"}, draftImportFormatCSV},
		{"csv application media", draftImportInput{contentType: "application/csv"}, draftImportFormatCSV},
		{"invalid media", draftImportInput{contentType: "not a media type"}, ""},
		{"unsupported extension", draftImportInput{fileName: "draft.xlsx", contentType: "application/json"}, ""},
		{"unknown", draftImportInput{fileName: "draft", contentType: "application/octet-stream"}, ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if got := draftImportFormat(tc.input); got != tc.want {
				t.Fatalf("draftImportFormat = %q, want %q", got, tc.want)
			}
		})
	}

	csv := draftImportInput{fileName: "draft", contentType: "text/csv", content: []byte(f4gInternalCSV)}
	fields, issues := parseDraftImportFile(def, valid, csv)
	if len(issues) != 0 || len(fields) != 5 {
		t.Fatalf("media-detected CSV = %v, issues %+v", fields, issues)
	}
	jsonFile := draftImportInput{
		fileName: "draft", contentType: "application/json",
		content: []byte(`{"box_01_std_sales":"1.00"}`),
	}
	fields, issues = parseDraftImportFile(def, valid, jsonFile)
	if len(issues) != 0 || len(fields) != 1 {
		t.Fatalf("media-detected JSON = %v, issues %+v", fields, issues)
	}
	_, issues = parseDraftImportFile(def, valid, draftImportInput{fileName: "draft.xlsx"})
	if len(issues) != 1 || issues[0].Pointer != "/file" || issues[0].Reason != "file_format" {
		t.Fatalf("unsupported format issues = %+v", issues)
	}
}

func TestF4gInternalCSVCellConversionCoversEveryType(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name, fieldType, cell, want string
	}{
		{"whole valid", countrypack.FieldTypeWholeNumber, " 42 ", `42`},
		{"whole invalid", countrypack.FieldTypeWholeNumber, "4.2", `"4.2"`},
		{"boolean true", countrypack.FieldTypeBoolean, "true", `true`},
		{"boolean invalid", countrypack.FieldTypeBoolean, "yes", `"yes"`},
		{"money string", countrypack.FieldTypeMoney, "10.00", `"10.00"`},
		{"unknown type", "", "x", `"x"`},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if got := string(importCSVCellRaw(tc.fieldType, tc.cell)); got != tc.want {
				t.Fatalf("importCSVCellRaw(%s, %q) = %s, want %s",
					tc.fieldType, tc.cell, got, tc.want)
			}
		})
	}
}

func TestF4gInternalCSVParseIssueDefaultsRowAndColumn(t *testing.T) {
	t.Parallel()
	issue := importRowCSVParseIssue(&csv.ParseError{})
	if issue.Pointer != "/rows/1/columns/1" || issue.Reason != reasonRowMalformed ||
		issue.Detail == "" {
		t.Fatalf("defaulted parse issue = %+v", issue)
	}
	header, issue := parseImportCSVHeader([]string{"box_01_std_sales", "  "})
	if issue == nil || issue.Reason != reasonFileFormat || header != nil {
		t.Fatalf("blank header cell = %v, %+v", header, issue)
	}
}

func TestF4gInternalUploadLimitAndPartErrors(t *testing.T) {
	t.Parallel()
	var nilService *ReturnService
	if got := nilService.uploadLimit(); got != 0 {
		t.Fatalf("nil service upload limit = %d, want 0", got)
	}
	if got := (&ReturnService{}).uploadLimit(); got != 0 {
		t.Fatalf("service without pack upload limit = %d, want 0", got)
	}
	if _, err := (&ReturnService{}).ImportDraft(t.Context(), auth.Principal{ID: "principal-owner", Roles: []auth.Role{auth.RoleApplicant}}, "return-x",
		draftImportInput{}); err == nil {
		t.Fatal("ImportDraft without store = nil error, want unavailable")
	}
	if !isMaxBytesError(&http.MaxBytesError{Limit: 1}) {
		t.Fatal("isMaxBytesError rejected *http.MaxBytesError")
	}
	if isMaxBytesError(errors.New("other")) {
		t.Fatal("isMaxBytesError accepted another error")
	}
	upload, err := uploadPartError(multipartUpload{}, &http.MaxBytesError{Limit: 1})
	if err != nil || !upload.tooLarge {
		t.Fatalf("max-bytes part = %+v, %v; want tooLarge", upload, err)
	}
	upload, err = uploadPartError(multipartUpload{}, errors.New("broken"))
	if err == nil || upload.tooLarge {
		t.Fatalf("broken part = %+v, %v; want validation error", upload, err)
	}
	var validation *ReturnValidationError
	if !errors.As(err, &validation) || len(validation.Issues) != 1 ||
		validation.Issues[0].Reason != reasonFileFormat {
		t.Fatalf("broken part error = %v, want file_format validation", err)
	}
}
