package api

import (
	"encoding/json"
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/mtjikuzu/civiclevy/internal/filing"
)

type filingCatalogue struct {
	actions  map[string]bool
	consumed map[string]bool
	entries  map[string]bool
}

func filingDocument(t *testing.T) map[string]any {
	t.Helper()
	data, err := os.ReadFile("asyncapi-filing.yaml")
	if err != nil {
		t.Fatal(err)
	}
	raw, err := parseYAML(data)
	if err != nil {
		t.Fatal(err)
	}
	return asMap(t, raw)
}

func readFilingCatalogue(t *testing.T, spec map[string]any) filingCatalogue {
	t.Helper()
	c := filingCatalogue{
		actions: map[string]bool{}, consumed: map[string]bool{}, entries: map[string]bool{},
	}
	for channel, raw := range asMap(t, spec["channels"]) {
		readFilingChannel(t, spec, channel, asMap(t, raw), &c)
	}
	for action := range asMap(t, spec["x-catalogue"]) {
		c.entries[action] = true
	}
	return c
}

func readFilingChannel(t *testing.T, spec map[string]any, channel string, ch map[string]any, c *filingCatalogue) {
	t.Helper()
	if asString(t, ch["address"]) == "" {
		t.Errorf("channel %s has no address", channel)
	}
	consumed := filingChannelConsumed(t, ch)
	rawMessages, exists := ch["messages"]
	if !exists {
		return
	}
	for name, rawMessage := range asMap(t, rawMessages) {
		readFilingMessage(t, spec, channel, name, asMap(t, rawMessage), consumed, c)
	}
}

func filingChannelConsumed(t *testing.T, ch map[string]any) bool {
	t.Helper()
	rawSource, present := ch["x-source"]
	if !present {
		return false
	}
	return asString(t, rawSource) != filing.Source
}

func readFilingMessage(t *testing.T, spec map[string]any, channel, name string, message map[string]any, consumed bool, c *filingCatalogue) {
	t.Helper()
	payload := asMap(t, message["payload"])
	ref := asString(t, payload["$ref"])
	if _, err := resolveLocalRefErr(spec, ref); err != nil {
		t.Errorf("%s.%s payload: %v", channel, name, err)
	}
	rawActions, exists := message["x-actions"]
	if !exists {
		return
	}
	for _, value := range asSlice(t, rawActions) {
		action := asString(t, value)
		if consumed {
			c.consumed[action] = true
			continue
		}
		c.actions[action] = true
	}
}

func (c filingCatalogue) gaps(actions []string) []string {
	producers := map[string]bool{}
	var gaps []string
	for _, action := range actions {
		producers[action] = true
		if !c.actions[action] {
			gaps = append(gaps, "undocumented Filing producer action "+action)
		}
	}
	documented := map[string]bool{}
	for action := range c.actions {
		documented[action] = true
	}
	for action := range c.consumed {
		documented[action] = true
	}
	for action := range c.entries {
		documented[action] = true
	}
	for action := range documented {
		if producers[action] || c.consumed[action] {
			continue
		}
		gaps = append(gaps, "Filing catalogue entry without producer "+action)
	}
	for action := range c.consumed {
		if !c.entries[action] {
			gaps = append(gaps, "undocumented consumed Filing action "+action)
		}
	}
	slices.Sort(gaps)
	return gaps
}

type filingActionScanner struct {
	constants map[string]string
	actions   map[string]bool
}

func filingSourceActions(t *testing.T) []string {
	t.Helper()
	paths, err := filepath.Glob("../internal/filing/*.go")
	if err != nil || len(paths) == 0 {
		t.Fatalf("../internal/filing/*.go: %v", err)
	}
	scanner := filingActionScanner{constants: map[string]string{}, actions: map[string]bool{}}
	for _, path := range paths {
		if strings.HasSuffix(path, "_test.go") {
			continue
		}
		file, err := parser.ParseFile(token.NewFileSet(), path, nil, parser.SkipObjectResolution)
		if err != nil {
			t.Fatal(err)
		}
		scanner.inspect(file)
	}
	actions := make([]string, 0, len(scanner.actions))
	for action := range scanner.actions {
		actions = append(actions, action)
	}
	slices.Sort(actions)
	return actions
}

func (s *filingActionScanner) inspect(file *ast.File) {
	ast.Inspect(file, func(node ast.Node) bool {
		switch n := node.(type) {
		case *ast.ValueSpec:
			s.recordValues(n)
		case *ast.CallExpr:
			s.recordCall(n)
		case *ast.CompositeLit:
			s.recordLiteral(n)
		}
		return true
	})
}

