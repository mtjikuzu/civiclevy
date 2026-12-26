package api

import (
	"reflect"
	"testing"

	"github.com/mtjikuzu/civiclevy/internal/filing"
)

func TestFilingRejectionCatalogueMatchesDTOsAndFixtures(t *testing.T) {
	t.Parallel()
	spec := filingDocument(t)
	assertSchema(t, spec, "ReturnVersionRejected",
		reflect.TypeOf(filing.ReturnVersionRejectedPayload{}), nil, true)
	for _, tc := range []struct {
		action     string
		schemaName string
		fixture    string
	}{
		{"filing_rejection_notice", "FilingRejectionNotice", "filing_rejection_notice.json"},
		{"return_version_rejected", "ReturnVersionRejected", "return_version_rejected.json"},
	} {
		source, schema := filingMessageSourceAndSchema(t, spec, tc.action)
		if source != "urn:civiclevy:filing" || schema != tc.schemaName {
			t.Fatalf("%s = %s %s, want urn:civiclevy:filing %s",
				tc.action, source, schema, tc.schemaName)
		}
		if _, linked := asMap(t, spec["x-catalogue"])[tc.action]; !linked {
			t.Fatalf("x-catalogue does not list %s", tc.action)
		}
		fixture := readFilingFixture(t, tc.fixture)
		schemaDef := asMap(t, asMap(t, asMap(t, spec["components"])["schemas"])[tc.schemaName])
		for _, failure := range validateValueAgainstSchema(spec, schemaDef, fixture, "$", 0) {
			t.Errorf("%s does not match %s: %s", tc.fixture, tc.schemaName, failure)
		}
	}
}
