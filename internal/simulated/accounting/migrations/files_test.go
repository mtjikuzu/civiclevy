package migrations_test

import (
	"testing"

	"github.com/mtjikuzu/civiclevy/internal/simulated/accounting/migrations"
	"github.com/mtjikuzu/civiclevy/internal/store/storetest"
)

func TestAccountingMigrationsFromEmpty(t *testing.T) {
	t.Parallel()
	storetest.FreshModuleURL(t, migrations.Schema, migrations.Files())
}
