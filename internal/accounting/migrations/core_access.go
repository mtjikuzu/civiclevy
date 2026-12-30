package migrations

import _ "embed"

// CoreAccess installs Accounting's runtime privileges on core and the bank
// line sequence after the module migrations have run.
//
//go:embed core_access.txt
var CoreAccess string
