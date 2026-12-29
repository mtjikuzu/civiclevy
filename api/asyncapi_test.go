package api

import (
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/mtjikuzu/civiclevy/internal/clearance"
	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/domain"
	"github.com/mtjikuzu/civiclevy/internal/outbound"
	"github.com/mtjikuzu/civiclevy/internal/outbox"
	"github.com/mtjikuzu/civiclevy/internal/registration"
)

type outboundCatalogue struct {
	types, actions, fields map[string]bool
}

func outboundDocument(t *testing.T) map[string]any {
	t.Helper()
	data, err := os.ReadFile("asyncapi.yaml")
	if err != nil {
		t.Fatal(err)
	}
	raw, err := parseYAML(data)
	if err != nil {
		t.Fatal(err)
	}
	return asMap(t, raw)
}

func contractObject(t *testing.T, spec map[string]any, ref string) map[string]any {
	t.Helper()
	return asMap(t, resolveLocalRef(t, spec, ref))
}

func TestEventLinksTwoDestinationsAndTaskToChannelsAndSchemas(t *testing.T) {
	t.Parallel()
	spec := outboundDocument(t)
	links := contractObject(t, spec, "#/x-catalogue")
	var got []string
	for _, v := range asSlice(t, links["deregistration_notice"]) {
		ref := asString(t, v)
		channel, _, ok := strings.Cut(ref, "/messages/")
		if !ok {
			t.Fatal(ref)
		}
		address := asString(t, contractObject(t, spec, channel)["address"])
		message := contractObject(t, spec, ref)
		schema := asString(t, asMap(t, message["payload"])["$ref"])
		contractObject(t, spec, schema)
		got = append(got, address+" "+schema)
	}
	want := []string{
		"registry.outbox #/components/schemas/Event",
		"filing.instructions #/components/schemas/FinalPeriod",
		"accounting.instructions #/components/schemas/RefundRequest",
		"clearance.tasks #/components/schemas/RefundTask",
	}
	if !slices.Equal(got, want) {
		t.Errorf("linked messages = %v, want %v", got, want)
	}
}

func TestOutboundContractReportsAllThreeGaps(t *testing.T) {
	t.Parallel()
	c := readCatalogue(t, outboundDocument(t))
	// Remove independent entries and run the same inventory used in CI.
	delete(c.types, outbox.RefundClearanceEventType)
	delete(c.actions, outbox.ActionLegalAdviceReferred)
	delete(c.fields, "tax_type")
	types, actions := sourceMessages(t)
	gaps := c.gaps(types, actions, []string{"Request {reference} for {tax_type}"})
	want := []string{
		"undocumented subscribed type " + outbox.RefundClearanceEventType,
		"undocumented producer action " + outbox.ActionLegalAdviceReferred,
		"undeclared template field tax_type",
	}
	if !slices.Equal(gaps, want) {
		t.Errorf("got %v, want %v", gaps, want)
	}
}

func (c outboundCatalogue) gaps(types, actions, bodies []string) []string {
	var gaps []string
	for _, name := range types {
		if !c.types[name] {
			gaps = append(gaps, "undocumented subscribed type "+name)
		}
	}
	for _, action := range actions {
		if !c.actions[action] {
			gaps = append(gaps, "undocumented producer action "+action)
		}
	}
	field := regexp.MustCompile(`\{([^{}]+)\}`)
	for _, body := range bodies {
		for _, match := range field.FindAllStringSubmatch(body, -1) {
			if !c.fields[match[1]] {
				gaps = append(gaps, "undeclared template field "+match[1])
			}
		}
	}
	return gaps
}

func TestOutboundContractCoversSubscriptionsProducersAndPacks(t *testing.T) {
	t.Parallel()
	c := readCatalogue(t, outboundDocument(t))
	types, actions := sourceMessages(t)
	for _, gap := range c.gaps(types, actions, nil) {
		t.Error(gap)
	}
	files, err := filepath.Glob("../internal/countrypack/packs/*.json")
	if err != nil || len(files) == 0 {
		t.Fatalf("country packs: %v (%v)", files, err)
	}
	for _, file := range files {
		data, err := os.ReadFile(file)
		if err != nil {
			t.Fatal(err)
		}
		// Read even invalid templates so pack validation cannot hide other gaps.
		var pack countrypack.Pack
		if err := json.Unmarshal(data, &pack); err != nil {
			t.Fatal(err)
		}
		for action, family := range pack.Notices {
			if strings.HasPrefix(action, "filing_") {
				// Filing notice families are documented in asyncapi-filing.yaml.
				continue
			}
			var bodies []string
			for _, tmpl := range family.Templates {
				bodies = append(bodies, tmpl.Body)
			}
			for _, gap := range noticeGaps(t, c, action, bodies) {
				t.Errorf("%s %s: %s", file, action, gap)
			}
		}
	}
}

func noticeGaps(t *testing.T, registry outboundCatalogue, action string, bodies []string) []string {
	t.Helper()
	switch {
	case registration.IsChargeNoticeFamily(action) || action == registration.StatementNoticeFamily:
		return catalogueNoticeGaps(t, readEventCatalogue(t, accountingCatalogue), action, bodies, "Accounting")
	case registration.IsPaymentNoticeFamily(action):
		return catalogueNoticeGaps(t, readEventCatalogue(t, paymentsCatalogue), action, bodies, "Payments")
	default:
		return registry.gaps([]string{outbox.EventType(action)}, nil, bodies)
	}
}

