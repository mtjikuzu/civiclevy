// Package accounting holds the simulated Accounting receiver.
package accounting

import (
	"io/fs"

	"github.com/mtjikuzu/civiclevy/internal/simulated/accounting/migrations"
)

// Schema and role names shared by the accounting store and its migrations.
const (
	// Schema is the PostgreSQL schema owned by the simulated receiver.
	Schema = migrations.Schema
	// RuntimeRole is the least-privileged role accounting service connections use.
	RuntimeRole = "civiclevy_accounting_runtime"
	// VersionTable is accounting's own goose version table inside its schema.
	VersionTable = "accounting.goose_db_version"
)

// Migrations returns accounting's embedded migration set, rooted at the SQL files.
func Migrations() fs.FS {
	return migrations.Files()
}
