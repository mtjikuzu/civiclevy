package wiring

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/mtjikuzu/civiclevy/internal/clock"
	"github.com/mtjikuzu/civiclevy/internal/registration"
	"github.com/mtjikuzu/civiclevy/internal/store"
)

type holderNamesFactsSource struct {
	*fakeRegistryFactsSource
	names []string
	err   error
}

func (s *holderNamesFactsSource) AccountHolderNamesForService(context.Context, string) ([]string, error) {
	return s.names, s.err
}

func TestRegistryFactsAccountHolderNamesAdapter(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	source := &holderNamesFactsSource{
		fakeRegistryFactsSource: &fakeRegistryFactsSource{},
		names:                   []string{"Ada Lovelace"},
	}
	facts := NewRegistryFacts(source)
	names, err := facts.AccountHolderNames(ctx, "taxpayer-1")
	if err != nil || len(names) != 1 || names[0] != "Ada Lovelace" {
		t.Fatalf("account holder names = %v, %v", names, err)
	}
	withoutNames := NewRegistryFacts(&fakeRegistryFactsSource{})
	if names, err := withoutNames.AccountHolderNames(ctx, "taxpayer-1"); err != nil || names != nil {
		t.Fatalf("missing holder names source = %v, %v", names, err)
	}
	if _, err := facts.AccountHolderNames(ctx, " "); err == nil {
		t.Fatal("blank taxpayer accepted")
	}
	var nilFacts *RegistryFacts
	if _, err := nilFacts.AccountHolderNames(ctx, "taxpayer-1"); err == nil {
		t.Fatal("nil adapter accepted")
	}
	cancelled, cancel := context.WithCancel(ctx)
	cancel()
	if _, err := facts.AccountHolderNames(cancelled, "taxpayer-1"); !errors.Is(err, context.Canceled) {
		t.Fatalf("cancelled lookup = %v", err)
	}
	sentinel := errors.New("holder names failed")
	failing := &holderNamesFactsSource{fakeRegistryFactsSource: &fakeRegistryFactsSource{}, err: sentinel}
	if _, err := NewRegistryFacts(failing).AccountHolderNames(ctx, "taxpayer-1"); !errors.Is(err, sentinel) {
		t.Fatalf("source error = %v", err)
	}
}

func TestPayoutAccountRoutesWiring(t *testing.T) {
	t.Parallel()
	c := clock.NewFixedClock(time.Date(2026, 12, 15, 12, 0, 0, 0, time.UTC))
	registry := NewRegistryFacts(&fakeRegistryFactsSource{})
	stepUp := registration.NewOneTimeStepUpVerifier(nil)
	if routes := payoutAccountRoutes(nil, nil, c, registry, stepUp); routes != nil {
		t.Fatalf("nil store routes = %v", routes)
	}
	if routes := payoutAccountRoutes(new(store.Store), nil, c, registry, stepUp); len(routes) != 4 {
		t.Fatalf("payout routes = %d, want 4", len(routes))
	}
	if routes := payoutAccountRoutes(new(store.Store), nil, nil, registry, stepUp); routes != nil {
		t.Fatalf("nil clock routes = %v", routes)
	}
	if routes := payoutAccountRoutes(new(store.Store), nil, c, nil, stepUp); routes != nil {
		t.Fatalf("nil registry routes = %v", routes)
	}
	if routes := payoutAccountRoutes(new(store.Store), nil, c, registry, nil); routes != nil {
		t.Fatalf("nil step-up routes = %v", routes)
	}
}
