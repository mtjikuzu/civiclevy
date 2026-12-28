package migrations_test

import (
	"testing"

	"github.com/mtjikuzu/civiclevy/internal/payments/migrations"
	"github.com/mtjikuzu/civiclevy/internal/store/storetest"
)

func TestPaymentsMigrationsFromEmpty(t *testing.T) {
	t.Parallel()
	storetest.FreshModuleURL(t, migrations.Schema, migrations.Files())
}
