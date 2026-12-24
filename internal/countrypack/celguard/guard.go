// Package celguard compiles named boolean CEL guards over a pack's declared
// inputs. Guards are type-checked when a pack loads and are evaluated without
// I/O under a per-evaluation cost limit.
package celguard

import (
	"errors"
	"fmt"
	"sort"
	"strings"

	"github.com/google/cel-go/cel"
	celast "github.com/google/cel-go/common/ast"
	"github.com/google/cel-go/common/types"
	"github.com/google/cel-go/interpreter"
)

// Input declares one named input in a pack's guard input schema. Type is a
// CEL type name such as bool, int, string or timestamp.
type Input struct {
	Name string `json:"name"`
	Type string `json:"type"`
}

// Guard is a named CEL expression. Compile fills in the type-checked AST and
// compiled program; the compiled form is retained for later use.
type Guard struct {
	Name       string `json:"name"`
	Expression string `json:"expression"`

	ast     *cel.Ast
	program cel.Program
	env     *cel.Env
}

// Result is the outcome of evaluating one guard, including the actual cost
// reported by the runtime in abstract cost units.
type Result struct {
	Name   string
	Passed bool
	Cost   uint64
}

// ErrCostLimit is wrapped by CostLimitError when a guard evaluation stops
// because the accumulated cost would exceed the caller's budget.
var ErrCostLimit = errors.New("guard cost limit exceeded")

// CostLimitError reports that guard evaluation stopped at the supplied cost
// limit. Guard names the guard whose evaluation crossed the limit.
type CostLimitError struct {
	Guard string
	Limit uint64
	Used  uint64
}

// Error implements the error interface.
func (e *CostLimitError) Error() string {
	return fmt.Sprintf("guard %q: %v (%d of %d units)", e.Guard, ErrCostLimit, e.Used, e.Limit)
}

// Unwrap exposes ErrCostLimit for errors.Is checks.
func (e *CostLimitError) Unwrap() error {
	return ErrCostLimit
}

// Checked returns the type-checked CEL AST. It is nil for an uncompiled guard.
func (g Guard) Checked() *cel.Ast {
	return g.ast
}

// Program returns the compiled CEL program. It is nil for an uncompiled guard.
func (g Guard) Program() cel.Program {
	return g.program
}

// Identifiers returns the sorted identifier names referenced by the guard's
// checked expression. It returns nil for an uncompiled guard.
func (g Guard) Identifiers() []string {
	if g.ast == nil || g.ast.NativeRep() == nil {
		return nil
	}
	names := make(map[string]bool)
	collectIdentifiers(g.ast.NativeRep().Expr(), names, nil)
	out := make([]string, 0, len(names))
	for name := range names {
		out = append(out, name)
	}
	sort.Strings(out)
	return out
}

// Compile builds a CEL environment from inputs, parses and type-checks each
// guard, requires a boolean result, and returns the compiled guards. Any error
// caused by a guard names that guard.
func Compile(inputs []Input, guards []Guard) ([]Guard, error) {
	opts, err := variableOptions(inputs)
	if err != nil {
		return nil, err
	}
	env, err := cel.NewEnv(opts...)
	if err != nil {
		return nil, fmt.Errorf("build CEL environment: %w", err)
	}

	compiled := make([]Guard, 0, len(guards))
	seen := make(map[string]bool, len(guards))
	for _, g := range guards {
		if g.Name == "" {
			return nil, fmt.Errorf("guard name is empty")
		}
		if seen[g.Name] {
			return nil, fmt.Errorf("guard %q: duplicate name", g.Name)
		}
		seen[g.Name] = true

		compiledGuard, err := compileGuard(env, g)
		if err != nil {
			return nil, err
		}
		compiled = append(compiled, compiledGuard)
	}
	return compiled, nil
}

