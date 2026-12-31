package api

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/mtjikuzu/civiclevy/internal/accounting"
	"github.com/mtjikuzu/civiclevy/internal/accountingcontract"
	"github.com/mtjikuzu/civiclevy/internal/disputecontract"
	"github.com/mtjikuzu/civiclevy/internal/domain"
	"github.com/mtjikuzu/civiclevy/internal/paymentcontract"
	paymentsmodule "github.com/mtjikuzu/civiclevy/internal/payments"
	"github.com/mtjikuzu/civiclevy/internal/simulated/payments"
)

const (
	refundRef         = "REF-2"
	planRef           = "PLAN-1"
	paymentsCatalogue = "asyncapi-payments.yaml"
)

type paymentMessage struct {
	catalogue, channel, direction, source, action, schema string
}

func TestAsyncAPISourcesHaveOnePaymentsOwner(t *testing.T) {
	t.Parallel()
	files, err := filepath.Glob("asyncapi*.yaml")
	if err != nil {
		t.Fatal(err)
	}
	var owners []string
	for _, file := range files {
		spec := readEventCatalogue(t, file)
		if contractObject(t, spec, "#/components/schemas/Event/properties/source")["const"] == paymentcontract.Source {
			owners = append(owners, file)
		}
	}
	if !slices.Equal(owners, []string{paymentsCatalogue}) {
		t.Fatalf("Payments source owners = %v, want only %s", owners, paymentsCatalogue)
	}
}

func TestPaymentsCatalogueMatchesContract(t *testing.T) {
	t.Parallel()
	paymentSpec := readEventCatalogue(t, paymentsCatalogue)
	accountingSpec := readEventCatalogue(t, accountingCatalogue)
	assertPaymentsDocument(t, paymentSpec)
	httpSpec, _ := validateDocument(t)
	assertSchema(t, httpSpec, "SimulatedPaymentMessage", reflect.TypeFor[paymentcontract.Message](), nil, true)
	assertSchema(t, httpSpec, "PaymentTarget", reflect.TypeFor[paymentcontract.Target](), nil, true)
	messages := paymentCatalogueMessages(t, paymentSpec, accountingSpec, httpSpec)
	assertPaymentCatalogueEntries(t, map[string]map[string]any{
		paymentsCatalogue: paymentSpec, accountingCatalogue: accountingSpec,
	}, messages)
	assertPaymentStaticSchemas(t, paymentSpec, accountingSpec)
}

func assertPaymentsDocument(t *testing.T, spec map[string]any) {
	t.Helper()
	if spec["asyncapi"] != "3.1.0" || asString(t, asMap(t, spec["info"])["title"]) == "" ||
		asString(t, asMap(t, spec["info"])["version"]) == "" {
		t.Fatal("Payments catalogue requires AsyncAPI version and info title and version")
	}
	for name, raw := range contractObject(t, spec, "#/components/schemas") {
		validateSchema(spec, asMap(t, raw), name, 0, map[string]bool{}, t.Errorf)
	}
}

