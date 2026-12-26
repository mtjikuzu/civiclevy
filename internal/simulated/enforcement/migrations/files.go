// Package migrations embeds the enforcement schema independently of its service.
package migrations

import (
	"embed"
	"io/fs"
)

// Schema is the PostgreSQL schema for these migrations.
const Schema = "enforcement"

//go:embed *.sql
var files embed.FS

// Files returns the migration set rooted at the SQL files.
func Files() fs.FS {
	return files
}
