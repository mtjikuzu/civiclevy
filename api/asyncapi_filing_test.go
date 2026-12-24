package api

import (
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
	actions map[string]bool
	entries map[string]bool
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
	c := filingCatalogue{actions: map[string]bool{}, entries: map[string]bool{}}
	channels := asMap(t, spec["channels"])
	for channel, raw := range channels {
		ch := asMap(t, raw)
		if asString(t, ch["address"]) == "" {
			t.Errorf("channel %s has no address", channel)
		}
		rawMessages, exists := ch["messages"]
		if !exists {
			continue
		}
		for name, rawMessage := range asMap(t, rawMessages) {
			message := asMap(t, rawMessage)
			payload := asMap(t, message["payload"])
			ref := asString(t, payload["$ref"])
			if _, err := resolveLocalRefErr(spec, ref); err != nil {
				t.Errorf("%s.%s payload: %v", channel, name, err)
			}
			rawActions, exists := message["x-actions"]
			if !exists {
				continue
			}
			for _, value := range asSlice(t, rawActions) {
				c.actions[asString(t, value)] = true
			}
		}
	}
	for action := range asMap(t, spec["x-catalogue"]) {
		c.entries[action] = true
	}
	return c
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
	for action := range c.entries {
		documented[action] = true
	}
	for action := range documented {
		if !producers[action] {
			gaps = append(gaps, "Filing catalogue entry without producer "+action)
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
