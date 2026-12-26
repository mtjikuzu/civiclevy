// Package migrations embeds the accounting schema independently of its service.
package migrations

import (
	"embed"
	"io/fs"
)

// Schema is the PostgreSQL schema for these migrations.
const Schema = "accounting"

//go:embed *.sql
var files embed.FS

// Files returns the migration set rooted at the SQL files.
func Files() fs.FS {
	return files
}