// compileGuard parses, type-checks and compiles one guard into env.
func compileGuard(env *cel.Env, g Guard) (Guard, error) {
	parsed, issues := env.Parse(g.Expression)
	if issues != nil && issues.Err() != nil {
		return Guard{}, fmt.Errorf("guard %q: %w", g.Name, issues.Err())
	}
	if parsed == nil {
		return Guard{}, fmt.Errorf("guard %q: expression did not parse", g.Name)
	}
	if containsDecimalLiteral(parsed.NativeRep().Expr()) {
		return Guard{}, fmt.Errorf("guard %q: decimal literal not allowed; money is whole minor units", g.Name)
	}
	ast, issues := env.Check(parsed)
	if issues != nil && issues.Err() != nil {
		return Guard{}, fmt.Errorf("guard %q: %w", g.Name, issues.Err())
	}
	if ast == nil {
		return Guard{}, fmt.Errorf("guard %q: expression did not type-check", g.Name)
	}
	if ast.OutputType() != cel.BoolType {
		return Guard{}, fmt.Errorf("guard %q: expression type %s is not bool", g.Name, ast.OutputType())
	}
	program, err := env.Program(ast, cel.CostTracking(nil))
	if err != nil {
		return Guard{}, fmt.Errorf("guard %q: compile program: %w", g.Name, err)
	}
	return Guard{
		Name:       g.Name,
		Expression: g.Expression,
		ast:        ast,
		program:    program,
		env:        env,
	}, nil
}

// Evaluate evaluates one compiled guard against vars using at most budget
// cost units. It stops as soon as the guard's runtime cost exceeds budget.
func (g Guard) Evaluate(vars map[string]any, budget uint64) (Result, error) {
	if g.ast == nil || g.env == nil {
		return Result{}, fmt.Errorf("guard %q: not compiled", g.Name)
	}
	program, err := g.env.Program(g.ast, cel.CostTracking(nil), cel.CostLimit(budget))
	if err != nil {
		return Result{}, fmt.Errorf("guard %q: compile program: %w", g.Name, err)
	}
	out, details, err := program.Eval(vars)
	if err != nil {
		var cancelled interpreter.EvalCancelledError
		if errors.As(err, &cancelled) && cancelled.Cause == interpreter.CostLimitExceeded {
			used := budget + 1
			if details != nil && details.ActualCost() != nil {
				used = *details.ActualCost()
			}
			return Result{}, &CostLimitError{Guard: g.Name, Limit: budget, Used: used}
		}
		return Result{}, fmt.Errorf("guard %q: evaluate: %w", g.Name, err)
	}
	if details == nil || details.ActualCost() == nil {
		return Result{}, fmt.Errorf("guard %q: cost was not reported", g.Name)
	}
	if out == nil {
		return Result{}, fmt.Errorf("guard %q: result is missing", g.Name)
	}
	passed, ok := out.Value().(bool)
	if !ok {
		return Result{}, fmt.Errorf("guard %q: result is not bool", g.Name)
	}
	return Result{Name: g.Name, Passed: passed, Cost: *details.ActualCost()}, nil
}

// Evaluate evaluates guards in order against vars and stops immediately when
// the accumulated cost exceeds budget. Each evaluated guard reports its cost.
func Evaluate(guards []Guard, vars map[string]any, budget uint64) ([]Result, error) {
	results := make([]Result, 0, len(guards))
	var used uint64
	for _, g := range guards {
		remaining := budget - used
		result, err := g.Evaluate(vars, remaining)
		if err != nil {
			var limit *CostLimitError
			if errors.As(err, &limit) {
				limit.Limit = budget
				limit.Used = used + limit.Used
			}
			return results, err
		}
		used += result.Cost
		results = append(results, result)
	}
	return results, nil
}

func variableOptions(inputs []Input) ([]cel.EnvOption, error) {
	opts := make([]cel.EnvOption, 0, len(inputs))
	seen := make(map[string]bool, len(inputs))
	for _, in := range inputs {
		if in.Name == "" {
			return nil, fmt.Errorf("input name is empty")
		}
		if seen[in.Name] {
			return nil, fmt.Errorf("input %q: duplicate name", in.Name)
		}
		seen[in.Name] = true
		t, err := typeFor(in.Type)
		if err != nil {
			return nil, fmt.Errorf("input %q: %w", in.Name, err)
		}
		opts = append(opts, cel.Variable(in.Name, t))
	}
	return opts, nil
}

