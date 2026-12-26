// Package filing owns CivicLevy Filing and Returns: obligations, returns,
// assessments, liability handoff, requests and non-filer work.
package filing

import (
	"io/fs"

	"github.com/mtjikuzu/civiclevy/internal/filing/migrations"
)

// Schema and role names shared by the Filing store and its migrations.
const (
	// Schema is the PostgreSQL schema owned by Filing.
	Schema = migrations.Schema
	// RuntimeRole is the least-privileged role Filing service connections use.
	RuntimeRole = "civiclevy_filing_runtime"
	// VersionTable is Filing's own goose version table inside its schema.
	VersionTable = "filing.goose_db_version"
)

// Migrations returns Filing's embedded migration set, rooted at the SQL files.
func Migrations() fs.FS {
	return migrations.Files()
}
