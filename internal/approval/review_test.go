package approval

import (
	"testing"

	"github.com/mtjikuzu/civiclevy/internal/domain"
)

func money(t *testing.T, minor int64) *domain.Money {
	t.Helper()
	m, err := domain.NewMoney("EX", 2, minor)
	if err != nil {
		t.Fatal(err)
	}
	return &m
}

func fixture(t *testing.T) Review {
	t.Helper()
	return Review{
		Roles: []string{"supervisor", "checker"},
		Maker: "maker", Contributors: []domain.PrincipalID{"editor"},
		Amount: money(t, 10000),
		Schedule: Schedule{Bands: []Band{
			{From: *money(t, 0), Until: money(t, 10000), Chain: []Level{{"checker", 1}}},
			{From: *money(t, 10000), Chain: []Level{{"supervisor", 1}, {"checker", 2}}},
		}},
	}
}

func TestExactBoundaryRequiresOrderedDistinctQuorum(t *testing.T) {
	t.Parallel()
	r := fixture(t)
	supervisor := Vote{"s", "supervisor"}
	first := Vote{"a", "checker"}
	second := Vote{"b", "checker"}
	for _, tc := range []struct {
		name   string
		votes  []Vote
		want   Progress
		refuse bool
	}{
		{"checker first", []Vote{first}, Progress{}, true},
		{"supervisor", []Vote{supervisor}, Progress{NextRole: "checker", Remaining: 2}, false},
		{"supervisor repeats", []Vote{supervisor, supervisor}, Progress{}, true},
		{"supervisor as checker", []Vote{supervisor, {"s", "checker"}}, Progress{}, true},
		{"one checker", []Vote{supervisor, first}, Progress{NextRole: "checker", Remaining: 1}, false},
		{"checker repeats", []Vote{supervisor, first, first}, Progress{}, true},
		{"two distinct checkers", []Vote{supervisor, first, second}, Progress{Complete: true}, false},
		{"after completion", []Vote{supervisor, first, second, {"c", "checker"}}, Progress{}, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got, err := r.Evaluate(tc.votes)
			if (err != nil) != tc.refuse || got != tc.want {
				t.Fatalf("got %+v, %v", got, err)
			}
		})
	}
}

func TestInvalidReviewRefused(t *testing.T) {
	t.Parallel()
	for name, change := range map[string]func(*Review){
		"unknown later role":  func(r *Review) { r.Schedule.Bands[1].Chain[1].Role = "unknown" },
		"missing maker":       func(r *Review) { r.Maker = " " },
		"maker signs":         func(r *Review) { r.Maker = "s" },
		"contributor signs":   func(r *Review) { r.Contributors = []domain.PrincipalID{"s"} },
		"missing contributor": func(r *Review) { r.Contributors = []domain.PrincipalID{""} },
		"ambiguous band":      func(r *Review) { r.Schedule.Bands[0].Until = money(t, 10001) },
		"gap":                 func(r *Review) { r.Schedule.Bands[1].From = *money(t, 10001) },
		"missing amount":      func(r *Review) { r.Amount = nil },
		"mixed units":         func(r *Review) { m, _ := domain.NewMoney("USD", 2, 10000); r.Amount = &m },
		"mixed routes":        func(r *Review) { r.Schedule.Chain = []Level{{"supervisor", 1}} },
		"empty chain":         func(r *Review) { r.Schedule.Bands[1].Chain = nil },
		"zero minimum":        func(r *Review) { r.Schedule.Bands[1].Chain[1].Minimum = 0 },
		"unbounded first":     func(r *Review) { r.Schedule.Bands[0].Until = nil },
		"empty band":          func(r *Review) { r.Schedule.Bands[0].Until = money(t, 0) },
		"missing bound":       func(r *Review) { r.Schedule.Bands[0].From = domain.Money{} },
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r := fixture(t)
			change(&r)
			if got, err := r.Evaluate([]Vote{{"s", "supervisor"}}); err == nil || got != (Progress{}) {
				t.Fatalf("got %+v, %v", got, err)
			}
		})
	}
}

func TestExplicitChainRequiresNoAmount(t *testing.T) {
	t.Parallel()
	r := fixture(t)
	r.Schedule = Schedule{Chain: []Level{{"checker", 1}}}
	if _, err := r.Evaluate(nil); err == nil {
		t.Fatal("accepted amount")
	}
	r.Amount = nil
	if _, err := r.Evaluate([]Vote{{"", "checker"}}); err == nil {
		t.Fatal("accepted blank signer")
	}
	got, err := r.Evaluate([]Vote{{"a", "checker"}})
	if err != nil || !got.Complete {
		t.Fatalf("got %+v, %v", got, err)
	}
}
