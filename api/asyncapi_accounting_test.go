package api

import (
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"testing"
	"time"

	"github.com/mtjikuzu/civiclevy/internal/accounting"
	"github.com/mtjikuzu/civiclevy/internal/accountingcontract"
	"github.com/mtjikuzu/civiclevy/internal/filing"
	"github.com/mtjikuzu/civiclevy/internal/simulated/enforcement"
)

const (
	accountingCatalogue = "asyncapi-accounting.yaml"
	accountingChannel   = "accounting"
	enforcementChannel  = "enforcement"
)

func readEventCatalogue(t *testing.T, file string) map[string]any {
	t.Helper()
	data, err := os.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}
	spec, err := parseYAML(data)
	if err != nil {
		t.Fatalf("%s: %v", file, err)
	}
	return asMap(t, spec)
}

// Only the envelope declares ownership. A channel can also name the
// source of a message consumed from another module.
func TestAsyncAPISourcesHaveOneAccountingOwner(t *testing.T) {
	t.Parallel()
	files, err := filepath.Glob("asyncapi*.yaml")
	if err != nil {
		t.Fatal(err)
	}
	var owners []string
	for _, file := range files {
		spec := readEventCatalogue(t, file)
		source := contractObject(t, spec, "#/components/schemas/Event/properties/source")
		if source["const"] == "urn:civiclevy:accounting" {
			owners = append(owners, file)
		}
	}
	if !slices.Equal(owners, []string{accountingCatalogue}) {
		t.Fatalf("Accounting source owners = %v, want only %s", owners, accountingCatalogue)
	}
}

func TestAccountingCatalogueMatchesHandoffAndReliefContracts(t *testing.T) {
	t.Parallel()
	spec := readEventCatalogue(t, accountingCatalogue)
	if spec["asyncapi"] != "3.1.0" {
		t.Fatalf("AsyncAPI version = %v", spec["asyncapi"])
	}
	for name, raw := range contractObject(t, spec, "#/components/schemas") {
		validateSchema(spec, asMap(t, raw), name, 0, map[string]bool{}, t.Errorf)
	}
	assertSchema(t, spec, "Event", reflect.TypeOf(accountingcontract.OutboxEvent{}), nil, true)
	filingSpec := filingDocument(t)
	for name, dto := range map[string]any{
		enforcement.SchemaReliefHoldPlaced: accounting.ReliefHoldEvent{},
		enforcement.SchemaReliefHoldLifted: accounting.ReliefHoldEvent{},
		"LiabilityHandoffRequested":        accounting.LiabilityHandoffRequested{},
		"LiabilityHandoffEntry":            accounting.LiabilityHandoffEntry{},
		"LiabilityHandoffLateness":         accounting.LiabilityHandoffLateness{},
		"LiabilityHandoffAcknowledged":     accounting.LiabilityHandoffAcknowledged{},
		"LiabilityHandoffRefused":          accounting.LiabilityHandoffRefused{},
	} {
		assertSchema(t, spec, name, reflect.TypeOf(dto), nil, true)
		if !reflect.DeepEqual(schemaMap(t, spec, name), schemaMap(t, filingSpec, name)) {
			t.Errorf("Accounting and Filing disagree on %s", name)
		}
	}
	checkSharedChannels(t, spec, filingSpec)
}

