package celguard

import (
	"strings"
	"testing"

	"github.com/google/cel-go/cel"
)

func TestCompileRetainsCheckedProgram(t *testing.T) {
	t.Parallel()
	_ = t.Context()

	inputs := []Input{
		{Name: "flag", Type: "bool"},
		{Name: "count", Type: "int"},
	}
	defs := []Guard{
		{Name: "enough", Expression: "flag && count > 0"},
	}
	guards, err := Compile(inputs, defs)
	if err != nil {
		t.Fatalf("Compile valid guards = %v, want nil", err)
	}
	if len(guards) != 1 {
		t.Fatalf("compiled guards = %d, want 1", len(guards))
	}
	got := guards[0]
	if got.Name != "enough" || got.Expression != "flag && count > 0" {
		t.Fatalf("compiled guard = %+v, want original name and expression", got)
	}
	if got.Checked() == nil {
		t.Fatal("checked AST is nil")
	}
	if got.Checked().OutputType() != cel.BoolType {
		t.Fatalf("output type = %s, want bool", got.Checked().OutputType())
	}
	if got.Program() == nil {
		t.Fatal("compiled program is nil")
	}
}

func TestCompileNoGuards(t *testing.T) {
	t.Parallel()
	_ = t.Context()

	guards, err := Compile(nil, nil)
	if err != nil {
		t.Fatalf("Compile no guards = %v, want nil", err)
	}
	if len(guards) != 0 {
		t.Fatalf("compiled guards = %d, want 0", len(guards))
	}
}

func TestCompileRejectsInvalidGuards(t *testing.T) {
	t.Parallel()
	_ = t.Context()

	inputs := []Input{{Name: "flag", Type: "bool"}}
	tests := []struct {
		name      string
		guards    []Guard
		wantGuard string
		wantText  string
	}{
		{
			name:      "syntax error",
			guards:    []Guard{{Name: "broken_syntax", Expression: "flag =="}},
			wantGuard: "broken_syntax",
		},
		{
			name:      "undeclared field",
			guards:    []Guard{{Name: "uses_unknown", Expression: "flag && missing"}},
			wantGuard: "uses_unknown",
		},
		{
			name:      "non boolean",
			guards:    []Guard{{Name: "non_bool", Expression: "1 + 1"}},
			wantGuard: "non_bool",
			wantText:  "is not bool",
		},
		{
			name:      "type mismatch",
			guards:    []Guard{{Name: "bool_equals_int", Expression: "flag == 1"}},
			wantGuard: "bool_equals_int",
		},
		{
			name:      "duplicate name",
			guards:    []Guard{{Name: "dup", Expression: "flag"}, {Name: "dup", Expression: "!flag"}},
			wantGuard: "dup",
			wantText:  "duplicate",
		},
		{
			name:     "empty name",
			guards:   []Guard{{Name: "", Expression: "flag"}},
			wantText: "guard name is empty",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			_ = t.Context()
			_, err := Compile(inputs, tt.guards)
			if err == nil {
				t.Fatal("Compile invalid guard = nil, want error")
			}
			if tt.wantGuard != "" && !strings.Contains(err.Error(), tt.wantGuard) {
				t.Fatalf("error %q does not name guard %q", err, tt.wantGuard)
			}
			if tt.wantText != "" && !strings.Contains(err.Error(), tt.wantText) {
				t.Fatalf("error %q does not contain %q", err, tt.wantText)
			}
		})
	}
}

func TestCompileRejectsInvalidInputs(t *testing.T) {
	t.Parallel()
	_ = t.Context()

	tests := []struct {
		name    string
		inputs  []Input
		wantSub string
	}{
		{
			name:    "empty name",
			inputs:  []Input{{Name: "", Type: "bool"}},
			wantSub: "input name is empty",
		},
		{
			name:    "duplicate name",
			inputs:  []Input{{Name: "flag", Type: "bool"}, {Name: "flag", Type: "int"}},
			wantSub: "duplicate",
		},
		{
			name:    "unsupported type",
			inputs:  []Input{{Name: "thing", Type: "object"}},
			wantSub: "unsupported type",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			_ = t.Context()
			_, err := Compile(tt.inputs, nil)
			if err == nil {
				t.Fatal("Compile invalid input = nil, want error")
			}
			if !strings.Contains(err.Error(), tt.wantSub) {
				t.Fatalf("error %q does not contain %q", err, tt.wantSub)
			}
		})
	}
}

func TestTypeForSupportsScalarTypes(t *testing.T) {
	t.Parallel()
	_ = t.Context()

	tests := []struct {
		name string
		want *cel.Type
	}{
		{name: "bool", want: cel.BoolType},
		{name: "int", want: cel.IntType},
		{name: "uint", want: cel.UintType},
		{name: "double", want: cel.DoubleType},
		{name: "string", want: cel.StringType},
		{name: "bytes", want: cel.BytesType},
		{name: "timestamp", want: cel.TimestampType},
		{name: "duration", want: cel.DurationType},
		{name: "dyn", want: cel.DynType},
	}
	for _, tt := range tests {
		got, err := typeFor(tt.name)
		if err != nil {
			t.Fatalf("typeFor(%q) error = %v", tt.name, err)
		}
		if got != tt.want {
			t.Fatalf("typeFor(%q) = %s, want %s", tt.name, got, tt.want)
		}
	}
	if _, err := typeFor("unknown"); err == nil {
		t.Fatal("typeFor(unknown) = nil, want error")
	}
}

