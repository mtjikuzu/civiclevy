package wiring

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/mtjikuzu/civiclevy/internal/accounting"
	"github.com/mtjikuzu/civiclevy/internal/store"
)

func TestPaymentHealthRoutesWiring(t *testing.T) {
	t.Parallel()
	c, pack := wiringPack(t)
	lines := &ledgerFactsBacklogStub{}
	if routes := paymentHealthRoutes(nil, pack, c, lines); routes != nil {
		t.Fatalf("nil store routes = %v", routes)
	}
	if routes := paymentHealthRoutes(new(store.Store), nil, c, lines); routes != nil {
		t.Fatalf("nil pack routes = %v", routes)
	}
	if routes := paymentHealthRoutes(new(store.Store), pack, nil, lines); routes != nil {
		t.Fatalf("nil clock routes = %v", routes)
	}
	if routes := paymentHealthRoutes(new(store.Store), pack, c, nil); routes != nil {
		t.Fatalf("nil backlog routes = %v", routes)
	}
	if routes := paymentHealthRoutes(new(store.Store), pack, c, lines); len(routes) != 1 {
		t.Fatalf("payment health routes = %d, want 1", len(routes))
	}
}

type ledgerFactsBacklogStub struct{}

func (*ledgerFactsBacklogStub) OldestLoadedLineAfter(context.Context, string, int64) (time.Time, bool, error) {
	return time.Time{}, false, nil
}

func TestLedgerFactsOldestLoadedLineAfter(t *testing.T) {
	t.Parallel()
	_, pack := wiringPack(t)
	facts := NewLedgerFacts(nil, pack)
	cancelled, cancel := context.WithCancel(t.Context())
	cancel()
	if _, _, err := facts.OldestLoadedLineAfter(cancelled, "collections", 0); !errors.Is(err, context.Canceled) {
		t.Fatalf("cancelled oldest line = %v", err)
	}
	if _, _, err := facts.OldestLoadedLineAfter(t.Context(), "collections", 0); !errors.Is(err, accounting.ErrBalanceUnavailable) {
		t.Fatalf("unavailable oldest line = %v", err)
	}
	_, _, _, accountingStore := openAccountingModuleStores(t)
	live := NewLedgerFacts(accountingStore, pack)
	loaded, found, err := live.OldestLoadedLineAfter(t.Context(), "collections", 0)
	if err != nil || found || !loaded.IsZero() {
		t.Fatalf("empty oldest line = %v/%t, %v", loaded, found, err)
	}
}