func (s *filingActionScanner) recordValues(spec *ast.ValueSpec) {
	if len(spec.Names) != len(spec.Values) {
		return
	}
	for i, name := range spec.Names {
		value := stringLiteral(spec.Values[i])
		if value == "" {
			continue
		}
		s.constants[name.Name] = value
		if strings.HasPrefix(name.Name, "Action") || strings.HasSuffix(name.Name, "Action") {
			s.actions[value] = true
		}
	}
}

func (s *filingActionScanner) recordCall(call *ast.CallExpr) {
	name := astName(call.Fun)
	switch {
	case name == "EventType" && len(call.Args) == 1:
		s.recordAction(s.resolve(call.Args[0]))
	case name == "NewEvent" && len(call.Args) >= 2:
		s.recordAction(s.resolve(call.Args[1]))
	}
}

func (s *filingActionScanner) recordLiteral(lit *ast.CompositeLit) {
	if astName(lit.Type) != "OutboxEvent" {
		return
	}
	for _, element := range lit.Elts {
		kv, ok := element.(*ast.KeyValueExpr)
		if !ok {
			continue
		}
		switch astName(kv.Key) {
		case "Action":
			s.recordAction(s.resolve(kv.Value))
		case "Type":
			value := s.resolve(kv.Value)
			if action, found := strings.CutPrefix(value, "io.civiclevy.filing."); found {
				s.recordAction(action)
			}
		}
	}
}

func (s *filingActionScanner) resolve(expr ast.Expr) string {
	if value := stringLiteral(expr); value != "" {
		return value
	}
	if ident, ok := expr.(*ast.Ident); ok {
		return s.constants[ident.Name]
	}
	return ""
}

func (s *filingActionScanner) recordAction(action string) {
	if action != "" {
		s.actions[action] = true
	}
}

func TestFilingOutboundCatalogueCoversProducersAndEntries(t *testing.T) {
	t.Parallel()
	spec := filingDocument(t)
	if asString(t, spec["asyncapi"]) != "3.1.0" {
		t.Fatalf("AsyncAPI version = %v", spec["asyncapi"])
	}
	info := asMap(t, spec["info"])
	if asString(t, info["title"]) == "" || asString(t, info["version"]) == "" {
		t.Fatal("Filing catalogue requires info title and version")
	}
	for name, raw := range asMap(t, asMap(t, spec["components"])["schemas"]) {
		validateSchema(spec, asMap(t, raw), name, 0, map[string]bool{}, t.Errorf)
	}
	assertSchema(t, spec, "Event", reflect.TypeOf(filing.OutboxEvent{}), nil, true)
	catalogue := readFilingCatalogue(t, spec)
	for _, gap := range catalogue.gaps(filingSourceActions(t)) {
		t.Error(gap)
	}
}

func TestFilingOutboundCatalogueReportsMissingProducerAndEntry(t *testing.T) {
	t.Parallel()
	catalogue := filingCatalogue{
		actions: map[string]bool{"obligation_created": true, "orphan_document": true},
		entries: map[string]bool{"orphan_entry": true},
	}
	gaps := catalogue.gaps([]string{"obligation_created", "return_submitted"})
	want := []string{
		"Filing catalogue entry without producer orphan_document",
		"Filing catalogue entry without producer orphan_entry",
		"undocumented Filing producer action return_submitted",
	}
	if !slices.Equal(gaps, want) {
		t.Fatalf("catalogue gaps = %v, want %v", gaps, want)
	}
}

func TestFilingActionScannerFindsConstantsCallsAndLiterals(t *testing.T) {
	t.Parallel()
	file, err := parser.ParseFile(token.NewFileSet(), "filing.go", `
package filing
const ActionObligationCreated = "obligation_created"
const other = "ignored"
func build() {
	_ = NewEvent("id", "return_submitted", "subject", 1, 1, time.Time{}, nil)
	_ = OutboxEvent{Type: EventType("return_assessed")}
	_ = OutboxEvent{Type: "io.civiclevy.filing.liability_handed_over"}
	_ = OutboxEvent{Type: ActionObligationCreated}
}
`, 0)
	if err != nil {
		t.Fatal(err)
	}
	scanner := filingActionScanner{constants: map[string]string{}, actions: map[string]bool{}}
	scanner.inspect(file)
	got := make([]string, 0, len(scanner.actions))
	for action := range scanner.actions {
		got = append(got, action)
	}
	slices.Sort(got)
	want := []string{"liability_handed_over", "obligation_created", "return_assessed", "return_submitted"}
	if !slices.Equal(got, want) {
		t.Fatalf("scanned actions = %v, want %v", got, want)
	}
}

