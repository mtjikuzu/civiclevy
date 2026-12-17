package api

import (
	"strings"
	"testing"
)

func TestEmbeddedDocumentsPresent(t *testing.T) {
	t.Parallel()
	openAPI := OpenAPI()
	guide := Guide()
	if !strings.Contains(string(openAPI), "openapi: 3.1.0") {
		t.Fatal("embedded OpenAPI document does not declare OpenAPI 3.1.0")
	}
	if !strings.Contains(string(openAPI), "./guide.md") {
		t.Fatal("embedded OpenAPI document does not point at the guide")
	}
	if !strings.Contains(string(guide), "# CivicLevy API guide") {
		t.Fatal("embedded guide is missing its heading")
	}
	openAPI[0] = 'X'
	if OpenAPI()[0] == 'X' {
		t.Fatal("OpenAPI returned an aliased embedded slice")
	}
	guide[0] = 'X'
	if Guide()[0] == 'X' {
		t.Fatal("Guide returned an aliased embedded slice")
	}
}

func TestOpenAPIDocumentValidates(t *testing.T) {
	t.Parallel()
	parseOpenAPISpec(t)
}
