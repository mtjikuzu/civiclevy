// Package api embeds the CivicLevy API description and its readable guide so
// both ship with the service binary and are available to drift tests without
// reading files from disk.
package api

import (
	"bytes"
	_ "embed"
)

//go:embed openapi.yaml
var openAPIDocument []byte

//go:embed guide.md
var guideDocument []byte

// OpenAPI returns a copy of the embedded OpenAPI 3.1 document.
func OpenAPI() []byte {
	return bytes.Clone(openAPIDocument)
}

// Guide returns a copy of the embedded readable API guide.
func Guide() []byte {
	return bytes.Clone(guideDocument)
}
