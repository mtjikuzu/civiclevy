package api

import (
	"encoding/json"
	"reflect"
	"slices"
	"testing"
	"time"

	"github.com/mtjikuzu/civiclevy/internal/accounting"
	simulated "github.com/mtjikuzu/civiclevy/internal/simulated/accounting"
	"github.com/mtjikuzu/civiclevy/internal/simulated/payments"
)

func TestAccountingPaymentsCatalogue(t *testing.T) {
	t.Parallel()
	spec := readEventCatalogue(t, accountingCatalogue)
	assertSchema(t, spec, accounting.SchemaPaymentCleared, reflect.TypeFor[accounting.PaymentCleared](), nil, true)
	assertSchema(t, spec, "PaymentTarget", reflect.TypeFor[accounting.PaymentTarget](), nil, true)
	assertSchema(t, spec, accounting.SchemaInstructionRefused, reflect.TypeFor[accounting.InstructionRefused](), nil, true)
	httpSpec, _ := validateDocument(t)
	assertSchema(t, httpSpec, "SimulatedPaymentMessage", reflect.TypeFor[payments.Message](), nil, true)
	assertSchema(t, httpSpec, "PaymentTarget", reflect.TypeFor[payments.Target](), nil, true)
	for _, tc := range []struct{ channel, direction, source, action, schema string }{
		{payments.SourceName, "receive", payments.Source, payments.ActionPaymentCleared, payments.SchemaPaymentCleared},
		{"instructions", "send", simulated.Source, simulated.ActionInstructionRefused, simulated.SchemaInstructionRefused},
	} {
		link := "#/channels/" + tc.channel
		op := contractObject(t, spec, "#/operations/"+tc.channel)
		if op["action"] != tc.direction || asMap(t, op["channel"])["$ref"] != link || contractObject(t, spec, link)["x-source"] != tc.source {
			t.Errorf("incorrect channel for %s", tc.action)
		}
		ref := link + "/messages/" + tc.action
		message := contractObject(t, spec, ref)
		if !slices.Equal(stringList(t, asMap(t, spec["x-catalogue"])[tc.action]), []string{ref}) ||
			!slices.Equal(stringList(t, message["x-actions"]), []string{tc.action}) ||
			asMap(t, message["payload"])["$ref"] != "#/components/schemas/"+tc.schema {
			t.Errorf("incorrect catalogue entry for %s", tc.action)
		}
	}
}

func TestPaymentsEvidenceAndRefusalFixtures(t *testing.T) {
	t.Parallel()
	payment, issues := payments.BuildPaymentCleared(payments.Message{Message: payments.ActionPaymentCleared, Evidence: payments.Evidence{
		PaymentReference: "PAY-12", Amount: "125.2", Currency: "example", ValueDate: "2026-12-12", Channel: "bank_transfer", BankAccount: "BANK-1",
		Target: &payments.Target{RegistrationReference: "CLREG-0000000000000001", TaxType: "vat", LiabilityReference: "LIA-1", PlanReference: "PLAN-2", Purpose: "instalment"},
	}}, 2)
	if len(issues) != 0 {
		t.Fatal(issues)
	}
	raw, err := json.Marshal(payment)
	if err != nil {
		t.Fatal(err)
	}
	parsed, err := accounting.ReadPaymentCleared(raw)
	if err != nil {
		t.Fatal(err)
	}
	checkAccountingFixture(t, "payments", payments.ActionPaymentCleared, map[string]any{"builder": payment, "parser": parsed})

	refusal, err := accounting.BuildInstructionRefused(payments.Source, payments.ActionPaymentCleared, payment.PaymentReference, "instruction_reference_conflict")
	if err != nil {
		t.Fatal(err)
	}
	event, err := simulated.NewEvent("evt-refused", simulated.ActionInstructionRefused, payment.PaymentReference, 0, 1, time.Date(2026, 12, 12, 12, 0, 0, 0, time.UTC), refusal)
	if err != nil {
		t.Fatal(err)
	}
	checkAccountingFixture(t, "payments", event.Action(), map[string]any{"builder": refusal, "outbox": event.Data})
}
