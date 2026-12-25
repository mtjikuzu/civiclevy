// Package enforcement holds the simulated Enforcement receiver and its source.
package enforcement

import (
	"embed"
	"fmt"
	"io/fs"
)

// Schema and role names shared by the enforcement store and its migrations.
const (
	// Schema is the PostgreSQL schema owned by the simulated Enforcement receiver.
	Schema = "enforcement"
	// RuntimeRole is the least-privileged role enforcement connections use.
	RuntimeRole = "civiclevy_enforcement_runtime"
	// VersionTable is enforcement's own goose version table inside its schema.
	VersionTable = "enforcement.goose_db_version"
)

//go:embed migrations/*.sql
var embeddedMigrations embed.FS

// migrationsFS is the embedded enforcement migration set rooted at migrations.
var migrationsFS = func() fs.FS {
	sub, err := fs.Sub(embeddedMigrations, "migrations")
	if err != nil {
		panic(fmt.Sprintf("sub embedded enforcement migrations: %v", err))
	}
	return sub
}()

// Migrations returns enforcement's embedded migration set, rooted at the SQL files.
func Migrations() fs.FS {
	return migrationsFS
}