func TestCompileRejectsDecimalLiteralsNamingGuard(t *testing.T) {
	t.Parallel()
	inputs := []Input{
		{Name: "amount", Type: "int"},
		{Name: "flag", Type: "bool"},
	}
	for _, tc := range []struct {
		name       string
		expression string
	}{
		{name: "compare with decimal", expression: "amount > 0.05"},
		{name: "bare decimal comparison", expression: "0.05 > 0.01"},
		{name: "decimal in list", expression: "flag && [1.5].exists(x, x > 1)"},
		{name: "negative decimal", expression: "amount > -0.5"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			_, err := Compile(inputs, []Guard{{Name: "money_guard", Expression: tc.expression}})
			if err == nil {
				t.Fatal("Compile decimal guard = nil, want error")
			}
			if !strings.Contains(err.Error(), "money_guard") || !strings.Contains(err.Error(), "decimal literal") {
				t.Fatalf("error %q does not name guard and decimal literal", err)
			}
		})
	}
	if _, err := Compile(inputs, []Guard{{Name: "whole_guard", Expression: "amount > 5 && flag"}}); err != nil {
		t.Fatalf("Compile whole-number guard = %v, want nil", err)
	}
}

func TestGuardIdentifiersReturnsSortedNames(t *testing.T) {
	t.Parallel()
	inputs := []Input{
		{Name: "beta", Type: "int"},
		{Name: "alpha", Type: "int"},
	}
	guards, err := Compile(inputs, []Guard{{
		Name:       "ordered",
		Expression: "beta + alpha > 0",
	}})
	if err != nil {
		t.Fatalf("Compile: %v", err)
	}
	got := guards[0].Identifiers()
	if strings.Join(got, ",") != "alpha,beta" {
		t.Fatalf("Identifiers = %v, want [alpha beta]", got)
	}
	if uncompiled := (Guard{}).Identifiers(); uncompiled != nil {
		t.Fatalf("uncompiled Identifiers = %v, want nil", uncompiled)
	}
	if standalone := func() []string {
		var zero Guard
		return zero.Identifiers()
	}(); standalone != nil {
		t.Fatalf("zero guard Identifiers = %v", standalone)
	}
}

func TestDecimalLiteralWalksEveryExpressionKind(t *testing.T) {
	t.Parallel()
	inputs := []Input{{Name: "flag", Type: "bool"}}
	for _, tc := range []struct {
		name       string
		expression string
	}{
		{name: "member target", expression: "(0.5).string() == '0.5'"},
		{name: "call argument", expression: "size([1.5]) > 0"},
		{name: "map value", expression: "{'x': 1.5}.size() > 0"},
		{name: "map key", expression: "{1.5: 'x'}.size() > 0"},
		{name: "select operand", expression: "Foo{bar: 1}.bar == 1.5"},
		{name: "struct field", expression: "Foo{bar: 0.5}.bar > 0.0"},
		{name: "comprehension result", expression: "[1].exists(x, x > 0.5)"},
		{name: "list element", expression: "[1, 2.5].size() > 0"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			_, err := Compile(inputs, []Guard{{Name: "decimal_guard", Expression: tc.expression}})
			if err == nil || !strings.Contains(err.Error(), "decimal literal") {
				t.Fatalf("Compile(%q) error = %v, want decimal literal", tc.expression, err)
			}
		})
	}
}

func TestIdentifiersWalkEveryExpressionKind(t *testing.T) {
	t.Parallel()
	inputs := []Input{
		{Name: "alpha", Type: "int"},
		{Name: "beta", Type: "int"},
		{Name: "text", Type: "string"},
		{Name: "prefix", Type: "string"},
		{Name: "thing", Type: "dyn"},
	}
	for _, tc := range []struct {
		name       string
		expression string
		want       string
	}{
		{name: "member call", expression: "text.startsWith(prefix)", want: "prefix,text"},
		{name: "call arguments", expression: "alpha + beta > 0", want: "alpha,beta"},
		{name: "list and comprehension", expression: "[alpha, beta].exists(x, x > alpha)", want: "alpha,beta"},
		{name: "map and select", expression: "{'k': alpha}['k'] > 0", want: "alpha"},
		{name: "field select", expression: "thing.field == 1", want: "thing"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			compiled, err := Compile(inputs, []Guard{{Name: "idents", Expression: tc.expression}})
			if err != nil {
				t.Fatalf("Compile(%q): %v", tc.expression, err)
			}
			if got := strings.Join(compiled[0].Identifiers(), ","); got != tc.want {
				t.Fatalf("Identifiers(%q) = %s, want %s", tc.expression, got, tc.want)
			}
		})
	}
}
