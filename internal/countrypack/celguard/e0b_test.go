package celguard

import (
	"errors"
	"strings"
	"testing"
)

func mustEvaluateGuardResult(t *testing.T, guards []Guard, vars map[string]any, budget uint64) Result {
	t.Helper()
	results, err := Evaluate(guards, vars, budget)
	if err != nil {
		t.Fatalf("Evaluate(guards, vars, %d) error = %v, want nil", budget, err)
	}
	if len(results) != 1 {
		t.Fatalf("Evaluate results = %d, want 1", len(results))
	}
	return results[0]
}

// TestE0bGuardEvaluationCostLimitBoundary proves a guard passes exactly at its
// reported cost and stops one unit below it with a cost-limit refusal.
func TestE0bGuardEvaluationCostLimitBoundary(t *testing.T) {
	t.Parallel()
	_ = t.Context()

	guards, err := Compile(
		[]Input{{Name: "flag", Type: "bool"}, {Name: "count", Type: "int"}},
		[]Guard{{Name: "enough", Expression: "flag && count > 10"}},
	)
	if err != nil {
		t.Fatalf("Compile valid guard = %v, want nil", err)
	}
	vars := map[string]any{"flag": true, "count": 20}
	result := mustEvaluateGuardResult(t, guards, vars, 1000)
	if !result.Passed || result.Cost == 0 {
		t.Fatalf("generous evaluation result = %+v, want passed with positive cost", result)
	}
	cost := result.Cost

	atLimit := mustEvaluateGuardResult(t, guards, vars, cost)
	if atLimit.Passed != result.Passed || atLimit.Cost != cost {
		t.Fatalf("at-limit result = %+v, want %+v", atLimit, result)
	}

	_, err = Evaluate(guards, vars, cost-1)
	if !errors.Is(err, ErrCostLimit) {
		t.Fatalf("one unit over limit error = %v, want ErrCostLimit", err)
	}
	var limitErr *CostLimitError
	if !errors.As(err, &limitErr) {
		t.Fatalf("one unit over limit error = %T, want *CostLimitError", err)
	}
	if limitErr.Guard != "enough" || limitErr.Limit != cost-1 || limitErr.Used <= cost-1 {
		t.Fatalf("cost limit error = %+v, want guard enough over limit %d", limitErr, cost-1)
	}
}

// TestE0bAccumulatedGuardCostStopsEvaluation proves accumulated guard cost is
// checked between guards and later guards do not run after the limit is hit.
func TestE0bAccumulatedGuardCostStopsEvaluation(t *testing.T) {
	t.Parallel()
	_ = t.Context()

	guards, err := Compile(
		[]Input{{Name: "flag", Type: "bool"}, {Name: "count", Type: "int"}},
		[]Guard{
			{Name: "first", Expression: "flag"},
			{Name: "second", Expression: "flag && count > 10"},
			{Name: "third", Expression: "!flag"},
		},
	)
	if err != nil {
		t.Fatalf("Compile valid guards = %v, want nil", err)
	}
	vars := map[string]any{"flag": true, "count": 20}
	all, err := Evaluate(guards, vars, 1000)
	if err != nil {
		t.Fatalf("Evaluate all guards = %v, want nil", err)
	}
	if len(all) != 3 || !all[0].Passed || !all[1].Passed || all[2].Passed {
		t.Fatalf("all results = %+v, want true, true, false", all)
	}
	if all[0].Cost == 0 || all[1].Cost == 0 || all[2].Cost == 0 {
		t.Fatalf("results missing reported cost: %+v", all)
	}

	exact := all[0].Cost + all[1].Cost + all[2].Cost
	if results, err := Evaluate(guards, vars, exact); err != nil || len(results) != 3 {
		t.Fatalf("Evaluate at exact total cost = %d results err = %v, want 3 nil", len(results), err)
	}

	results, err := Evaluate(guards, vars, exact-1)
	if !errors.Is(err, ErrCostLimit) {
		t.Fatalf("Evaluate one unit below total cost error = %v, want ErrCostLimit", err)
	}
	if len(results) != 2 {
		t.Fatalf("partial results = %d, want 2 before the over-limit guard", len(results))
	}
	var limitErr *CostLimitError
	if !errors.As(err, &limitErr) || limitErr.Guard != "third" {
		t.Fatalf("limit error = %+v, want guard third", limitErr)
	}
}

// TestE0bGuardEvaluationIsDeterministic proves repeated evaluations with the
// same inputs report the same result and cost without side effects.
func TestE0bGuardEvaluationIsDeterministic(t *testing.T) {
	t.Parallel()
	_ = t.Context()

	guards, err := Compile(
		[]Input{{Name: "flag", Type: "bool"}},
		[]Guard{{Name: "same", Expression: "flag"}},
	)
	if err != nil {
		t.Fatalf("Compile guard = %v, want nil", err)
	}
	vars := map[string]any{"flag": true}
	first := mustEvaluateGuardResult(t, guards, vars, 100)
	for i := 0; i < 5; i++ {
		next := mustEvaluateGuardResult(t, guards, vars, 100)
		if next != first {
			t.Fatalf("evaluation %d = %+v, want deterministic %+v", i, next, first)
		}
	}
}

// TestE0bGuardEvaluationErrorsAreNamed proves uncompiled and failing guards
// return errors naming the guard instead of panicking.
func TestE0bGuardEvaluationErrorsAreNamed(t *testing.T) {
	t.Parallel()
	_ = t.Context()

	if _, err := (Guard{Name: "missing", Expression: "flag"}).Evaluate(map[string]any{}, 10); err == nil ||
		!strings.Contains(err.Error(), "missing") {
		t.Fatalf("Evaluate uncompiled guard error = %v, want name missing", err)
	}
	compiled, err := Compile(
		[]Input{{Name: "flag", Type: "bool"}},
		[]Guard{{Name: "working", Expression: "flag"}},
	)
	if err != nil {
		t.Fatalf("Compile guard = %v, want nil", err)
	}
	if _, err := compiled[0].Evaluate(map[string]any{}, 10); err == nil ||
		!strings.Contains(err.Error(), "working") {
		t.Fatalf("Evaluate guard with missing input error = %v, want name working", err)
	}
	if results, err := Evaluate(nil, nil, 10); err != nil || len(results) != 0 {
		t.Fatalf("Evaluate no guards = %+v, %v; want empty nil", results, err)
	}
}
