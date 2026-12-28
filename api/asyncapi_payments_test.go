package api

import (
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"testing"
	"time"

	"github.com/mtjikuzu/civiclevy/internal/accounting"
	"github.com/mtjikuzu/civiclevy/internal/accountingcontract"
	"github.com/mtjikuzu/civiclevy/internal/disputecontract"
	"github.com/mtjikuzu/civiclevy/internal/domain"
	"github.com/mtjikuzu/civiclevy/internal/paymentcontract"
	"github.com/mtjikuzu/civiclevy/internal/simulated/payments"
)

const (
	refundRef = "REF-2"
	planRef   = "PLAN-1"
)

type paymentMessage struct {
	channel, direction, source, action, schema string
}

func TestAccountingPaymentsCatalogue(t *testing.T) {
	t.Parallel()
	spec := readEventCatalogue(t, accountingCatalogue)
	assertSchema(t, spec, accounting.SchemaPaymentCleared, reflect.TypeFor[accounting.PaymentCleared](), nil, true)
	assertSchema(t, spec, "PaymentTarget", reflect.TypeFor[accounting.PaymentTarget](), nil, true)
	assertSchema(t, spec, accounting.SchemaInstructionRefused, reflect.TypeFor[accounting.InstructionRefused](), nil, true)
	assertSchema(t, spec, "PaymentAllocation", reflect.TypeFor[accounting.PaymentAllocation](), nil, true)
	httpSpec, _ := validateDocument(t)
	assertSchema(t, httpSpec, "SimulatedPaymentMessage", reflect.TypeFor[payments.Message](), nil, true)
	assertSchema(t, httpSpec, "PaymentTarget", reflect.TypeFor[payments.Target](), nil, true)
	messages := []paymentMessage{
		{payments.SourceName, "receive", payments.Source, payments.ActionPaymentCleared, payments.SchemaPaymentCleared},
		{"instructions", "send", accountingcontract.Source, accountingcontract.ActionInstructionRefused, accountingcontract.SchemaInstructionRefused},
	}
	for _, action := range []string{disputecontract.Placed, disputecontract.Lifted} {
		schema := disputecontract.Schema(action)
		messages = append(messages, paymentMessage{"audit", "receive", disputecontract.Source, action, schema})
		assertPaymentSchema(t, spec, schema, disputecontract.Payload{})
	}
	for action, def := range paymentcontract.Instructions() {
		messages = append(messages, paymentMessage{"payment_instructions", "receive", payments.Source, action, def.Schema})
		assertPaymentSchema(t, spec, def.Schema, def.New())
		assertPaymentVariant(t, schemaMap(t, httpSpec, "SimulatedPaymentsRequest"), "Simulated"+def.Schema)
		if message := contractObject(t, httpSpec, "#/components/schemas/Simulated"+def.Schema+"/properties/message"); message["const"] != action {
			t.Errorf("HTTP request for %s selects %v", def.Schema, message["const"])
		}
	}
	assertPaymentSchema(t, spec, "RefundInterestDueV2", paymentcontract.RefundInterestDueV2{})
	assertSchema(t, spec, "RefundInterestInterval", reflect.TypeFor[paymentcontract.RefundInterestInterval](), nil, true)
	for action, reply := range paymentReplies() {
		schema := reply.Schema().SchemaID
		messages = append(messages, paymentMessage{"instructions", "send", accountingcontract.Source, action, schema})
		assertPaymentSchema(t, spec, schema, reply)
		assertPaymentVariant(t, contractObject(t, spec, "#/components/schemas/Event/properties/data"), schema)
	}
	assertSchema(t, spec, "LiabilityAmount", reflect.TypeFor[paymentcontract.LiabilityAmount](), nil, true)
	assertSchema(t, spec, "PlanInstalment", reflect.TypeFor[paymentcontract.Instalment](), nil, true)
	for _, tc := range messages {
		link := "#/channels/" + tc.channel
		op := contractObject(t, spec, "#/operations/"+tc.channel)
		if op["action"] != tc.direction || asMap(t, op["channel"])["$ref"] != link || contractObject(t, spec, link)["x-source"] != tc.source {
			t.Errorf("incorrect channel for %s", tc.action)
		}
		ref := link + "/messages/" + tc.action
		message := contractObject(t, spec, ref)
		wantPayload := []string{"#/components/schemas/" + tc.schema}
		if tc.action == "refund_interest_due" {
			wantPayload = append(wantPayload, "#/components/schemas/RefundInterestDueV2")
		}
		if !slices.Equal(stringList(t, asMap(t, spec["x-catalogue"])[tc.action]), []string{ref}) ||
			!slices.Equal(stringList(t, message["x-actions"]), []string{tc.action}) ||
			!slices.Equal(messagePayloadRefs(t, message), wantPayload) {
			t.Errorf("incorrect catalogue entry for %s", tc.action)
		}
	}
}