func assertPaymentStaticSchemas(t *testing.T, paymentSpec, accountingSpec map[string]any) {
	t.Helper()
	assertSchema(t, paymentSpec, paymentsmodule.SchemaPayoutAccountChanged, reflect.TypeFor[paymentsmodule.PayoutAccountChanged](), nil, true)
	assertSchema(t, paymentSpec, paymentsmodule.SchemaPayoutAccountRequired, reflect.TypeFor[paymentsmodule.PayoutAccountRequired](), nil, true)
	assertSchema(t, paymentSpec, paymentsmodule.SchemaTouristClaimIssued, reflect.TypeFor[paymentsmodule.TouristClaimIssued](), nil, true)
	assertSchema(t, paymentSpec, paymentsmodule.SchemaTouristClaimPaid, reflect.TypeFor[paymentsmodule.TouristClaimPaid](), nil, true)
	assertSchema(t, paymentSpec, paymentsmodule.SchemaRefundAuditReferred, reflect.TypeFor[paymentsmodule.RefundAuditReferred](), nil, true)
	assertSchema(t, paymentSpec, paymentsmodule.SchemaRefundAuditSampled, reflect.TypeFor[paymentsmodule.RefundAuditSampled](), nil, true)
	assertPaymentSchema(t, paymentSpec, paymentsmodule.SchemaRefundClaimDecided, paymentsmodule.RefundClaimDecided{})
	assertPaymentSchema(t, paymentSpec, paymentsmodule.SchemaRefundSetOffNotified, paymentsmodule.RefundSetOffNotified{})
	assertPaymentSchema(t, paymentSpec, paymentsmodule.SchemaRefundSettledNotified, paymentsmodule.RefundSettledNotified{})
	assertPaymentSchema(t, paymentSpec, paymentsmodule.SchemaRefundReturnedNotified, paymentsmodule.RefundReturnedNotified{})
	assertPaymentSchema(t, paymentSpec, paymentsmodule.SchemaPaymentReturnNotified, paymentsmodule.PaymentReturnNotified{})
	assertPaymentSchema(t, paymentSpec, paymentsmodule.SchemaChequeDishonoured, paymentsmodule.ChequeDishonoured{})
	assertSchema(t, paymentSpec, paymentcontract.SchemaPaymentCleared, reflect.TypeFor[paymentcontract.PaymentCleared](), nil, true)
	assertSchema(t, paymentSpec, "PaymentTarget", reflect.TypeFor[paymentcontract.Target](), nil, true)
	assertPaymentSchema(t, paymentSpec, paymentsmodule.SchemaPaymentOrderIssued, paymentsmodule.PaymentOrderIssued{})
	assertPaymentSchema(t, paymentSpec, paymentsmodule.SchemaPaymentReceipted, paymentsmodule.PaymentReceipted{})
	assertPaymentSchema(t, paymentSpec, paymentsmodule.SchemaPlanApproved, paymentsmodule.PlanApproved{})
	assertPaymentSchema(t, paymentSpec, paymentsmodule.SchemaPlanRejected, paymentsmodule.PlanRejected{})
	assertPaymentSchema(t, paymentSpec, paymentsmodule.SchemaPlanCompleted, paymentsmodule.PlanCompleted{})
	assertPaymentSchema(t, paymentSpec, paymentsmodule.SchemaPlanInstalmentReminder, paymentsmodule.PlanInstalmentReminder{})
	assertPaymentSchema(t, paymentSpec, paymentsmodule.SchemaPlanInGrace, paymentsmodule.PlanInGrace{})
	assertPaymentSchema(t, paymentSpec, paymentsmodule.SchemaPlanReduced, paymentsmodule.PlanReduced{})
	assertPaymentSchema(t, paymentSpec, paymentsmodule.SchemaPlanDefaulted, paymentsmodule.PlanDefaulted{})
	assertPaymentSchema(t, paymentSpec, paymentsmodule.SchemaRefundClaimDecided, paymentsmodule.RefundClaimDecided{})
	assertSchema(t, paymentSpec, accounting.SchemaInstructionRefused, reflect.TypeFor[accounting.InstructionRefused](), nil, true)
	assertSchema(t, paymentSpec, "PaymentAllocation", reflect.TypeFor[accounting.PaymentAllocation](), nil, true)
	assertSchema(t, paymentSpec, "LiabilityAmount", reflect.TypeFor[paymentcontract.LiabilityAmount](), nil, true)
	assertSchema(t, paymentSpec, "PlanInstalment", reflect.TypeFor[paymentcontract.Instalment](), nil, true)
	assertSchema(t, paymentSpec, "RefundInterestInterval", reflect.TypeFor[paymentcontract.RefundInterestInterval](), nil, true)
	if !reflect.DeepEqual(schemaMap(t, paymentSpec, "BalanceAmount"), schemaMap(t, accountingSpec, "BalanceAmount")) {
		t.Error("Payments and Accounting disagree on BalanceAmount")
	}
}

