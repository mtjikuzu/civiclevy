package wiring

import (
	"testing"
	"time"

	"github.com/mtjikuzu/civiclevy/internal/clock"
	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/store"
)

func TestPaymentsReportRoutesRequireDependencies(t *testing.T) {
	t.Parallel()
	if routes := paymentsReportRoutes(nil, nil, nil); routes != nil {
		t.Fatalf("paymentsReportRoutes without store = %v", routes)
	}
	c := clock.NewFixedClock(time.Date(2026, 2, 1, 12, 0, 0, 0, time.UTC))
	pack := &countrypack.Pack{Payments: countrypack.PaymentsPolicy{
		Reports: countrypack.PaymentsReportsPolicy{Kinds: []string{"receipts"}},
	}}
	if routes := paymentsReportRoutes(&store.Store{}, nil, c); routes != nil {
		t.Fatalf("paymentsReportRoutes without pack = %v", routes)
	}
	if routes := paymentsReportRoutes(&store.Store{}, pack, c); len(routes) != 1 {
		t.Fatalf("paymentsReportRoutes = %d routes, want 1", len(routes))
	}
}
