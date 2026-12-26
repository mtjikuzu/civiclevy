package migrations_test

import (
	"testing"

	"github.com/mtjikuzu/civiclevy/internal/filing/migrations"
	"github.com/mtjikuzu/civiclevy/internal/store/storetest"
)

func TestFilingMigrationsFromEmpty(t *testing.T) {
	t.Parallel()
	storetest.FreshModuleURL(t, migrations.Schema, migrations.Files())
}