func typeFor(name string) (*cel.Type, error) {
	switch name {
	case "bool":
		return cel.BoolType, nil
	case "int":
		return cel.IntType, nil
	case "uint":
		return cel.UintType, nil
	case "double":
		return cel.DoubleType, nil
	case "string":
		return cel.StringType, nil
	case "bytes":
		return cel.BytesType, nil
	case "timestamp":
		return cel.TimestampType, nil
	case "duration":
		return cel.DurationType, nil
	case "dyn":
		return cel.DynType, nil
	default:
		return nil, fmt.Errorf("unsupported type %q", name)
	}
}

func containsDecimalLiteral(e celast.Expr) bool {
	if e == nil {
		return false
	}
	if e.Kind() == celast.LiteralKind {
		_, ok := e.AsLiteral().(types.Double)
		return ok
	}
	for _, child := range childExpressions(e) {
		if containsDecimalLiteral(child) {
			return true
		}
	}
	return false
}

func childExpressions(e celast.Expr) []celast.Expr {
	switch e.Kind() {
	case celast.CallKind:
		return callChildren(e.AsCall())
	case celast.ListKind:
		return e.AsList().Elements()
	case celast.MapKind:
		return mapChildren(e.AsMap())
	case celast.SelectKind:
		return []celast.Expr{e.AsSelect().Operand()}
	case celast.StructKind:
		return structChildren(e.AsStruct())
	case celast.ComprehensionKind:
		comp := e.AsComprehension()
		return []celast.Expr{
			comp.IterRange(), comp.AccuInit(), comp.LoopCondition(), comp.LoopStep(), comp.Result(),
		}
	default:
		return nil
	}
}

func callChildren(call celast.CallExpr) []celast.Expr {
	children := make([]celast.Expr, 0, len(call.Args())+1)
	if call.IsMemberFunction() {
		children = append(children, call.Target())
	}
	return append(children, call.Args()...)
}

func mapChildren(m celast.MapExpr) []celast.Expr {
	children := make([]celast.Expr, 0, len(m.Entries())*2)
	for _, entry := range m.Entries() {
		pair := entry.AsMapEntry()
		children = append(children, pair.Key(), pair.Value())
	}
	return children
}

func structChildren(s celast.StructExpr) []celast.Expr {
	children := make([]celast.Expr, 0, len(s.Fields()))
	for _, entry := range s.Fields() {
		children = append(children, entry.AsStructField().Value())
	}
	return children
}

func collectIdentifiers(e celast.Expr, names map[string]bool, locals map[string]bool) {
	if e == nil {
		return
	}
	if e.Kind() == celast.IdentKind {
		name := e.AsIdent()
		if !locals[name] && !strings.HasPrefix(name, "@") {
			names[name] = true
		}
		return
	}
	if e.Kind() == celast.ComprehensionKind {
		collectComprehensionIdentifiers(e.AsComprehension(), names, locals)
		return
	}
	for _, child := range childExpressions(e) {
		collectIdentifiers(child, names, locals)
	}
}

func collectComprehensionIdentifiers(comp celast.ComprehensionExpr, names, locals map[string]bool) {
	collectIdentifiers(comp.IterRange(), names, locals)
	inner := copyLocals(locals)
	inner[comp.IterVar()] = true
	inner[comp.AccuVar()] = true
	if comp.HasIterVar2() {
		inner[comp.IterVar2()] = true
	}
	collectIdentifiers(comp.AccuInit(), names, inner)
	collectIdentifiers(comp.LoopCondition(), names, inner)
	collectIdentifiers(comp.LoopStep(), names, inner)
	collectIdentifiers(comp.Result(), names, inner)
}

func copyLocals(locals map[string]bool) map[string]bool {
	inner := make(map[string]bool, len(locals)+3)
	for name := range locals {
		inner[name] = true
	}
	return inner
}
