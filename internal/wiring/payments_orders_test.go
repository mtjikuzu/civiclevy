package wiring

import (
	"testing"

	paymentsmodule "github.com/mtjikuzu/civiclevy/internal/payments"
	"github.com/mtjikuzu/civiclevy/internal/store"
)

func TestPaymentOrderRoutesWiring(t *testing.T) {
	t.Parallel()
	c, pack := wiringPack(t)
	registry := NewRegistryFacts(&fakeRegistryFactsSource{})
	if routes := paymentOrderRoutes(nil, pack, c, registry); routes != nil {
		t.Fatalf("nil store routes = %v", routes)
	}
	if routes := paymentOrderRoutes(new(store.Store), nil, c, registry); routes != nil {
		t.Fatalf("nil pack routes = %v", routes)
	}
	if routes := paymentOrderRoutes(new(store.Store), pack, nil, registry); routes != nil {
		t.Fatalf("nil clock routes = %v", routes)
	}
	if routes := paymentOrderRoutes(new(store.Store), pack, c, nil); routes != nil {
		t.Fatalf("nil registry routes = %v", routes)
	}
	if routes := paymentOrderRoutes(new(store.Store), pack, c, registry); len(routes) != 2 {
		t.Fatalf("payment order routes = %d, want 2", len(routes))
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
