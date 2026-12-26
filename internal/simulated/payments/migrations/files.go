// Package migrations embeds the simulated Payments outbox independently of its sender.
package migrations

import (
	"embed"
	"io/fs"
)

// Schema owns the simulated Payments delivery state.
const Schema = "payments"

//go:embed *.sql
var files embed.FS

// Files returns the Payments migration set.
func Files() fs.FS { return files }
