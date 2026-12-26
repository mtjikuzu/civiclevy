package api

import (
	"reflect"
	"testing"

	"github.com/mtjikuzu/civiclevy/internal/filing"
)

type filingDeemedApprovedDTO struct {
	SchemaID      string `json:"schema_id"`
	SchemaVersion int    `json:"schema_version"`
	filing.DeemedAssessmentApprovedPayload
}

type filingDeemedNoticeDTO struct {
	SchemaID      string `json:"schema_id"`
	SchemaVersion int    `json:"schema_version"`
	filing.DeemedAssessmentNoticePayload
}

func TestF6fDeemedAssessmentApprovedCatalogueMatchesDTOAndFixture(t *testing.T) {
	t.Parallel()
	spec := filingDocument(t)
	assertSchema(t, spec, "DeemedAssessmentApproved",
		reflect.TypeOf(filingDeemedApprovedDTO{}), nil, true)
	payload := filing.DeemedAssessmentApprovedPayload{}
	if payload.Schema().SchemaID != filing.SchemaDeemedAssessmentApproved ||
		payload.Schema().SchemaVersion != 1 {
		t.Fatalf("DeemedAssessmentApproved payload schema = %+v", payload.Schema())
	}
	source, schema := filingMessageSourceAndSchema(t, spec, "deemed_assessment_approved")
	if source != filing.Source || schema != "DeemedAssessmentApproved" {
		t.Fatalf("deemed_assessment_approved = %s %s, want %s DeemedAssessmentApproved",
			source, schema, filing.Source)
	}
	if _, linked := asMap(t, spec["x-catalogue"])["deemed_assessment_approved"]; !linked {
		t.Fatal("x-catalogue does not list deemed_assessment_approved")
	}
	fixture := readFilingFixture(t, "deemed_assessment_approved.json")
	schemaMap := asMap(t, asMap(t, asMap(t, spec["components"])["schemas"])["DeemedAssessmentApproved"])
	for _, failure := range validateValueAgainstSchema(spec, schemaMap, fixture, "$", 0) {
		t.Errorf("deemed_assessment_approved.json does not match DeemedAssessmentApproved: %s", failure)
	}
}

func TestF6fDeemedAssessmentNoticeCatalogueMatchesDTOAndFixture(t *testing.T) {
	t.Parallel()
	spec := filingDocument(t)
	assertSchema(t, spec, "FilingDeemedAssessmentNotice",
		reflect.TypeOf(filingDeemedNoticeDTO{}), nil, true)
	payload := filing.DeemedAssessmentNoticePayload{}
	if payload.Schema().SchemaID != filing.SchemaFilingDeemedAssessmentNotice ||
		payload.Schema().SchemaVersion != 1 {
		t.Fatalf("FilingDeemedAssessmentNotice payload schema = %+v", payload.Schema())
	}
	source, schema := filingMessageSourceAndSchema(t, spec, "filing_deemed_assessment_notice")
	if source != filing.Source || schema != "FilingDeemedAssessmentNotice" {
		t.Fatalf("filing_deemed_assessment_notice = %s %s, want %s FilingDeemedAssessmentNotice",
			source, schema, filing.Source)
	}
	if _, linked := asMap(t, spec["x-catalogue"])["filing_deemed_assessment_notice"]; !linked {
		t.Fatal("x-catalogue does not list filing_deemed_assessment_notice")
	}
	fixture := readFilingFixture(t, "filing_deemed_assessment_notice.json")
	schemaMap := asMap(t, asMap(t, asMap(t, spec["components"])["schemas"])["FilingDeemedAssessmentNotice"])
	for _, failure := range validateValueAgainstSchema(spec, schemaMap, fixture, "$", 0) {
		t.Errorf("filing_deemed_assessment_notice.json does not match FilingDeemedAssessmentNotice: %s", failure)
	}
}
