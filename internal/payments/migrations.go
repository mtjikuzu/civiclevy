// Package payments owns the Payments schema and its migrations.
package payments

import (
	"io/fs"

	"github.com/mtjikuzu/civiclevy/internal/payments/migrations"
)

// Schema and role names shared by the payments store and its migrations.
const (
	// Schema is the PostgreSQL schema owned by Payments.
	Schema = migrations.Schema
	// RuntimeRole is the least-privileged role payments service connections use.
	RuntimeRole = "civiclevy_payments_runtime"
	// VersionTable is payments' own goose version table inside its schema.
	VersionTable = "payments.goose_db_version"
)

// Migrations returns payments' embedded migration set, rooted at the SQL files.
func Migrations() fs.FS {
	return migrations.Files()
}