func paymentCatalogueMessages(t *testing.T, paymentSpec, accountingSpec, httpSpec map[string]any) []paymentMessage {
	t.Helper()
	messages := []paymentMessage{
		{paymentsCatalogue, "payments", "send", paymentcontract.Source, paymentsmodule.PayoutAccountChangedAction, paymentsmodule.SchemaPayoutAccountChanged},
		{paymentsCatalogue, "payments", "send", paymentcontract.Source, paymentsmodule.PayoutAccountRequiredAction, paymentsmodule.SchemaPayoutAccountRequired},
		{paymentsCatalogue, "payments", "send", paymentcontract.Source, paymentsmodule.TouristClaimIssuedAction, paymentsmodule.SchemaTouristClaimIssued},
		{paymentsCatalogue, "payments", "send", paymentcontract.Source, paymentsmodule.TouristClaimPaidAction, paymentsmodule.SchemaTouristClaimPaid},
		{paymentsCatalogue, "payments", "send", paymentcontract.Source, paymentsmodule.RefundClaimDecidedAction, paymentsmodule.SchemaRefundClaimDecided},
		{paymentsCatalogue, "payments", "send", paymentcontract.Source, paymentsmodule.RefundSetOffNotifiedAction, paymentsmodule.SchemaRefundSetOffNotified},
		{paymentsCatalogue, "payments", "send", paymentcontract.Source, paymentsmodule.RefundSettledNotifiedAction, paymentsmodule.SchemaRefundSettledNotified},
		{paymentsCatalogue, "payments", "send", paymentcontract.Source, paymentsmodule.RefundReturnedNotifiedAction, paymentsmodule.SchemaRefundReturnedNotified},
		{paymentsCatalogue, "payments", "send", paymentcontract.Source, paymentsmodule.PaymentReturnNotifiedAction, paymentsmodule.SchemaPaymentReturnNotified},
		{paymentsCatalogue, "payments", "send", paymentcontract.Source, paymentsmodule.ChequeDishonouredAction, paymentsmodule.SchemaChequeDishonoured},
		{paymentsCatalogue, "payments", "send", paymentcontract.Source, paymentcontract.ActionPaymentCleared, paymentcontract.SchemaPaymentCleared},
		{paymentsCatalogue, "payments", "send", paymentcontract.Source, paymentsmodule.PaymentReceiptedAction, paymentsmodule.SchemaPaymentReceipted},
		{paymentsCatalogue, "payments", "send", paymentcontract.Source, paymentsmodule.PaymentOrderIssuedAction, paymentsmodule.SchemaPaymentOrderIssued},
		{paymentsCatalogue, "payments", "send", paymentcontract.Source, paymentsmodule.RefundAuditReferredAction, paymentsmodule.SchemaRefundAuditReferred},
		{paymentsCatalogue, "payments", "send", paymentcontract.Source, paymentsmodule.RefundAuditSampledAction, paymentsmodule.SchemaRefundAuditSampled},
		{paymentsCatalogue, "payments", "send", paymentcontract.Source, paymentsmodule.PlanApprovedAction, paymentsmodule.SchemaPlanApproved},
		{paymentsCatalogue, "payments", "send", paymentcontract.Source, paymentsmodule.PlanRejectedAction, paymentsmodule.SchemaPlanRejected},
		{paymentsCatalogue, "payments", "send", paymentcontract.Source, paymentsmodule.PlanCompletedAction, paymentsmodule.SchemaPlanCompleted},
		{paymentsCatalogue, "payments", "send", paymentcontract.Source, paymentsmodule.PlanInstalmentReminderAction, paymentsmodule.SchemaPlanInstalmentReminder},
		{paymentsCatalogue, "payments", "send", paymentcontract.Source, paymentsmodule.PlanInGraceAction, paymentsmodule.SchemaPlanInGrace},
		{paymentsCatalogue, "payments", "send", paymentcontract.Source, paymentsmodule.PlanReducedAction, paymentsmodule.SchemaPlanReduced},
		{paymentsCatalogue, "payments", "send", paymentcontract.Source, paymentsmodule.PlanDefaultedAction, paymentsmodule.SchemaPlanDefaulted},
		{paymentsCatalogue, "payments", "send", paymentcontract.Source, paymentsmodule.RefundClaimDecidedAction, paymentsmodule.SchemaRefundClaimDecided},
		{paymentsCatalogue, "instructions", "receive", accountingcontract.Source, accountingcontract.ActionInstructionRefused, accountingcontract.SchemaInstructionRefused},
	}
	schemas := paymentcontract.Schemas()
	actions := make([]string, 0, len(schemas))
	for action := range schemas {
		actions = append(actions, action)
	}
	slices.Sort(actions)
	for _, action := range actions {
		versions := schemas[action]
		if action == paymentcontract.ActionPaymentCleared {
			assertPaymentContractVersions(t, paymentSpec, versions)
			assertPaymentVariant(t, contractObject(t, paymentSpec, "#/components/schemas/Event/properties/data"), paymentcontract.SchemaPaymentCleared)
			continue
		}
		schema := versions[1].Schema
		messages = append(messages, paymentMessage{paymentsCatalogue, "payment_instructions", "send", paymentcontract.Source, action, schema})
		assertPaymentContractVersions(t, paymentSpec, versions)
		assertPaymentHTTPRequest(t, httpSpec, action, schema)
		assertPaymentVariant(t, contractObject(t, paymentSpec, "#/components/schemas/Event/properties/data"), schema)
	}
	assertPaymentVariant(t, contractObject(t, paymentSpec, "#/components/schemas/Event/properties/data"), "RefundInterestDueV2")
	assertPaymentVariant(t, contractObject(t, paymentSpec, "#/components/schemas/Event/properties/data"), paymentsmodule.SchemaPaymentOrderIssued)
	assertPaymentVariant(t, contractObject(t, paymentSpec, "#/components/schemas/Event/properties/data"), paymentsmodule.SchemaRefundAuditReferred)
	assertPaymentVariant(t, contractObject(t, paymentSpec, "#/components/schemas/Event/properties/data"), paymentsmodule.SchemaRefundAuditSampled)
	assertPaymentVariant(t, contractObject(t, paymentSpec, "#/components/schemas/Event/properties/data"), paymentsmodule.SchemaPlanApproved)
	assertPaymentVariant(t, contractObject(t, paymentSpec, "#/components/schemas/Event/properties/data"), paymentsmodule.SchemaPlanRejected)
	assertPaymentVariant(t, contractObject(t, paymentSpec, "#/components/schemas/Event/properties/data"), paymentsmodule.SchemaPlanCompleted)
	assertPaymentVariant(t, contractObject(t, paymentSpec, "#/components/schemas/Event/properties/data"), paymentsmodule.SchemaPlanInstalmentReminder)
	assertPaymentVariant(t, contractObject(t, paymentSpec, "#/components/schemas/Event/properties/data"), paymentsmodule.SchemaPlanInGrace)
	assertPaymentVariant(t, contractObject(t, paymentSpec, "#/components/schemas/Event/properties/data"), paymentsmodule.SchemaTouristClaimPaid)
	assertPaymentVariant(t, contractObject(t, paymentSpec, "#/components/schemas/Event/properties/data"), paymentsmodule.SchemaPlanReduced)
	assertPaymentVariant(t, contractObject(t, paymentSpec, "#/components/schemas/Event/properties/data"), paymentsmodule.SchemaPlanDefaulted)
	assertPaymentVariant(t, contractObject(t, paymentSpec, "#/components/schemas/Event/properties/data"), paymentsmodule.SchemaRefundClaimDecided)
	assertPaymentVariant(t, contractObject(t, paymentSpec, "#/components/schemas/Event/properties/data"), paymentsmodule.SchemaRefundSetOffNotified)
	assertPaymentVariant(t, contractObject(t, paymentSpec, "#/components/schemas/Event/properties/data"), paymentsmodule.SchemaRefundSettledNotified)
	assertPaymentVariant(t, contractObject(t, paymentSpec, "#/components/schemas/Event/properties/data"), paymentsmodule.SchemaRefundReturnedNotified)
	assertPaymentVariant(t, contractObject(t, paymentSpec, "#/components/schemas/Event/properties/data"), paymentsmodule.SchemaPaymentReturnNotified)
	assertPaymentVariant(t, contractObject(t, paymentSpec, "#/components/schemas/Event/properties/data"), paymentsmodule.SchemaChequeDishonoured)
	for _, action := range []string{disputecontract.Placed, disputecontract.Lifted} {
		schema := disputecontract.Schema(action)
		messages = append(messages, paymentMessage{accountingCatalogue, "audit", "receive", disputecontract.Source, action, schema})
		assertPaymentSchema(t, accountingSpec, schema, disputecontract.Payload{})
	}
	for action, reply := range paymentReplies() {
		schema := reply.Schema().SchemaID
		messages = append(messages, paymentMessage{paymentsCatalogue, "instructions", "receive", accountingcontract.Source, action, schema})
		assertPaymentSchema(t, paymentSpec, schema, reply)
	}
	return messages
}