func checkSharedChannels(t *testing.T, spec, filingSpec map[string]any) {
	t.Helper()
	for channel, direction := range map[string]string{accountingChannel: "send", "handoff": "receive", enforcementChannel: "receive"} {
		op := contractObject(t, spec, "#/operations/"+channel)
		if op["action"] != direction || asMap(t, op["channel"])["$ref"] != "#/channels/"+channel {
			t.Errorf("expected %s on %s channel, got %v", direction, channel, op)
		}
	}
	for _, tc := range []struct {
		action, channel, source, schema string
	}{
		{enforcement.ActionReliefHoldPlaced, enforcementChannel, enforcement.Source, enforcement.SchemaReliefHoldPlaced},
		{enforcement.ActionReliefHoldLifted, enforcementChannel, enforcement.Source, enforcement.SchemaReliefHoldLifted},
		{filing.ActionLiabilityHandoffRequested, "handoff", filing.Source, filing.SchemaLiabilityHandoffRequested},
		{accountingcontract.ActionLiabilityHandoffAcknowledged, accountingChannel, accountingcontract.Source, filing.SchemaLiabilityHandoffAcknowledged},
		{accountingcontract.ActionLiabilityHandoffRefused, accountingChannel, accountingcontract.Source, filing.SchemaLiabilityHandoffRefused},
	} {
		channel := contractObject(t, spec, "#/channels/"+tc.channel)
		if channel["x-source"] != tc.source || channel["address"] != contractObject(t, filingSpec, "#/channels/"+tc.channel)["address"] {
			t.Errorf("wrong source or address for %s", tc.action)
		}
		links := stringList(t, asMap(t, spec["x-catalogue"])[tc.action])
		if !slices.Equal(links, []string{"#/channels/" + tc.channel + "/messages/" + tc.action}) {
			t.Fatalf("catalogue links for %s = %v", tc.action, links)
		}
		message := contractObject(t, spec, links[0])
		if !slices.Equal(stringList(t, message["x-actions"]), []string{tc.action}) ||
			asMap(t, message["payload"])["$ref"] != "#/components/schemas/"+tc.schema {
			t.Errorf("wrong action or payload for %s", tc.action)
		}
	}
}