func catalogueNoticeGaps(t *testing.T, spec map[string]any, action string, bodies []string, owner string) []string {
	t.Helper()
	message := accountingNoticeMessage(t, spec, action)
	if message == nil {
		return []string{"missing " + owner + " notice family " + action}
	}
	c := outboundCatalogue{fields: map[string]bool{}}
	for _, key := range stringList(t, message["x-notice-fields"]) {
		c.fields[key] = true
	}
	return c.gaps(nil, nil, bodies)
}

func accountingNoticeMessage(t *testing.T, spec map[string]any, action string) map[string]any {
	t.Helper()
	for _, channel := range asMap(t, spec["channels"]) {
		for _, raw := range asMap(t, asMap(t, channel)["messages"]) {
			message := asMap(t, raw)
			if message["x-notice-family"] == action || slices.Contains(stringList(t, message["x-notice-families"]), action) {
				return message
			}
		}
	}
	return nil
}

func readCatalogue(t *testing.T, spec map[string]any) outboundCatalogue {
	t.Helper()
	c := outboundCatalogue{map[string]bool{}, map[string]bool{}, map[string]bool{}}
	c.types[asString(t, contractObject(t, spec, "#/channels/outbox")["x-subscription"])] = true
	for field := range contractObject(t, spec, "#/components/schemas/NoticeFields/properties") {
		c.fields[field] = true
	}
	for channel, raw := range asMap(t, spec["channels"]) {
		ch := asMap(t, raw)
		if asString(t, ch["address"]) == "" {
			t.Error(channel)
		}
		c.addMessages(t, spec, channel, asMap(t, ch["messages"]))
	}
	validateCatalogueLinks(t, spec)
	return c
}

func (c outboundCatalogue) addMessages(t *testing.T, spec map[string]any, channel string, messages map[string]any) {
	t.Helper()
	for name, m := range messages {
		message := asMap(t, m)
		schema := asString(t, asMap(t, message["payload"])["$ref"])
		if len(contractObject(t, spec, schema)) == 0 {
			t.Errorf("empty schema for %s", name)
		}
		for _, v := range asSlice(t, message["x-actions"]) {
			action := asString(t, v)
			c.actions[action] = true
			if channel == "outbox" {
				c.types[outbox.EventType(action)] = true
			}
		}
		if typ, ok := message["x-event-type"].(string); ok {
			c.types[typ] = true
		}
	}
}

func validateCatalogueLinks(t *testing.T, spec map[string]any) {
	t.Helper()
	for action, links := range asMap(t, spec["x-catalogue"]) {
		messages := asSlice(t, links)
		if len(messages) == 0 {
			t.Errorf("empty catalogue entry for %s", action)
		}
		for i, link := range messages {
			ref := asString(t, link)
			message := contractObject(t, spec, ref)
			if i == 0 && !slices.Contains(stringList(t, message["x-actions"]), action) {
				t.Errorf("%s: first message %s does not declare the event", action, ref)
			}
			if !strings.HasPrefix(ref, "#/channels/") || message["payload"] == nil {
				t.Errorf("%s: invalid message %s", action, ref)
			}
		}
	}
}

type stubPeriodSchema struct {
	domain.PayloadSchema
	Reference        string                `json:"reference"`
	EventID          string                `json:"event_id"`
	Amendment        string                `json:"amendment"`
	Taxpayer         string                `json:"taxpayer"`
	PreviousYearEnd  string                `json:"previous_year_end"`
	NewYearEnd       string                `json:"new_year_end"`
	EffectiveDate    string                `json:"effective_date,omitempty"`
	TaxpayerRevision int                   `json:"taxpayer_revision"`
	Instruction      string                `json:"instruction"`
	CreatedAt        time.Time             `json:"created_at"`
	YearEndPeriod    *domain.YearEndPeriod `json:"transitional_period,omitempty"`
}

func TestOutboundContractSchemasMatchMessages(t *testing.T) {
	t.Parallel()
	spec := outboundDocument(t)
	if spec["asyncapi"] != "3.1.0" || asString(t, asMap(t, spec["info"])["version"]) == "" {
		t.Error("missing AsyncAPI or catalogue version")
	}
	for name, raw := range contractObject(t, spec, "#/components/schemas") {
		validateSchema(spec, asMap(t, raw), name, 0, map[string]bool{}, t.Errorf)
	}
	for name, dto := range map[string]any{
		"Event": outbox.Event{}, "TransitionData": outbox.TransitionData{}, "TaskPayload": outbox.TaskPayload{},
		"TaskNotice": clearance.TaskNotice{}, "Request": outbound.Request{}, "YearEndPeriod": domain.YearEndPeriod{},
		"Pause": registration.FilingPauseInstruction{}, "StubPeriod": stubPeriodSchema{},
		"FinalPeriod": registration.FilingFinalPeriodInstruction{}, "PeriodTarget": registration.FilingPeriodTarget{},
		"Return": registration.FilingReturn{}, "Restore": registration.FilingRestoreInstruction{},
		"RestoreTarget": registration.FilingRestoreTarget{}, "RefundRequest": registration.DeregistrationRefundRequest{},
	} {
		assertSchema(t, spec, name, reflect.TypeOf(dto), nil, true)
	}
}
