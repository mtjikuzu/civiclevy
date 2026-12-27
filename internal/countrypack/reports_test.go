package countrypack

import (
	"strings"
	"testing"
)

func ageBands(a map[string]any) []any {
	return arr(obj(a, "reports"), "arrearsAgeBands")
}

func TestAccountingReportsValidateAgeBands(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		mutate func(map[string]any)
	}{
		{"missing bands", func(a map[string]any) { delete(a, "reports") }},
		{"empty bands", func(a map[string]any) { obj(a, "reports")["arrearsAgeBands"] = []any{} }},
		{"missing refund bands", func(a map[string]any) { delete(obj(a, "reports"), "refundAgeBands") }},
		{"refund gap", func(a map[string]any) {
			arr(obj(a, "reports"), "refundAgeBands")[1].(map[string]any)["fromDays"] = 40
		}},
		{"bad code", func(a map[string]any) { ageBands(a)[0].(map[string]any)["code"] = "Bad Code" }},
		{"duplicate code", func(a map[string]any) {
			ageBands(a)[1].(map[string]any)["code"] = ageBands(a)[0].(map[string]any)["code"]
		}},
		{"negative start", func(a map[string]any) { ageBands(a)[0].(map[string]any)["fromDays"] = -1 }},
		{"reversed range", func(a map[string]any) { ageBands(a)[0].(map[string]any)["toDays"] = -1 }},
		{"start not zero", func(a map[string]any) { ageBands(a)[0].(map[string]any)["fromDays"] = 1 }},
		{"gap between bands", func(a map[string]any) { ageBands(a)[1].(map[string]any)["fromDays"] = 40 }},
		{"open middle band", func(a map[string]any) { delete(ageBands(a)[0].(map[string]any), "toDays") }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			_, err := loadMutated(t, func(m map[string]any) { tc.mutate(obj(m, "accounting")) })
			if err == nil || !strings.Contains(err.Error(), "accounting.reports") {
				t.Fatalf("reports error = %v, want accounting.reports", err)
			}
		})
	}
	pack, err := Default(testClock())
	if err != nil {
		t.Fatal(err)
	}
	bands := pack.Accounting.Reports.ArrearsAgeBands
	if len(bands) == 0 || bands[0].FromDays != 0 || bands[len(bands)-1].ToDays != nil {
		t.Fatalf("default age bands = %+v", bands)
	}
}