func TestFilingReturnAssessedCatalogueListsActionAndSchema(t *testing.T) {
	t.Parallel()
	spec := filingDocument(t)
	source, schema := filingMessageSourceAndSchema(t, spec, "return_assessed")
	if source != "urn:civiclevy:filing" || schema != "ReturnAssessed" {
		t.Fatalf("return_assessed = %s %s, want urn:civiclevy:filing ReturnAssessed", source, schema)
	}
}

func TestFilingReturnVersionSupersededCatalogueMatchesDTOAndFixture(t *testing.T) {
	t.Parallel()
	spec := filingDocument(t)
	assertSchema(t, spec, "ReturnVersionSuperseded",
		reflect.TypeOf(filing.ReturnVersionSupersededPayload{}), nil, true)
	source, schema := filingMessageSourceAndSchema(t, spec, "return_version_superseded")
	if source != "urn:civiclevy:filing" || schema != "ReturnVersionSuperseded" {
		t.Fatalf("return_version_superseded = %s %s, want urn:civiclevy:filing ReturnVersionSuperseded",
			source, schema)
	}
	if _, linked := asMap(t, spec["x-catalogue"])["return_version_superseded"]; !linked {
		t.Fatal("x-catalogue does not list return_version_superseded")
	}
	fixture := readFilingFixture(t, "return_version_superseded.json")
	schemaDef := asMap(t, asMap(t, asMap(t, spec["components"])["schemas"])["ReturnVersionSuperseded"])
	for _, failure := range validateValueAgainstSchema(spec, schemaDef, fixture, "$", 0) {
		t.Errorf("return_version_superseded.json does not match ReturnVersionSuperseded: %s", failure)
	}
}

func TestFilingReturnVersionWithdrawnCatalogueMatchesDTOAndFixture(t *testing.T) {
	t.Parallel()
	spec := filingDocument(t)
	assertSchema(t, spec, "ReturnVersionWithdrawn",
		reflect.TypeOf(filing.ReturnVersionWithdrawnPayload{}), nil, true)
	source, schema := filingMessageSourceAndSchema(t, spec, "return_version_withdrawn")
	if source != "urn:civiclevy:filing" || schema != "ReturnVersionWithdrawn" {
		t.Fatalf("return_version_withdrawn = %s %s, want urn:civiclevy:filing ReturnVersionWithdrawn",
			source, schema)
	}
	if _, linked := asMap(t, spec["x-catalogue"])["return_version_withdrawn"]; !linked {
		t.Fatal("x-catalogue does not list return_version_withdrawn")
	}
	fixture := readFilingFixture(t, "return_version_withdrawn.json")
	schemaDef := asMap(t, asMap(t, asMap(t, spec["components"])["schemas"])["ReturnVersionWithdrawn"])
	for _, failure := range validateValueAgainstSchema(spec, schemaDef, fixture, "$", 0) {
		t.Errorf("return_version_withdrawn.json does not match ReturnVersionWithdrawn: %s", failure)
	}
}

