// Package filing owns CivicLevy Filing and Returns: obligations, returns,
// assessments, liability handoff, requests and non-filer work.
package filing

import (
	"embed"
	"fmt"
	"io/fs"
)

// Schema and role names shared by the Filing store and its migrations.
const (
	// Schema is the PostgreSQL schema owned by Filing.
	Schema = "filing"
	// RuntimeRole is the least-privileged role Filing service connections use.
	RuntimeRole = "civiclevy_filing_runtime"
	// VersionTable is Filing's own goose version table inside its schema.
	VersionTable = "filing.goose_db_version"
)

//go:embed migrations/*.sql
var embeddedMigrations embed.FS

// migrationsFS is the embedded Filing migration set rooted at migrations.
var migrationsFS = func() fs.FS {
	sub, err := fs.Sub(embeddedMigrations, "migrations")
	if err != nil {
		panic(fmt.Sprintf("sub embedded filing migrations: %v", err))
	}
	return sub
}()

// Migrations returns Filing's embedded migration set, rooted at the SQL files.
func Migrations() fs.FS {
	return migrationsFS
}
