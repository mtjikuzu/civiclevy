// Package migrations embeds the simulated Audit outbox independently of its sender.
package migrations

import (
	"embed"
	"io/fs"
)

// Schema owns the simulated Audit delivery state.
const Schema = "audit"

//go:embed *.sql
var files embed.FS

// Files returns the Audit migration set.
func Files() fs.FS { return files }
