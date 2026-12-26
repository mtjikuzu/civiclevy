package migrations_test

import (
	"testing"

	"github.com/mtjikuzu/civiclevy/internal/simulated/enforcement/migrations"
	"github.com/mtjikuzu/civiclevy/internal/store/storetest"
)

func TestEnforcementMigrationsFromEmpty(t *testing.T) {
	t.Parallel()
	storetest.FreshModuleURL(t, migrations.Schema, migrations.Files())
}