func TestRefundInterestDatedMessageMatchesCatalogue(t *testing.T) {
	t.Parallel()
	raw, err := os.ReadFile(filepath.Join("testdata", "payments", "refund_interest_due_v2.json"))
	if err != nil {
		t.Fatal(err)
	}
	parsed, err := accounting.ReadPaymentInstruction(payments.Source, "refund_interest_due", raw)
	if err != nil {
		t.Fatal(err)
	}
	due, ok := parsed.(*paymentcontract.RefundInterestDueV2)
	if !ok || due.Subject() != refundRef || due.SchemaVersion != 2 || len(due.Intervals) != 1 ||
		due.Intervals[0] != (paymentcontract.RefundInterestInterval{From: "2026-02-06", To: "2026-02-10"}) {
		t.Fatalf("dated instruction = %T %+v", parsed, parsed)
	}
	spec := readEventCatalogue(t, accountingCatalogue)
	schema := schemaMap(t, spec, "RefundInterestDueV2")
	for _, failure := range validateValueAgainstSchema(spec, schema, normalizeJSON(t, json.RawMessage(raw)), "refund_interest_due", 0) {
		t.Error(failure)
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
	event, err := accountingcontract.NewEvent("evt-refused", accountingcontract.ActionInstructionRefused, payment.PaymentReference, 0, 1, time.Date(2026, 12, 12, 12, 0, 0, 0, time.UTC), refusal)
	if err != nil {
		t.Fatal(err)
	}
	checkAccountingFixture(t, "payments", event.Action(), map[string]any{"builder": refusal, "outbox": event.Data})
}

func messagePayloadRefs(t *testing.T, message map[string]any) []string {
	t.Helper()
	payload := asMap(t, message["payload"])
	if ref, ok := payload["$ref"].(string); ok {
		return []string{ref}
	}
	var refs []string
	for _, variant := range asSlice(t, payload["oneOf"]) {
		refs = append(refs, asString(t, asMap(t, variant)["$ref"]))
	}
	return refs
}

func assertPaymentVariant(t *testing.T, union map[string]any, schema string) {
	t.Helper()
	for _, variant := range asSlice(t, union["oneOf"]) {
		if asMap(t, variant)["$ref"] == "#/components/schemas/"+schema {
			return
		}
	}
	t.Errorf("missing payload variant %s", schema)
}

func assertPaymentSchema(t *testing.T, spec map[string]any, name string, payload any) {
	t.Helper()
	typ := reflect.TypeOf(payload)
	// All these contracts require the two markers, including when the
	// shared PayloadSchema omits them for legacy messages elsewhere.
	required := append(requiredJSONFields(typ), "schema_id", "schema_version")
	assertSchema(t, spec, name, typ, required, false)
}

func TestPaymentsInstructionsReachAccounting(t *testing.T) {
	t.Parallel()
	const referenceOnly = `"refund_reference":"REF-2"`
	httpSpec, _ := validateDocument(t)
	for _, tc := range []struct{ action, subject, fields string }{
		{"refund_reservation_requested", refundRef, `"refund_reference":"REF-2","account_reference":"ACC-1","amount":"25.5"`},
		{"refund_reservation_reduced", refundRef, `"refund_reference":"REF-2","amount":"25.5"`},
		{"refund_cancelled", refundRef, referenceOnly},
		{"refund_hold_released", "CR-1", `"credit_reference":"CR-1"`},
		{"refund_approved", refundRef, `"refund_reference":"REF-2","amount":"25.50"`},
		{"refund_disbursed", refundRef, `"refund_reference":"REF-2","amount":"15.5","bank_account":"BANK-2"`},
		{"refund_failed", refundRef, referenceOnly},
		{"refund_recalled", refundRef, referenceOnly},
		{"refund_interest_due", refundRef, `"refund_reference":"REF-2","days_of_delay":30`},
		{"tourist_refund_paid", "CLM-3", `"claim_reference":"CLM-3","amount":"24","bank_account":"BANK-2"`},
		{"payment_problem_reported", "PAY-12", `"payment_reference":"PAY-12","class":"dishonoured","source_party":"taxpayer"`},
		{"plan_activated", planRef, `"plan_reference":"PLAN-1","account_reference":"ACC-1",
			"covered_liabilities":[{"liability_reference":"LIA-1","amount":"20"},{"liability_reference":"LIA-2","amount":"30.5"}],
			"instalments":[{"number":1,"due_date":"2027-01-01","capital":"10","interest":"0"},
				{"number":2,"due_date":"2027-02-01","capital":"40.50","interest":"1.23"}]`},
		{"plan_terminated", planRef, `"plan_reference":"PLAN-1","penalty":"1.25"`},
	} {
		request := json.RawMessage(`{"message":"` + tc.action + `",` + tc.fields + `}`)
		built, issues, err := payments.BuildMessage(request, 2)
		if err != nil || len(issues) > 0 || built.Subject != tc.subject || built.EventType != "io.civiclevy.payments."+tc.action {
			t.Fatalf("%s: built=%+v issues=%v err=%v", tc.action, built, issues, err)
		}
		raw, err := json.Marshal(built.Payload)
		if err != nil {
			t.Fatal(err)
		}
		parsed, err := accounting.ReadPaymentInstruction(payments.Source, tc.action, raw)
		if err != nil {
			t.Fatalf("%s parser: %v", tc.action, err)
		}
		checkAccountingFixture(t, payments.SourceName, tc.action, map[string]any{"sender": built.Payload, "parser": parsed})
		schema := schemaMap(t, httpSpec, "Simulated"+parsed.Marker().SchemaID)
		for _, failure := range validateValueAgainstSchema(httpSpec, schema, normalizeJSON(t, request), tc.action, 0) {
			t.Error(failure)
		}
	}
}

func paymentReplies() map[string]accountingcontract.Payload {
	header := func(id string) accounting.PaymentReply {
		return accounting.PaymentReply{PayloadSchema: domain.VersionOne(id)}
	}
	return map[string]accountingcontract.Payload{
		"payment_held_in_suspense": accounting.PaymentHeldInSuspense{PaymentReply: header("PaymentHeldInSuspense"), PaymentReference: "PAY-12", SuspenseReference: "SUS-1"},
		"payment_allocated":        accounting.PaymentAllocated{PaymentReply: header("PaymentAllocated"), PaymentReference: "PAY-12", AccountReference: "ACC-1", Allocations: []accounting.PaymentAllocation{{LiabilityReference: "LIA-1", Component: "TAXLB", Amount: "25.50"}}, UnspentCredit: "0.00", JournalReference: "JRN-2"},
		"payment_reversed":         accounting.PaymentReversed{PaymentReply: header("PaymentReversed"), PaymentReference: "PAY-12", Class: "dishonoured", PenaltyAmount: "0.00", JournalReference: "JRN-2"},
		"instruction_applied":      accounting.InstructionApplied{PaymentReply: header("InstructionApplied"), Message: "refund_cancelled", Reference: refundRef, Subject: refundRef},
		"payment_problem_closed":   accounting.PaymentProblemClosed{PaymentReply: header("PaymentProblemClosed"), PaymentReference: "PAY-12", ProblemReference: "PP-7", Outcome: "no_reversal"},
		"suspense_cleared":         accounting.SuspenseCleared{PaymentReply: header("SuspenseCleared"), SuspenseReference: "SUS-1", AccountReference: "ACC-1", JournalReference: "JRN-2"},
		"refund_reserved":          accounting.RefundReserved{PaymentReply: header("RefundReserved"), RefundReference: refundRef, AccountReference: "ACC-1", Amount: "25.50"},
		"refund_ready":             accounting.RefundReady{PaymentReply: header("RefundReady"), RefundReference: refundRef, SetOffs: []paymentcontract.LiabilityAmount{{LiabilityReference: "LIA-7", Amount: "10.00"}}, NetResidual: "15.50", VoucherNumber: "26RP000001"},
		"refund_interest_credited": accounting.RefundInterestCredited{PaymentReply: header("RefundInterestCredited"), RefundReference: refundRef, DaysOfDelay: 30, InterestCredited: "24.66", Payable: "3024.66"},
		"refund_settled":           accounting.RefundJournal{PaymentReply: header("RefundSettled"), RefundReference: refundRef, JournalReference: "JRN-2"},
		"refund_returned":          accounting.RefundJournal{PaymentReply: header("RefundReturned"), RefundReference: refundRef, JournalReference: "JRN-3"},
		"plan_booked":              accounting.PlanBooked{PaymentReply: header("PlanBooked"), PlanReference: planRef, InstalmentLiabilityReferences: []string{"LIA-3", "LIA-4"}},
		"plan_settled":             accounting.PlanJournal{PaymentReply: header("PlanSettled"), PlanReference: planRef, JournalReference: "JRN-4", AcceleratedAmount: "0.00"},
		"plan_unwound":             accounting.PlanJournal{PaymentReply: header("PlanUnwound"), PlanReference: planRef, JournalReference: "JRN-5", AcceleratedAmount: "40.50"},
	}
}

func TestPaymentsReplyFixtures(t *testing.T) {
	t.Parallel()
	for action, reply := range paymentReplies() {
		event, err := accountingcontract.NewEvent("evt-"+action, action, "subject", 0, 1, time.Unix(1, 0), reply)
		if err != nil {
			t.Fatal(err)
		}
		checkAccountingFixture(t, payments.SourceName, event.Action(), map[string]any{"reply": reply, "outbox": event.Data})
	}
}