func TestFilingLiabilityHandoffCatalogueMatchesDTOsAndFixtures(t *testing.T) {
	t.Parallel()
	spec := filingDocument(t)
	for name, dto := range map[string]any{
		"LiabilityHandoffAcknowledged": filing.LiabilityHandoffAcknowledged{},
		"LiabilityHandoffEntry":        filing.LiabilityHandoffEntry{},
		"LiabilityHandoffLateness":     filing.LiabilityHandoffLateness{},
		"LiabilityHandoffRefused":      filing.LiabilityHandoffRefused{},
		"LiabilityHandoffRequested":    filing.LiabilityHandoffRequested{},
		"LiabilityPosted":              filing.LiabilityPostedPayload{},
	} {
		assertSchema(t, spec, name, reflect.TypeOf(dto), nil, true)
	}
	checks := []struct {
		action     string
		source     string
		schemaName string
	}{
		{"liability_handoff_requested", "urn:civiclevy:filing", "LiabilityHandoffRequested"},
		{"liability_posted", "urn:civiclevy:filing", "LiabilityPosted"},
		{"liability_handoff_acknowledged", "urn:civiclevy:accounting", "LiabilityHandoffAcknowledged"},
		{"liability_handoff_refused", "urn:civiclevy:accounting", "LiabilityHandoffRefused"},
	}
	for _, tc := range checks {
		source, schema := filingMessageSourceAndSchema(t, spec, tc.action)
		if source != tc.source || schema != tc.schemaName {
			t.Errorf("%s = %s %s, want %s %s", tc.action, source, schema, tc.source, tc.schemaName)
		}
		if _, linked := asMap(t, spec["x-catalogue"])[tc.action]; !linked {
			t.Errorf("x-catalogue does not list %s", tc.action)
		}
	}
	validFixtures := map[string]string{
		"liability_handoff_acknowledged.json":                        "LiabilityHandoffAcknowledged",
		"liability_handoff_refused.json":                             "LiabilityHandoffRefused",
		"liability_handoff_requested_first_posting.json":             "LiabilityHandoffRequested",
		"liability_handoff_requested_reverse_without_reference.json": "LiabilityHandoffRequested",
		"liability_handoff_requested_supersede.json":                 "LiabilityHandoffRequested",
		"liability_posted.json":                                      "LiabilityPosted",
	}
	for file, schemaName := range validFixtures {
		fixture := readFilingFixture(t, file)
		schema := asMap(t, asMap(t, asMap(t, spec["components"])["schemas"])[schemaName])
		for _, failure := range validateValueAgainstSchema(spec, schema, fixture, "$", 0) {
			t.Errorf("%s does not match %s: %s", file, schemaName, failure)
		}
	}
	// A version 99 payload is deliberately outside the version 1 schema.
	unknown := readFilingFixture(t, "liability_handoff_acknowledged_version_99.json")
	if object := asMap(t, unknown); object["schema_version"] != float64(99) {
		t.Fatalf("version 99 fixture schema_version = %v", object["schema_version"])
	}
}

func TestFilingEnforcementCatalogueMatchesDTOsAndFixtures(t *testing.T) {
	t.Parallel()
	spec := filingDocument(t)
	for name, dto := range map[string]any{
		"NonFilerCaseObligation": filing.NonFilerCaseObligation{},
		"NonFilerCaseRequested":  filing.NonFilerCaseRequested{},
		"ReliefHoldLifted":       filing.ReliefHoldLifted{},
		"ReliefHoldPlaced":       filing.ReliefHoldPlaced{},
	} {
		assertSchema(t, spec, name, reflect.TypeOf(dto), nil, true)
	}
	checks := []struct {
		action     string
		source     string
		schemaName string
	}{
		{"non_filer_case_requested", "urn:civiclevy:filing", "NonFilerCaseRequested"},
		{"relief_hold_placed", "urn:civiclevy:enforcement", "ReliefHoldPlaced"},
		{"relief_hold_lifted", "urn:civiclevy:enforcement", "ReliefHoldLifted"},
	}
	for _, tc := range checks {
		source, schema := filingMessageSourceAndSchema(t, spec, tc.action)
		if source != tc.source || schema != tc.schemaName {
			t.Errorf("%s = %s %s, want %s %s", tc.action, source, schema, tc.source, tc.schemaName)
		}
		if _, linked := asMap(t, spec["x-catalogue"])[tc.action]; !linked {
			t.Errorf("x-catalogue does not list %s", tc.action)
		}
	}
	validFixtures := map[string]string{
		"non_filer_case_requested.json": "NonFilerCaseRequested",
		"relief_hold_placed.json":       "ReliefHoldPlaced",
		"relief_hold_lifted.json":       "ReliefHoldLifted",
	}
	for file, schemaName := range validFixtures {
		fixture := readFilingFixture(t, file)
		schema := asMap(t, asMap(t, asMap(t, spec["components"])["schemas"])[schemaName])
		for _, failure := range validateValueAgainstSchema(spec, schema, fixture, "$", 0) {
			t.Errorf("%s does not match %s: %s", file, schemaName, failure)
		}
	}
	unknown := readFilingFixture(t, "relief_hold_placed_version_99.json")
	if object := asMap(t, unknown); object["schema_version"] != float64(99) {
		t.Fatalf("version 99 hold fixture schema_version = %v", object["schema_version"])
	}
}

