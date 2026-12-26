package migrations_test

import (
	"testing"

	"github.com/mtjikuzu/civiclevy/internal/simulated/payments/migrations"
	"github.com/mtjikuzu/civiclevy/internal/store/storetest"
)

func TestPaymentsOutboxWithRegistryPrerequisites(t *testing.T) {
	t.Parallel()
	storetest.FreshModuleURL(t, migrations.Schema, migrations.Files())
}
