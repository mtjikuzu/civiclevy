package api

import (
	"reflect"
	"testing"

	"github.com/mtjikuzu/civiclevy/internal/filing"
)

func TestFilingRefundClaimFlaggedCatalogueMatchesDTOAndFixture(t *testing.T) {
	t.Parallel()
	spec := filingDocument(t)
	assertSchema(t, spec, "RefundClaimFlagged",
		reflect.TypeOf(filing.RefundClaimFlagged{}), nil, true)
	source, schema := filingMessageSourceAndSchema(t, spec, "refund_claim_flagged")
	if source != "urn:civiclevy:filing" || schema != "RefundClaimFlagged" {
		t.Fatalf("refund_claim_flagged = %s %s, want urn:civiclevy:filing RefundClaimFlagged",
			source, schema)
	}
	if _, linked := asMap(t, spec["x-catalogue"])["refund_claim_flagged"]; !linked {
		t.Fatal("x-catalogue does not list refund_claim_flagged")
	}
	fixture := readFilingFixture(t, "refund_claim_flagged.json")
	schemaMap := asMap(t, asMap(t, asMap(t, spec["components"])["schemas"])["RefundClaimFlagged"])
	for _, failure := range validateValueAgainstSchema(spec, schemaMap, fixture, "$", 0) {
		t.Errorf("refund_claim_flagged.json does not match RefundClaimFlagged: %s", failure)
	}
}
