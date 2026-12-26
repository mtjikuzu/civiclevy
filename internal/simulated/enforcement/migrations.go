// Package enforcement holds the simulated Enforcement receiver and its source.
package enforcement

import (
	"io/fs"

	"github.com/mtjikuzu/civiclevy/internal/simulated/enforcement/migrations"
)

// Schema and role names shared by the enforcement store and its migrations.
const (
	// Schema is the PostgreSQL schema owned by the simulated Enforcement receiver.
	Schema = migrations.Schema
	// RuntimeRole is the least-privileged role enforcement connections use.
	RuntimeRole = "civiclevy_enforcement_runtime"
	// VersionTable is enforcement's own goose version table inside its schema.
	VersionTable = "enforcement.goose_db_version"
)

// Migrations returns enforcement's embedded migration set, rooted at the SQL files.
func Migrations() fs.FS {
	return migrations.Files()
}
