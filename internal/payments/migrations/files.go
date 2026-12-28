// Package migrations embeds the Payments schema migrations independently of its service.
package migrations

import (
	"embed"
	"io/fs"
)

// Schema owns the Payments delivery state.
const Schema = "payments"

//go:embed *.sql
var files embed.FS

// Files returns the Payments migration set.
func Files() fs.FS { return files }
