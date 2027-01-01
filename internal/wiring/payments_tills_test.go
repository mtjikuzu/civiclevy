package wiring

import (
	"testing"
	"time"

	"github.com/mtjikuzu/civiclevy/internal/clock"
	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/store"
	"github.com/mtjikuzu/civiclevy/internal/testpack"
)

func TestTillRoutesWiring(t *testing.T) {
	t.Parallel()
	c := clock.NewFixedClock(time.Date(2026, 12, 15, 12, 0, 0, 0, time.UTC))
	pack, err := testpack.Default(c)
	if err != nil {
		t.Fatal(err)
	}
	enableCashOffice(pack)
	if routes := tillRoutes(nil, pack, c); routes != nil {
		t.Fatalf("nil store routes = %v", routes)
	}
	if routes := tillRoutes(new(store.Store), nil, c); routes != nil {
		t.Fatalf("nil pack routes = %v", routes)
	}
	if routes := tillRoutes(new(store.Store), pack, nil); routes != nil {
		t.Fatalf("nil clock routes = %v", routes)
	}
	if routes := tillRoutes(new(store.Store), pack, c); len(routes) != 8 {
		t.Fatalf("till routes = %d, want 8", len(routes))
	}
	if routes := tillRoutes(new(store.Store), &countrypack.Pack{}, c); routes != nil {
		t.Fatalf("empty pack till routes = %v, want none while the cash office is disabled", routes)
	}
	pack.Payments.CashOffice.Enabled = false
	if routes := tillRoutes(new(store.Store), pack, c); routes != nil {
		t.Fatalf("disabled cash office till routes = %v, want none", routes)
	}
}