func TestFilingRequestReachesAccounting(t *testing.T) {
	t.Parallel()
	request, err := filing.BuildLiabilityHandoffRequested(filing.HandoffRequestInput{
		HandoffReference: "HND-000042", RegistrationReference: "CLREG-0000000000000042",
		TaxpayerReference: "TP-000007", TaxType: "vat", ReturnReference: "RET-000008", ReturnType: "vat_return",
		PeriodStart: "2027-01-01", PeriodEnd: "2027-02-01", Cause: filing.HandoffCauseSupersede,
		Entries: []filing.HandoffEntryInput{
			{Kind: filing.HandoffEntryReverse, VersionNo: 1, Sequence: 1, Amount: "125.00", Currency: "example", Reverses: "RET-000008/v1/post/1"},
			{Kind: filing.HandoffEntryPost, VersionNo: 2, Sequence: 1, Amount: "-30.25", Currency: "example"},
		},
		DueDate: "2027-02-22", StatutoryDueDate: "2027-02-20",
		FiledAt: time.Date(2027, 2, 26, 9, 30, 0, 0, time.UTC), FiledOn: "2027-02-26", FirstFiledOn: "2027-02-25",
		Lateness: filing.LiabilityHandoffLateness{DaysLate: 3, LateFilingsInLookback: 2}, RefundVerifyHold: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	event, err := filing.NewEvent("evt-request", filing.ActionLiabilityHandoffRequested,
		request.RegistrationReference, 1, 1, request.FiledAt, request)
	if err != nil {
		t.Fatal(err)
	}
	checkHandoffFixture(t, event.Action(), request, event.Data, accounting.ReadLiabilityHandoffRequested)
}

func TestAccountingRepliesReachFiling(t *testing.T) {
	t.Parallel()
	const handoff = "HND-000042"
	at := time.Date(2027, 2, 26, 9, 30, 5, 0, time.UTC)
	refs := []string{"RET-000008/v1/reverse/1", "RET-000008/v2/post/1"}
	ack, err := accounting.BuildLiabilityHandoffAcknowledged(handoff, refs, "JRN-000015", at)
	if err != nil {
		t.Fatal(err)
	}
	ackEvent, err := accountingcontract.NewEvent("evt-ack", accountingcontract.ActionLiabilityHandoffAcknowledged, handoff, 1, 1, at, ack)
	if err != nil {
		t.Fatal(err)
	}
	checkHandoffFixture(t, ackEvent.Action(), ack, ackEvent.Data, filing.ReadLiabilityHandoffAcknowledged)

	refusal, err := accounting.BuildLiabilityHandoffRefused(handoff, "reversal_target_not_posted")
	if err != nil {
		t.Fatal(err)
	}
	refusalEvent, err := accountingcontract.NewEvent("evt-refusal", accountingcontract.ActionLiabilityHandoffRefused, handoff, 1, 2, at, refusal)
	if err != nil {
		t.Fatal(err)
	}
	checkHandoffFixture(t, refusalEvent.Action(), refusal, refusalEvent.Data, filing.ReadLiabilityHandoffRefused)
}

// Compare the raw fixture with each stage independently so neither a decoder
// default nor an envelope that adds schema markers can mask a dropped field.
func checkHandoffFixture[T any](t *testing.T, action string, built any, data json.RawMessage, read func([]byte) (T, error)) {
	t.Helper()
	parsed, err := read(data)
	if err != nil {
		t.Fatalf("%s parser: %v", action, err)
	}
	checkAccountingFixture(t, "handoff", action, map[string]any{"builder": built, "outbox": data, "parser": parsed})
}

func schemaMarkerMatches(t *testing.T, property map[string]any, want any) bool {
	t.Helper()
	if value, ok := property["const"]; ok {
		return valuesEqual(value, want)
	}
	values, ok := property["enum"].([]any)
	if !ok {
		t.Fatalf("schema marker has neither const nor enum: %v", property)
	}
	for _, value := range values {
		if valuesEqual(value, want) {
			return true
		}
	}
	return false
}

func checkAccountingFixture(t *testing.T, directory, action string, stages map[string]any) {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join("testdata", directory, action+".json"))
	if err != nil {
		t.Fatal(err)
	}
	want := asMap(t, normalizeJSON(t, json.RawMessage(raw)))
	spec := readEventCatalogue(t, accountingCatalogue)
	schemaID := asString(t, want["schema_id"])
	if _, ok := asMap(t, asMap(t, spec["components"])["schemas"])[schemaID]; !ok {
		spec = readEventCatalogue(t, paymentsCatalogue)
	}
	schema := schemaMap(t, spec, schemaID)
	properties := asMap(t, schema["properties"])
	for _, key := range []string{"schema_id", "schema_version"} {
		if !schemaMarkerMatches(t, asMap(t, properties[key]), want[key]) {
			t.Errorf("%s: %s disagrees with fixture", action, key)
		}
	}
	for _, failure := range validateValueAgainstSchema(spec, schema, want, action, 0) {
		t.Error(failure)
	}
	for stage, got := range stages {
		if !jsonEqual(t, got, want) {
			t.Errorf("%s %s = %v, want %v", action, stage, normalizeJSON(t, got), want)
		}
	}
}

func TestAccountBalanceChangedCatalogue(t *testing.T) {
	t.Parallel()
	const action = "account_balance_changed"
	const schema = "AccountBalanceChanged"
	var payload accounting.AccountBalanceChanged
	readPublishedFixture(t, "balances", action, schema, &payload)
	checkBalanceEnvelope(t, action, payload.AccountReference, payload.Revision, payload)
}

func TestLiabilitySettlementChangedCatalogue(t *testing.T) {
	t.Parallel()
	const action = "liability_settlement_changed"
	var payload accounting.LiabilitySettlementChanged
	readPublishedFixture(t, "balances", action, "LiabilitySettlementChanged", &payload)
	checkBalanceEnvelope(t, action, payload.LiabilityReference, payload.Revision, payload)
}

func checkBalanceEnvelope(t *testing.T, action, subject string, revision int, payload accountingcontract.Payload) {
	t.Helper()
	event, err := accountingcontract.NewEvent("balance", action, subject, revision, 1,
		time.Date(2026, 1, 31, 23, 30, 0, 0, time.UTC), payload)
	if err != nil {
		t.Fatal(err)
	}
	checkAccountingFixture(t, "balances", action, map[string]any{"outbox": event.Data})
}

func TestStatementIssuedCatalogue(t *testing.T) {
	t.Parallel()
	const action = "statement_issued"
	var payload accounting.StatementIssued
	readPublishedFixture(t, "statements", action, "StatementIssued", &payload)
	event, err := accountingcontract.NewEvent("statement", action, payload.TaxpayerReference, 1, 1,
		time.Date(2026, 6, 30, 0, 0, 0, 0, time.UTC), payload)
	if err != nil {
		t.Fatal(err)
	}
	checkAccountingFixture(t, "statements", action, map[string]any{"outbox": event.Data})
}

func TestBankStatementLoadedCatalogue(t *testing.T) {
	t.Parallel()
	const action = "bank_statement_loaded"
	var payload accounting.BankStatementLoaded
	readPublishedFixture(t, "bank_statements", action, "BankStatementLoaded", &payload)
	if payload.StatementReference != "BS-1" || payload.BankAccount != "collections" ||
		payload.Kind != "statement" || payload.LineCount != 3 {
		t.Fatalf("bank statement loaded payload = %+v", payload)
	}
	event, err := accountingcontract.NewEvent("statement-loaded", action, payload.StatementReference, 1, 1,
		time.Date(2026, 2, 28, 0, 0, 0, 0, time.UTC), payload)
	if err != nil {
		t.Fatal(err)
	}
	checkAccountingFixture(t, "bank_statements", action, map[string]any{"outbox": event.Data})
}

func TestChargePostedCatalogue(t *testing.T) {
	t.Parallel()
	const action = "charge_posted"
	var payload accounting.ChargePosted
	readPublishedFixture(t, "charges", action, "ChargePosted", &payload)
	event, err := accountingcontract.NewEvent("charge", action, payload.LiabilityReference, 2, 1,
		time.Date(2026, 1, 31, 23, 30, 0, 0, time.UTC), payload)
	if err != nil {
		t.Fatal(err)
	}
	checkAccountingFixture(t, "charges", action, map[string]any{"outbox": event.Data})
}

func TestArrearsEscalatedCatalogue(t *testing.T) {
	t.Parallel()
	const action = "arrears_escalated"
	var payload accounting.ArrearsEscalated
	readPublishedFixture(t, "arrears", action, "ArrearsEscalated", &payload)
	event, err := accountingcontract.NewEvent("arrears", action, payload.AccountReference, 3, 1,
		time.Date(2026, 2, 1, 12, 0, 0, 0, time.UTC), payload)
	if err != nil {
		t.Fatal(err)
	}
	checkAccountingFixture(t, "arrears", action, map[string]any{"outbox": event.Data})
}

func readPublishedFixture[T any](t *testing.T, channel, action, schema string, payload *T) {
	t.Helper()
	link := "#/channels/" + channel
	spec := readEventCatalogue(t, accountingCatalogue)
	op := contractObject(t, spec, "#/operations/"+channel)
	if op["action"] != "send" || asMap(t, op["channel"])["$ref"] != link || contractObject(t, spec, link)["x-source"] != accountingcontract.Source {
		t.Errorf("incorrect %s channel or operation %v", channel, op)
	}
	ref := link + "/messages/" + action
	message := contractObject(t, spec, ref)
	if !slices.Equal(stringList(t, asMap(t, spec["x-catalogue"])[action]), []string{ref}) ||
		!slices.Equal(stringList(t, message["x-actions"]), []string{action}) ||
		asMap(t, message["payload"])["$ref"] != "#/components/schemas/"+schema {
		t.Errorf("incorrect catalogue entry for %s", action)
	}
	assertPaymentVariant(t, contractObject(t, spec, "#/components/schemas/Event/properties/data"), schema)
	assertPaymentSchema(t, spec, schema, *payload)
	raw, err := os.ReadFile(filepath.Join("testdata", channel, action+".json"))
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(raw, payload); err != nil {
		t.Fatal(err)
	}
}

func TestPeriodClosedCatalogue(t *testing.T) {
	t.Parallel()
	const action = "period_closed"
	const channel = "periods"
	var payload accounting.PeriodClosed
	readPublishedFixture(t, channel, action, "PeriodClosed", &payload)
	assertSchema(t, readEventCatalogue(t, accountingCatalogue), "TreasuryTotal", reflect.TypeFor[accounting.TreasuryTotal](), nil, true)
	event, err := accountingcontract.NewEvent("close", action, payload.Period, 3, 1, time.Date(2026, 2, 1, 0, 0, 0, 0, time.UTC), payload)
	if err != nil {
		t.Fatal(err)
	}
	checkAccountingFixture(t, channel, action, map[string]any{"outbox": event.Data})
}

func TestFiscalYearClosedCatalogue(t *testing.T) {
	t.Parallel()
	const action = "fiscal_year_closed"
	const channel = "periods"
	var payload accounting.FiscalYearClosed
	readPublishedFixture(t, channel, action, "FiscalYearClosed", &payload)
	event, err := accountingcontract.NewEvent("year", action, strconv.Itoa(payload.FiscalYear), 4, 1, time.Date(2026, 4, 20, 12, 0, 0, 0, time.UTC), payload)
	if err != nil {
		t.Fatal(err)
	}
	checkAccountingFixture(t, channel, action, map[string]any{"outbox": event.Data})
}
