// Package celguard compiles named boolean CEL guards over a pack's declared
// inputs. Guards are type-checked when a pack loads and are not evaluated here.
package celguard

import (
	"fmt"

	"github.com/google/cel-go/cel"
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
}

// Checked returns the type-checked CEL AST. It is nil for an uncompiled guard.
func (g Guard) Checked() *cel.Ast {
	return g.ast
}

// Program returns the compiled CEL program. It is nil for an uncompiled guard.
func (g Guard) Program() cel.Program {
	return g.program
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

		ast, issues := env.Compile(g.Expression)
		if issues != nil && issues.Err() != nil {
			return nil, fmt.Errorf("guard %q: %w", g.Name, issues.Err())
		}
		if ast == nil {
			return nil, fmt.Errorf("guard %q: expression did not type-check", g.Name)
		}
		if ast.OutputType() != cel.BoolType {
			return nil, fmt.Errorf("guard %q: expression type %s is not bool", g.Name, ast.OutputType())
		}
		program, err := env.Program(ast)
		if err != nil {
			return nil, fmt.Errorf("guard %q: compile program: %w", g.Name, err)
		}
		compiled = append(compiled, Guard{
			Name:       g.Name,
			Expression: g.Expression,
			ast:        ast,
			program:    program,
		})
	}
	return compiled, nil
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
