package api

import (
	"encoding/json"
	"reflect"
	"testing"

	"github.com/mtjikuzu/civiclevy/internal/filing"
)

func TestFilingReturnCancelledCatalogueMatchesDTOAndFixture(t *testing.T) {
	t.Parallel()
	spec := filingDocument(t)
	assertSchema(t, spec, "ReturnCancelled",
		reflect.TypeOf(filing.ReturnCancelledPayload{}), nil, true)
	source, schema := filingMessageSourceAndSchema(t, spec, "return_cancelled")
	if source != "urn:civiclevy:filing" || schema != "ReturnCancelled" {
		t.Fatalf("return_cancelled = %s %s, want urn:civiclevy:filing ReturnCancelled",
			source, schema)
	}
	if _, linked := asMap(t, spec["x-catalogue"])["return_cancelled"]; !linked {
		t.Fatal("x-catalogue does not list return_cancelled")
	}
	fixture := readFilingFixture(t, "return_cancelled.json")
	schemaDef := asMap(t, asMap(t, asMap(t, spec["components"])["schemas"])["ReturnCancelled"])
	for _, failure := range validateValueAgainstSchema(spec, schemaDef, fixture, "$", 0) {
		t.Errorf("return_cancelled.json does not match ReturnCancelled: %s", failure)
	}
}

func TestFilingCancellationNoticeCatalogueMatchesDTOAndFixture(t *testing.T) {
	t.Parallel()
	spec := filingDocument(t)
	source, schema := filingMessageSourceAndSchema(t, spec, "filing_cancellation_notice")
	if source != "urn:civiclevy:filing" || schema != "FilingCancellationNotice" {
		t.Fatalf("filing_cancellation_notice = %s %s, want urn:civiclevy:filing FilingCancellationNotice",
			source, schema)
	}
	if _, linked := asMap(t, spec["x-catalogue"])["filing_cancellation_notice"]; !linked {
		t.Fatal("x-catalogue does not list filing_cancellation_notice")
	}
	fixture := readFilingFixture(t, "filing_cancellation_notice.json")
	schemaMap := asMap(t, asMap(t, asMap(t, spec["components"])["schemas"])["FilingCancellationNotice"])
	for _, failure := range validateValueAgainstSchema(spec, schemaMap, fixture, "$", 0) {
		t.Errorf("filing_cancellation_notice.json does not match FilingCancellationNotice: %s", failure)
	}
	var payload filing.CancellationNoticePayload
	encoded, err := json.Marshal(payload)
	if err != nil {
		t.Fatal(err)
	}
	var object map[string]any
	if err := json.Unmarshal(encoded, &object); err != nil {
		t.Fatal(err)
	}
	for name := range schemaMap["properties"].(map[string]any) {
		if name == "schema_id" || name == "schema_version" {
			continue
		}
		if _, present := object[name]; !present {
			t.Errorf("CancellationNoticePayload has no JSON field %q", name)
		}
	}
	if payload.Schema().SchemaID != "FilingCancellationNotice" ||
		payload.Schema().SchemaVersion != 1 {
		t.Fatalf("CancellationNoticePayload schema = %+v", payload.Schema())
	}
}
