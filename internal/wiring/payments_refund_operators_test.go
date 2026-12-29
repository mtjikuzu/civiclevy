package wiring

import (
	"testing"
	"time"

	"github.com/mtjikuzu/civiclevy/internal/clock"
	"github.com/mtjikuzu/civiclevy/internal/store"
	"github.com/mtjikuzu/civiclevy/internal/testpack"
)

func TestRefundOperatorRoutesWiring(t *testing.T) {
	t.Parallel()
	c := clock.NewFixedClock(time.Date(2026, 12, 15, 12, 0, 0, 0, time.UTC))
	pack, err := testpack.Default(c)
	if err != nil {
		t.Fatal(err)
	}
	if routes := refundOperatorRoutes(nil, pack, c); routes != nil {
		t.Fatalf("nil store routes = %v", routes)
	}
	if routes := refundOperatorRoutes(new(store.Store), nil, c); routes != nil {
		t.Fatalf("nil pack routes = %v", routes)
	}
	if routes := refundOperatorRoutes(new(store.Store), pack, nil); routes != nil {
		t.Fatalf("nil clock routes = %v", routes)
	}
	if routes := refundOperatorRoutes(new(store.Store), pack, c); len(routes) != 2 {
		t.Fatalf("refund operator routes = %d, want 2", len(routes))
	}
}
