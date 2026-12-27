package api

import (
	"go/ast"
	"go/parser"
	"go/token"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/mtjikuzu/civiclevy/internal/outbox"
)

// Inspect producer declarations independently of the document. The dispatcher
// also constructs subscriptions from pack keys, checked separately for every pack.
func sourceMessages(t *testing.T) ([]string, []string) {
	t.Helper()
	inventory := messageInventory{constants: map[string]string{}}
	for _, pattern := range []string{"../internal/*/*.go", "../cmd/civiclevy/*.go"} {
		paths, err := filepath.Glob(pattern)
		if err != nil || len(paths) == 0 {
			t.Fatalf("%s: %v", pattern, err)
		}
		inspectSourcePaths(t, paths, &inventory)
	}
	var types []string
	for _, expr := range inventory.subscriptions {
		name := subscriptionType(t, inventory.constants, expr)
		if name != "" {
			types = append(types, name)
		}
	}
	return types, inventory.actions
}

func inspectSourcePaths(t *testing.T, paths []string, inventory *messageInventory) {
	t.Helper()
	for _, path := range paths {
		if strings.HasSuffix(path, "_test.go") {
			continue
		}
		file, err := parser.ParseFile(token.NewFileSet(), path, nil, parser.SkipObjectResolution)
		if err != nil {
			t.Fatal(err)
		}
		inventory.inspect(file)
	}
}

func producerName(pkg, name string) bool {
	// Protected reads and refusals are audit-only. Filing and Accounting
	// each publish through their own independently checked catalogue.
	if pkg == "audit" || pkg == "filing" || pkg == "accountingcontract" {
		return false
	}
	return strings.HasPrefix(name, "Action") || strings.HasPrefix(name, "HistoryAction") ||
		strings.Contains(name, "TaskAction") || strings.HasPrefix(name, "FilingInstruction") ||
		(pkg == "outbox" && name == "action") || name == "reviewAction" || strings.HasPrefix(name, "ownershipAction")
}

func stringLiteral(expr ast.Expr) string {
	lit, ok := expr.(*ast.BasicLit)
	if !ok || lit.Kind != token.STRING {
		return ""
	}
	value, _ := strconv.Unquote(lit.Value)
	return value
}

func astName(expr ast.Expr) string {
	switch e := expr.(type) {
	case *ast.Ident:
		return e.Name
	case *ast.SelectorExpr:
		return astName(e.X) + "." + e.Sel.Name
	default:
		return ""
	}
}

func subscriptionType(t *testing.T, constants map[string]string, expr ast.Expr) string {
	t.Helper()
	call, registry := expr.(*ast.CallExpr)
	if registry && astName(call.Fun) == "outbox.EventType" {
		expr = call.Args[0]
		if astName(expr) == "action" { // One subscription per pack notice family.
			return ""
		}
	}
	value := stringLiteral(expr)
	if value == "" {
		value = constants[astName(expr)]
	}
	if value == "" {
		t.Errorf("unresolved subscription %s", astName(expr))
		return ""
	}
	if registry {
		return outbox.EventType(value)
	}
	return value
}

type messageInventory struct {
	constants     map[string]string
	actions       []string
	subscriptions []ast.Expr
}

func (m *messageInventory) inspect(file *ast.File) {
	pkg := file.Name.Name
	ast.Inspect(file, func(node ast.Node) bool {
		switch n := node.(type) {
		case *ast.ValueSpec:
			if len(n.Names) == 1 && len(n.Values) == 1 {
				m.record(pkg, n.Names[0].Name, stringLiteral(n.Values[0]))
			}
		case *ast.AssignStmt:
			if pkg == "registration" && astName(n.Lhs[0]) == "action" {
				m.registrationAction(n)
			}
		case *ast.CompositeLit:
			if pkg == "wiring" {
				m.inspectSubscription(n)
			}
			m.inspectProducer(pkg, n)
		}
		return true
	})
}

// inspectSubscription records one dispatcher Subscription literal from the
// composition root. Subscriptions that explicitly name another module's
// source belong to that module's own catalogue, not the registry contract.
func (m *messageInventory) inspectSubscription(lit *ast.CompositeLit) {
	var eventType, source ast.Expr
	for _, element := range lit.Elts {
		kv, ok := element.(*ast.KeyValueExpr)
		if !ok {
			continue
		}
		switch astName(kv.Key) {
		case "EventType":
			eventType = kv.Value
		case "Source":
			source = kv.Value
		}
	}
	if eventType == nil {
		return
	}
	if source != nil {
		value := stringLiteral(source)
		if value == "" {
			value = m.constants[astName(source)]
		}
		if value != "registry" && value != "urn:civiclevy:registry" {
			return
		}
	}
	m.subscriptions = append(m.subscriptions, eventType)
}

func (m *messageInventory) record(pkg, name, value string) {
	if value == "" {
		return
	}
	m.constants[pkg+"."+name] = value
	if producerName(pkg, name) {
		m.actions = append(m.actions, value)
	}
}

func (m *messageInventory) inspectProducer(pkg string, lit *ast.CompositeLit) {
	if pkg == "filing" {
		return
	}
	switch astName(lit.Type) {
	case "audit.HistoryRecord":
		if !hasTransition(lit) {
			return
		}
	case "TransitionData", "Transition", "Request", "historyInput", "registrationStage",
		"outbox.Transition", "outbox.OwnerNotice", "outbox.SuspensionNotice", "outbox.DeregistrationNotice",
		"outbox.TaskPayload", "outbox.TaskEscalation", "FilingPauseInstruction":
	default:
		return
	}
	for _, element := range lit.Elts {
		kv, ok := element.(*ast.KeyValueExpr)
		if !ok {
			continue
		}
		switch astName(kv.Key) {
		case "Action", "action", "TaskAction", "Instruction", "Kind":
			if value := stringLiteral(kv.Value); value != "" {
				m.actions = append(m.actions, value)
			}
		}
	}
}

func hasTransition(lit *ast.CompositeLit) bool {
	var before, after bool
	for _, item := range lit.Elts {
		kv, ok := item.(*ast.KeyValueExpr)
		if !ok {
			continue
		}
		switch astName(kv.Key) {
		case "PreviousState":
			before = true
		case "NextState":
			after = true
		}
	}
	return before && after
}

// Include actions assigned before the producer builds a history or task row.
// Accreditation uses a bare "status" as a fragment of a derived action.
func (m *messageInventory) registrationAction(stmt *ast.AssignStmt) {
	value := stringLiteral(stmt.Rhs[0])
	if value != "" && value != "status" {
		m.actions = append(m.actions, value)
	}
}