func filingMessageSourceAndSchema(t *testing.T, spec map[string]any, action string) (string, string) {
	t.Helper()
	for _, rawChannel := range asMap(t, spec["channels"]) {
		channel := asMap(t, rawChannel)
		rawMessages, ok := channel["messages"].(map[string]any)
		if !ok {
			continue
		}
		for _, rawMessage := range rawMessages {
			message := asMap(t, rawMessage)
			if !slices.Contains(stringList(t, message["x-actions"]), action) {
				continue
			}
			ref := asString(t, asMap(t, message["payload"])["$ref"])
			source := filing.Source
			if rawSource, ok := channel["x-source"]; ok {
				source = asString(t, rawSource)
			}
			return source, ref[strings.LastIndex(ref, "/")+1:]
		}
	}
	t.Fatalf("catalogue has no message for %s", action)
	return "", ""
}

func readFilingFixture(t *testing.T, name string) any {
	t.Helper()
	data, err := os.ReadFile(filepath.Join("..", "internal", "filing", "testdata", "fixtures", name))
	if err != nil {
		t.Fatal(err)
	}
	var value any
	if err := json.Unmarshal(data, &value); err != nil {
		t.Fatalf("decode fixture %s: %v", name, err)
	}
	return value
}

func TestFilingAssessmentNoticeCatalogueMatchesDTOAndFixture(t *testing.T) {
	t.Parallel()
	spec := filingDocument(t)
	source, schema := filingMessageSourceAndSchema(t, spec, "filing_assessment_notice")
	if source != "urn:civiclevy:filing" || schema != "FilingAssessmentNotice" {
		t.Fatalf("filing_assessment_notice = %s %s, want urn:civiclevy:filing FilingAssessmentNotice", source, schema)
	}
	if _, linked := asMap(t, spec["x-catalogue"])["filing_assessment_notice"]; !linked {
		t.Fatal("x-catalogue does not list filing_assessment_notice")
	}
	fixture := readFilingFixture(t, "filing_assessment_notice.json")
	schemaMap := asMap(t, asMap(t, asMap(t, spec["components"])["schemas"])["FilingAssessmentNotice"])
	for _, failure := range validateValueAgainstSchema(spec, schemaMap, fixture, "$", 0) {
		t.Errorf("filing_assessment_notice.json does not match FilingAssessmentNotice: %s", failure)
	}
	var payload filing.AssessmentNoticePayload
	encoded, err := json.Marshal(payload)
	if err != nil {
		t.Fatal(err)
	}
	var object map[string]any
	if err := json.Unmarshal(encoded, &object); err != nil {
		t.Fatal(err)
	}
	for name := range schemaMap["properties"].(map[string]any) {
		if name == "schema_id" || name == "schema_version" {
			continue
		}
		if _, present := object[name]; !present {
			t.Errorf("AssessmentNoticePayload has no JSON field %q", name)
		}
	}
	if payload.Schema().SchemaID != "FilingAssessmentNotice" || payload.Schema().SchemaVersion != 1 {
		t.Fatalf("AssessmentNoticePayload schema = %+v", payload.Schema())
	}
}

func TestFilingCorrectionAppendixCatalogueMatchesDTOAndFixture(t *testing.T) {
	t.Parallel()
	spec := filingDocument(t)
	source, schema := filingMessageSourceAndSchema(t, spec, "filing_correction_appendix")
	if source != "urn:civiclevy:filing" || schema != "FilingCorrectionAppendix" {
		t.Fatalf("filing_correction_appendix = %s %s, want urn:civiclevy:filing FilingCorrectionAppendix", source, schema)
	}
	if _, linked := asMap(t, spec["x-catalogue"])["filing_correction_appendix"]; !linked {
		t.Fatal("x-catalogue does not list filing_correction_appendix")
	}
	fixture := readFilingFixture(t, "filing_correction_appendix.json")
	schemaMap := asMap(t, asMap(t, asMap(t, spec["components"])["schemas"])["FilingCorrectionAppendix"])
	for _, failure := range validateValueAgainstSchema(spec, schemaMap, fixture, "$", 0) {
		t.Errorf("filing_correction_appendix.json does not match FilingCorrectionAppendix: %s", failure)
	}
	var payload filing.CorrectionAppendixPayload
	encoded, err := json.Marshal(payload)
	if err != nil {
		t.Fatal(err)
	}
	var object map[string]any
	if err := json.Unmarshal(encoded, &object); err != nil {
		t.Fatal(err)
	}
	for name := range schemaMap["properties"].(map[string]any) {
		if name == "schema_id" || name == "schema_version" {
			continue
		}
		if _, present := object[name]; !present {
			t.Errorf("CorrectionAppendixPayload has no JSON field %q", name)
		}
	}
	if payload.Schema().SchemaID != "FilingCorrectionAppendix" || payload.Schema().SchemaVersion != 1 {
		t.Fatalf("CorrectionAppendixPayload schema = %+v", payload.Schema())
	}
}

