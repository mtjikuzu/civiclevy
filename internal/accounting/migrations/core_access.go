package migrations

import _ "embed"

// CoreAccess installs Accounting's limited privileges on the shared core
// schema after the module migrations have run.
//
//go:embed core_access.txt
var CoreAccess string
