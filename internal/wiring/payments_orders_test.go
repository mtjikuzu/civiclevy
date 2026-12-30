package wiring

import (
	"context"
	"errors"
	"testing"

	"github.com/mtjikuzu/civiclevy/internal/accounting"
	paymentsmodule "github.com/mtjikuzu/civiclevy/internal/payments"
	"github.com/mtjikuzu/civiclevy/internal/store"
)

func TestPaymentOrderRoutesWiring(t *testing.T) {
	t.Parallel()
	c, pack := wiringPack(t)
	registry := NewRegistryFacts(&fakeRegistryFactsSource{})
	if routes := paymentOrderRoutes(nil, nil, pack, c, registry); routes != nil {
		t.Fatalf("nil store routes = %v", routes)
	}
	if routes := paymentOrderRoutes(new(store.Store), nil, nil, c, registry); routes != nil {
		t.Fatalf("nil pack routes = %v", routes)
	}
	if routes := paymentOrderRoutes(new(store.Store), nil, pack, nil, registry); routes != nil {
		t.Fatalf("nil clock routes = %v", routes)
	}
	if routes := paymentOrderRoutes(new(store.Store), nil, pack, c, nil); routes != nil {
		t.Fatalf("nil registry routes = %v", routes)
	}
	if routes := paymentOrderRoutes(new(store.Store), new(store.Store), pack, c, registry); len(routes) != 3 {
		t.Fatalf("payment order routes = %d, want 3", len(routes))
	}
}

func TestPaymentReferenceRoutesWiring(t *testing.T) {
	t.Parallel()
	c, pack := wiringPack(t)
	registry := NewRegistryFacts(&fakeRegistryFactsSource{})
	if routes := paymentReferenceRoutes(nil, pack, c, registry); routes != nil {
		t.Fatalf("nil store routes = %v", routes)
	}
	if routes := paymentReferenceRoutes(new(store.Store), nil, c, registry); routes != nil {
		t.Fatalf("nil pack routes = %v", routes)
	}
	if routes := paymentReferenceRoutes(new(store.Store), pack, nil, registry); routes != nil {
		t.Fatalf("nil clock routes = %v", routes)
	}
	if routes := paymentReferenceRoutes(new(store.Store), pack, c, nil); routes != nil {
		t.Fatalf("nil registry routes = %v", routes)
	}
	if routes := paymentReferenceRoutes(new(store.Store), pack, c, registry); len(routes) != 1 {
		t.Fatalf("payment reference routes = %d, want 1", len(routes))
	}
}

func TestPaymentsEnvelopeAcceptsPaymentOrderIssued(t *testing.T) {
	t.Parallel()
	raw := []byte(`{"specversion":"1.0","id":"event-1","source":"urn:civiclevy:payments",
		"type":"io.civiclevy.payments.payment_order_issued","subject":"RF61EXV00017",
		"sequence":1,"time":"2027-02-01T00:00:00Z","data":{"schema_id":"PaymentOrderIssued","schema_version":1}}`)
	got, err := decodePaymentEnvelope(raw)
	if err != nil || got.PayloadError != nil || got.Action != paymentsmodule.PaymentOrderIssuedAction {
		t.Fatalf("decode = %+v, err=%v", got, err)
	}
}

func TestPaymentOrderPlanFactsAdapter(t *testing.T) {
	t.Parallel()
	facts := paymentOrderPlanFacts{}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := facts.PlanInstalments(ctx, "PLAN-1"); !errors.Is(err, context.Canceled) {
		t.Fatalf("cancelled plan facts = %v", err)
	}
	if _, err := facts.PlanInstalments(t.Context(), "PLAN-1"); err == nil {
		t.Fatal("plan facts without a store succeeded")
	}
	got := paymentsPlanInstalments([]accounting.PlanInstalment{{
		Number: 1, LiabilityReference: "LIA-1", DueDate: "2026-04-01",
		Amount: "100.00", State: accounting.PlanInstalmentOpen,
	}})
	if len(got) != 1 || got[0].LiabilityReference != "LIA-1" ||
		got[0].State != accounting.PlanInstalmentOpen || got[0].Amount != "100.00" {
		t.Fatalf("converted plan instalments = %+v", got)
	}
	if empty := paymentsPlanInstalments(nil); len(empty) != 0 {
		t.Fatalf("empty plan instalments = %+v", empty)
	}
}