func assertPaymentContractVersions(t *testing.T, spec map[string]any, versions map[int]paymentcontract.Definition) {
	t.Helper()
	for version, def := range versions {
		schema := def.Schema
		if version > 1 {
			if name := reflect.TypeOf(def.New()).Elem().Name(); name != schema {
				schema = name
			}
		}
		assertPaymentSchema(t, spec, schema, def.New())
	}
}

func assertPaymentHTTPRequest(t *testing.T, httpSpec map[string]any, action, schema string) {
	t.Helper()
	assertPaymentVariant(t, schemaMap(t, httpSpec, "SimulatedPaymentsRequest"), "Simulated"+schema)
	if message := contractObject(t, httpSpec, "#/components/schemas/Simulated"+schema+"/properties/message"); message["const"] != action {
		t.Errorf("HTTP request for %s selects %v", schema, message["const"])
	}
}

func assertPaymentCatalogueEntries(t *testing.T, specs map[string]map[string]any, messages []paymentMessage) {
	t.Helper()
	for _, tc := range messages {
		spec := specs[tc.catalogue]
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

func TestPaymentsMessagesAreCataloguedOnce(t *testing.T) {
	t.Parallel()
	catalogues := map[string]map[string]bool{}
	owners := map[string][]string{}
	for _, file := range []string{paymentsCatalogue, accountingCatalogue} {
		actions := catalogueActions(t, readEventCatalogue(t, file))
		catalogues[file] = actions
		for action := range actions {
			owners[action] = append(owners[action], file)
		}
	}
	for action, files := range owners {
		slices.Sort(files)
		if len(files) != 1 {
			t.Errorf("message %s is catalogued in %v, want exactly one file", action, files)
		}
	}
	for action := range paymentcontract.Schemas() {
		if !catalogues[paymentsCatalogue][action] {
			t.Errorf("Payments catalogue lacks message type %s", action)
		}
	}
}

func catalogueActions(t *testing.T, spec map[string]any) map[string]bool {
	t.Helper()
	actions := map[string]bool{}
	for action := range asMap(t, spec["x-catalogue"]) {
		actions[action] = true
	}
	for _, rawChannel := range asMap(t, spec["channels"]) {
		for _, rawMessage := range asMap(t, asMap(t, rawChannel)["messages"]) {
			for _, action := range stringList(t, asMap(t, rawMessage)["x-actions"]) {
				actions[action] = true
			}
		}
	}
	return actions
}

func TestPaymentsCatalogueCoversContractTypes(t *testing.T) {
	t.Parallel()
	spec := readEventCatalogue(t, paymentsCatalogue)
	for _, gap := range paymentCatalogueGaps(t, spec, paymentcontract.Schemas()) {
		t.Error(gap)
	}
}

func TestPaymentsCatalogueReportsMissingMessageType(t *testing.T) {
	t.Parallel()
	schemas := paymentcontract.Schemas()
	schemas["future_message"] = map[int]paymentcontract.Definition{
		1: {Schema: "FutureMessage", New: func() paymentcontract.Instruction { return &paymentcontract.Refund{} }},
	}
	gaps := paymentCatalogueGaps(t, readEventCatalogue(t, paymentsCatalogue), schemas)
	want := "missing Payments catalogue message type future_message (FutureMessage)"
	if !slices.Equal(gaps, []string{want}) {
		t.Fatalf("gaps = %v, want [%s]", gaps, want)
	}
}

func paymentCatalogueGaps(t *testing.T, spec map[string]any, schemas paymentcontract.SchemaSet) []string {
	t.Helper()
	links, payloads := catalogueMessages(t, spec)
	var gaps []string
	for action, versions := range schemas {
		expected := expectedPaymentSchemas(versions)
		if len(payloads[action]) == 0 {
			gaps = append(gaps, fmt.Sprintf("missing Payments catalogue message type %s (%s)", action, expected[0]))
			continue
		}
		if len(links[action]) != 1 {
			gaps = append(gaps, fmt.Sprintf("Payments catalogue links message type %s in %v", action, links[action]))
		}
		for _, schema := range expected {
			if !slices.Contains(payloads[action], schema) {
				gaps = append(gaps, fmt.Sprintf("missing Payments catalogue payload type %s (%s)", schema, action))
			}
		}
	}
	slices.Sort(gaps)
	return gaps
}

func expectedPaymentSchemas(versions map[int]paymentcontract.Definition) []string {
	keys := make([]int, 0, len(versions))
	for version := range versions {
		keys = append(keys, version)
	}
	slices.Sort(keys)
	var schemas []string
	for _, version := range keys {
		def := versions[version]
		name := def.Schema
		if version > 1 {
			if typed := reflect.TypeOf(def.New()).Elem().Name(); typed != "" && typed != name {
				name = typed
			}
		}
		if !slices.Contains(schemas, name) {
			schemas = append(schemas, name)
		}
	}
	return schemas
}

func catalogueMessages(t *testing.T, spec map[string]any) (map[string][]string, map[string][]string) {
	t.Helper()
	links := map[string][]string{}
	for action, rawLinks := range asMap(t, spec["x-catalogue"]) {
		for _, raw := range asSlice(t, rawLinks) {
			links[action] = append(links[action], asString(t, raw))
		}
	}
	payloads := map[string][]string{}
	for _, rawChannel := range asMap(t, spec["channels"]) {
		messages, ok := asMap(t, rawChannel)["messages"].(map[string]any)
		if !ok {
			continue
		}
		for _, rawMessage := range messages {
			message := asMap(t, rawMessage)
			names := payloadSchemaNames(t, message)
			for _, action := range stringList(t, message["x-actions"]) {
				payloads[action] = append(payloads[action], names...)
			}
		}
	}
	return links, payloads
}

func payloadSchemaNames(t *testing.T, message map[string]any) []string {
	t.Helper()
	refs := messagePayloadRefs(t, message)
	names := make([]string, 0, len(refs))
	for _, ref := range refs {
		names = append(names, ref[strings.LastIndex(ref, "/")+1:])
	}
	return names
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
	spec := readEventCatalogue(t, paymentsCatalogue)
	schema := schemaMap(t, spec, "RefundInterestDueV2")
	for _, failure := range validateValueAgainstSchema(spec, schema, normalizeJSON(t, json.RawMessage(raw)), "refund_interest_due", 0) {
		t.Error(failure)
	}
}

func TestPaymentProblemReportedV2MessageMatchesCatalogue(t *testing.T) {
	t.Parallel()
	raw, err := os.ReadFile(filepath.Join("testdata", "payments", "payment_problem_reported_v2.json"))
	if err != nil {
		t.Fatal(err)
	}
	parsed, err := accounting.ReadPaymentInstruction(payments.Source, paymentcontract.ActionPaymentProblemReported, raw)
	if err != nil {
		t.Fatal(err)
	}
	report, ok := parsed.(*paymentcontract.PaymentProblemReported)
	if !ok || report.Subject() != "PAY-12" || report.SchemaVersion != 2 || report.StatementLineReference != "41" {
		t.Fatalf("version 2 report = %T %+v", parsed, parsed)
	}
	spec := readEventCatalogue(t, paymentsCatalogue)
	schema := schemaMap(t, spec, paymentcontract.SchemaPaymentProblemReported)
	for _, failure := range validateValueAgainstSchema(spec, schema, normalizeJSON(t, json.RawMessage(raw)), "payment_problem_reported", 0) {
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
	slices.Sort(required)
	required = slices.Compact(required)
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
		{"refund_agency_offset", refundRef, `"refund_reference":"REF-2","agency_code":"example_agency","agency_claim_reference":"CLAIM-2","amount":"15.5"`},
		{"refund_failed", refundRef, referenceOnly},
		{"refund_recalled", refundRef, referenceOnly},
		{"refund_interest_due", refundRef, `"refund_reference":"REF-2","days_of_delay":30`},
		{"tourist_refund_paid", "CLM-3", `"claim_reference":"CLM-3","amount":"24","bank_account":"BANK-2"`},
		{"verification_deposit_paid", "VD-3", `"deposit_reference":"VD-3","amount":"0.37","bank_account":"refunds"`},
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
		"refund_offset_applied":    accounting.RefundOffsetApplied{PaymentReply: header("RefundOffsetApplied"), RefundReference: refundRef, Offsets: []accounting.RefundOffset{{AgencyCode: "example_agency", AgencyClaimReference: "CLAIM-2", Amount: "10.00"}}, Payable: "15.50"},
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
