package wiring

import (
	"context"
	"errors"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/accounting"
	paymentsmodule "github.com/mtjikuzu/civiclevy/internal/payments"
	"github.com/mtjikuzu/civiclevy/internal/store"
	"github.com/mtjikuzu/civiclevy/internal/store/storetest"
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
	if routes := paymentOrderRoutes(new(store.Store), new(store.Store), pack, c, registry); len(routes) != 6 {
		t.Fatalf("payment order routes = %d, want 6", len(routes))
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

func TestPaymentsEnvelopeAcceptsPlanCompleted(t *testing.T) {
	t.Parallel()
	raw := []byte(`{"specversion":"1.0","id":"event-plan-completed","source":"urn:civiclevy:payments",
		"type":"io.civiclevy.payments.plan_completed","subject":"PLAN-1",
		"sequence":1,"time":"2027-02-01T00:00:00Z","data":{"schema_id":"PlanCompleted","schema_version":1}}`)
	got, err := decodePaymentEnvelope(raw)
	if err != nil || got.PayloadError != nil || got.Action != paymentsmodule.PlanCompletedAction {
		t.Fatalf("decode = %+v, err=%v", got, err)
	}
}

func TestPaymentsEnvelopeAcceptsPlanWatchEvents(t *testing.T) {
	t.Parallel()
	cases := []struct {
		action, schema string
	}{
		{paymentsmodule.PlanInstalmentReminderAction, paymentsmodule.SchemaPlanInstalmentReminder},
		{paymentsmodule.PlanInGraceAction, paymentsmodule.SchemaPlanInGrace},
		{paymentsmodule.PlanReducedAction, paymentsmodule.SchemaPlanReduced},
		{paymentsmodule.PlanDefaultedAction, paymentsmodule.SchemaPlanDefaulted},
	}
	for _, tc := range cases {
		t.Run(tc.action, func(t *testing.T) {
			t.Parallel()
			raw := []byte(`{"specversion":"1.0","id":"event-1","source":"urn:civiclevy:payments",` +
				`"type":"io.civiclevy.payments.` + tc.action + `","subject":"PLAN-1",` +
				`"sequence":1,"time":"2027-02-01T00:00:00Z",` +
				`"data":{"schema_id":"` + tc.schema + `","schema_version":1}}`)
			got, err := decodePaymentEnvelope(raw)
			if err != nil || got.PayloadError != nil || got.Action != tc.action {
				t.Fatalf("decode = %+v, err=%v", got, err)
			}
		})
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
	if len(got) != 1 || got[0].Number != 1 || got[0].LiabilityReference != "LIA-1" ||
		got[0].State != accounting.PlanInstalmentOpen || got[0].Amount != "100.00" {
		t.Fatalf("converted plan instalments = %+v", got)
	}
	if empty := paymentsPlanInstalments(nil); len(empty) != 0 {
		t.Fatalf("empty plan instalments = %+v", empty)
	}
}

func TestPaymentOrderAccountFactsAdapter(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	var facts paymentOrderAccountFacts
	if _, err := facts.PaymentOrderAccount(ctx, "ACC-1"); !errors.Is(err, context.Canceled) {
		t.Fatalf("cancelled account facts = %v", err)
	}
	if _, err := facts.PaymentOrderAccount(t.Context(), "ACC-1"); !errors.Is(err, accounting.ErrBalanceUnavailable) {
		t.Fatalf("account facts without a store = %v", err)
	}
	_, pack := wiringPack(t)
	base := storetest.MigratedURL(t)
	ledger, err := OpenAccountingStore(t.Context(), base)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(ledger.Close)
	if err := ledger.ApplyRuntimeGrants(t.Context()); err != nil {
		t.Fatal(err)
	}
	var account accounting.TaxpayerAccount
	err = ledger.WithTx(t.Context(), func(ctx context.Context, tx pgx.Tx) error {
		var openErr error
		account, openErr = accounting.FindOrOpenAccount(ctx, tx, pack,
			accounting.AccountKey{Registration: "REG-1", TaxType: "vat", Currency: pack.Currency}, "TP-1")
		return openErr
	})
	if err != nil {
		t.Fatal(err)
	}
	facts = paymentOrderAccountFacts{query: accounting.AccountReferenceQuery{Store: ledger}}
	got, err := facts.PaymentOrderAccount(t.Context(), account.Reference)
	if err != nil || got.AccountReference != account.Reference ||
		got.RegistrationReference != "REG-1" || got.TaxpayerReference != "TP-1" ||
		got.TaxType != "vat" || got.Currency != pack.Currency {
		t.Fatalf("account fact = %+v, %v", got, err)
	}
}
