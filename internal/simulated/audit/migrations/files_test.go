package migrations_test

import (
	"testing"

	"github.com/mtjikuzu/civiclevy/internal/simulated/audit/migrations"
	"github.com/mtjikuzu/civiclevy/internal/store/storetest"
)

func TestAuditOutboxWithRegistryPrerequisites(t *testing.T) {
	t.Parallel()
	storetest.FreshModuleURL(t, migrations.Schema, migrations.Files())
}