func TestFilingDraftDiscardedCatalogueMatchesDTOAndFixture(t *testing.T) {
	t.Parallel()
	spec := filingDocument(t)
	source, name := filingMessageSourceAndSchema(t, spec, filing.ActionFilingDraftDiscarded)
	want := filing.DraftDiscardedPayload{}.Schema()
	if source != filing.Source || name != want.SchemaID || want.SchemaVersion != 1 {
		t.Fatalf("draft discard message = %s %s, want %s %+v", source, name, filing.Source, want)
	}
	type message struct {
		SchemaID      string `json:"schema_id"`
		SchemaVersion int    `json:"schema_version"`
		filing.DraftDiscardedPayload
	}
	assertSchema(t, spec, name, reflect.TypeOf(message{}), nil, true)
	fixture := readFilingFixture(t, "filing_draft_discarded.json")
	for _, failure := range validateValueAgainstSchema(spec, schemaMap(t, spec, name), fixture, "$", 0) {
		t.Errorf("draft discard fixture: %s", failure)
	}
}

func TestFilingReceiptCatalogueMatchesDTOAndFixture(t *testing.T) {
	t.Parallel()
	spec := filingDocument(t)
	source, schema := filingMessageSourceAndSchema(t, spec, "filing_receipt")
	if source != "urn:civiclevy:filing" || schema != "FilingReceipt" {
		t.Fatalf("filing_receipt = %s %s, want urn:civiclevy:filing FilingReceipt", source, schema)
	}
	if _, linked := asMap(t, spec["x-catalogue"])["filing_receipt"]; !linked {
		t.Fatal("x-catalogue does not list filing_receipt")
	}
	fixture := readFilingFixture(t, "filing_receipt.json")
	schemaMap := asMap(t, asMap(t, asMap(t, spec["components"])["schemas"])["FilingReceipt"])
	for _, failure := range validateValueAgainstSchema(spec, schemaMap, fixture, "$", 0) {
		t.Errorf("filing_receipt.json does not match FilingReceipt: %s", failure)
	}
}

func TestFilingReminderCatalogueMatchesDTOAndFixture(t *testing.T) {
	t.Parallel()
	spec := filingDocument(t)
	source, schema := filingMessageSourceAndSchema(t, spec, "filing_reminder")
	if source != "urn:civiclevy:filing" || schema != "FilingReminder" {
		t.Fatalf("filing_reminder = %s %s, want urn:civiclevy:filing FilingReminder", source, schema)
	}
	if _, linked := asMap(t, spec["x-catalogue"])["filing_reminder"]; !linked {
		t.Fatal("x-catalogue does not list filing_reminder")
	}
	fixture := readFilingFixture(t, "filing_reminder.json")
	schemaMap := asMap(t, asMap(t, asMap(t, spec["components"])["schemas"])["FilingReminder"])
	for _, failure := range validateValueAgainstSchema(spec, schemaMap, fixture, "$", 0) {
		t.Errorf("filing_reminder.json does not match FilingReminder: %s", failure)
	}
}

type filingChronicNilDetectedDTO struct {
	SchemaID      string `json:"schema_id"`
	SchemaVersion int    `json:"schema_version"`
	filing.ChronicNilDetectedPayload
}

func TestFilingChronicNilDetectedCatalogueMatchesPayload(t *testing.T) {
	t.Parallel()
	spec := filingDocument(t)
	assertSchema(t, spec, "ChronicNilDetected",
		reflect.TypeOf(filingChronicNilDetectedDTO{}), nil, true)
	assertSchema(t, spec, "ChronicNilDetectedPeriod",
		reflect.TypeOf(filing.ChronicNilDetectedPeriod{}), nil, true)
	source, schema := filingMessageSourceAndSchema(t, spec, "chronic_nil_detected")
	if source != filing.Source || schema != "ChronicNilDetected" {
		t.Fatalf("chronic_nil_detected = %s %s, want %s ChronicNilDetected",
			source, schema, filing.Source)
	}
	if _, linked := asMap(t, spec["x-catalogue"])["chronic_nil_detected"]; !linked {
		t.Fatal("x-catalogue does not list chronic_nil_detected")
	}
}
