// Package accounting holds the simulated Accounting receiver.
package accounting

import (
	"embed"
	"fmt"
	"io/fs"
)

// Schema and role names shared by the accounting store and its migrations.
const (
	// Schema is the PostgreSQL schema owned by the simulated receiver.
	Schema = "accounting"
	// RuntimeRole is the least-privileged role accounting service connections use.
	RuntimeRole = "civiclevy_accounting_runtime"
	// VersionTable is accounting's own goose version table inside its schema.
	VersionTable = "accounting.goose_db_version"
)

//go:embed migrations/*.sql
var embeddedMigrations embed.FS

// migrationsFS is the embedded accounting migration set rooted at migrations.
var migrationsFS = func() fs.FS {
	sub, err := fs.Sub(embeddedMigrations, "migrations")
	if err != nil {
		panic(fmt.Sprintf("sub embedded accounting migrations: %v", err))
	}
	return sub
}()

// Migrations returns accounting's embedded migration set, rooted at the SQL files.
func Migrations() fs.FS {
	return migrationsFS
}
