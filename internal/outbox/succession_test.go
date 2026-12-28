package outbox

import (
	"testing"

	"github.com/mtjikuzu/civiclevy/internal/store/storetest"
)

func TestSuccessionDebtReplayCreatesOneComplianceAlert(t *testing.T) {
	t.Parallel()
	db := storetest.NewRegistry(t)
	for range 2 {
		if err := AppendSuccessionDebt(t.Context(), db, "purchase-1", "taxpayer-1", "req-1", outboxTime); err != nil {
			t.Fatal(err)
		}
	}
	var n int
	err := db.QueryRow(t.Context(), `SELECT count(*) FROM domain_events_outbox
 WHERE data->>'destination'='compliance' AND data->>'case_reference'='purchase-1'
 AND data->>'taxpayer_reference'='taxpayer-1'`).Scan(&n)
	if err != nil || n != 1 {
		t.Fatalf("alerts = %d, error = %v", n, err)
	}
}
