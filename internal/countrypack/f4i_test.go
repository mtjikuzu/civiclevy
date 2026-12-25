package countrypack

import (
	"strings"
	"testing"
)

func f4iVATSchedule() map[string]any {
	return map[string]any{
		"code": "employees", "rowKey": "id", "maxRows": 10, "required": true,
		"columns": []any{
			map[string]any{"id": "id", "type": FieldTypeText, "required": true},
			map[string]any{"id": "withheld", "type": FieldTypeMoney, "required": true},
			map[string]any{"id": "gross", "type": FieldTypeMoney, "required": true},
			map[string]any{"id": "note", "type": FieldTypeText, "required": false},
		},
	}
}

func f4iScheduleRule(kind, reason, pointer string, fields map[string]any) map[string]any {
	rule := f1hRule(kind, ValidationTierBlocking, reason, pointer)
	for key, value := range fields {
		set(rule, key, value)
	}
	return rule
}

func TestF4iReferencePayeScheduleDeclaresColumnsKeyLimitAndRules(t *testing.T) {
	t.Parallel()
	pack, err := Default(testClock())
	if err != nil {
		t.Fatalf("load reference pack: %v", err)
	}
	if pack.Filing.Schedules.MaxRows != 5000 {
		t.Fatalf("pack schedule limit = %d, want 5000", pack.Filing.Schedules.MaxRows)
	}
	def := f4hPayeDefinition(t, pack)
	assertF4iPayeSchedule(t, def)
	assertF4iPayeScheduleRules(t, def)
}

func assertF4iPayeSchedule(t *testing.T, def ReturnDefinition) {
	t.Helper()
	if len(def.Schedules) != 1 {
		t.Fatalf("paye_monthly schedules = %+v, want one", def.Schedules)
	}
	schedule := def.Schedules[0]
	wantColumns := []ReturnColumn{
		{ID: "employee_tin", Type: FieldTypeText, Required: true},
		{ID: "gross_remuneration", Type: FieldTypeMoney, Required: true},
		{ID: "pension_deduction", Type: FieldTypeMoney, Required: false},
		{ID: "paye_withheld", Type: FieldTypeMoney, Required: true},
	}
	if schedule.Code != "paye_emp_list" || schedule.RowKey != "employee_tin" ||
		schedule.MaxRows != 5000 || !schedule.Required {
		t.Fatalf("paye schedule header = %+v", schedule)
	}
	if len(schedule.Columns) != len(wantColumns) {
		t.Fatalf("paye schedule columns = %+v, want %+v", schedule.Columns, wantColumns)
	}
	for i, want := range wantColumns {
		got := schedule.Columns[i]
		if got.ID != want.ID || got.Type != want.Type || got.Required != want.Required ||
			len(got.Choices) != 0 {
			t.Fatalf("paye schedule column %d = %+v, want %+v", i, got, want)
		}
	}
}

func assertF4iPayeScheduleRules(t *testing.T, def ReturnDefinition) {
	t.Helper()
	if len(def.Validations) != 7 {
		t.Fatalf("paye_monthly validations = %+v, want 7", def.Validations)
	}
	sumRule := def.Validations[4]
	if sumRule.Kind != ValidationKindScheduleSumEqual || sumRule.Tier != ValidationTierBlocking ||
		sumRule.Reason != "schedule_sum_mismatch" ||
		sumRule.Pointer != "/fields/total_paye_declared" ||
		sumRule.Target != "total_paye_declared" || sumRule.Schedule != "paye_emp_list" ||
		sumRule.Column != "paye_withheld" || sumRule.Tolerance != 0 {
		t.Fatalf("paye schedule sum rule = %+v", sumRule)
	}
	rowRule := def.Validations[5]
	if rowRule.Kind != ValidationKindRowCompare || rowRule.Tier != ValidationTierBlocking ||
		rowRule.Reason != "row_arithmetic" ||
		rowRule.Pointer != "/schedules/paye_emp_list/rows/{row}/paye_withheld" ||
		rowRule.Schedule != "paye_emp_list" || rowRule.Left != "paye_withheld" ||
		rowRule.Operator != "lte" || rowRule.Right != "gross_remuneration" {
		t.Fatalf("paye row rule = %+v", rowRule)
	}
}

func TestF4iLoaderRejectsInvalidScheduleDeclarationsAndRules(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name   string
		reason string
		mutate func(def map[string]any)
	}{
		{"duplicate schedule code", "unique and nonempty", func(def map[string]any) {
			schedule := f4iVATSchedule()
			set(def, "schedules", []any{schedule, schedule})
		}},
		{"missing schedule code", "unique and nonempty", func(def map[string]any) {
			schedule := f4iVATSchedule()
			set(schedule, "code", "")
			set(def, "schedules", []any{schedule})
		}},
		{"schedule without columns", "no columns", func(def map[string]any) {
			schedule := f4iVATSchedule()
			set(schedule, "columns", []any{})
			set(def, "schedules", []any{schedule})
		}},
		{"duplicate column id", "column ids must be unique", func(def map[string]any) {
			schedule := f4iVATSchedule()
			columns := arr(schedule, "columns")
			set(schedule, "columns", []any{columns[0], columns[0]})
			set(def, "schedules", []any{schedule})
		}},
		{"unknown column type", "unknown field type", func(def map[string]any) {
			schedule := f4iVATSchedule()
			column := arr(schedule, "columns")[0].(map[string]any)
			set(column, "type", "decimal")
			set(def, "schedules", []any{schedule})
		}},
		{"row key names missing column", "row key names unknown column", func(def map[string]any) {
			schedule := f4iVATSchedule()
			set(schedule, "rowKey", "missing")
			set(def, "schedules", []any{schedule})
		}},
		{"row key column not required", "row key column must be required", func(def map[string]any) {
			schedule := f4iVATSchedule()
			column := arr(schedule, "columns")[0].(map[string]any)
			set(column, "required", false)
			set(def, "schedules", []any{schedule})
		}},
		{"zero row limit", "maxRows must be positive", func(def map[string]any) {
			schedule := f4iVATSchedule()
			set(schedule, "maxRows", 0)
			set(def, "schedules", []any{schedule})
		}},
		{"row limit above pack limit", "exceeds pack limit", func(def map[string]any) {
			schedule := f4iVATSchedule()
			set(schedule, "maxRows", 5001)
			set(def, "schedules", []any{schedule})
		}},
		{"sum rule names unknown schedule", "names unknown schedule", func(def map[string]any) {
			rule := f4iScheduleRule(ValidationKindScheduleSumEqual, "schedule_sum",
				"/fields/box_05_net_tax_due", map[string]any{
					"target": "box_05_net_tax_due", "schedule": "missing", "column": "withheld",
				})
			set(def, "validations", []any{rule})
		}},
		{"sum rule names unknown column", "names unknown column", func(def map[string]any) {
			set(def, "schedules", []any{f4iVATSchedule()})
			rule := f4iScheduleRule(ValidationKindScheduleSumEqual, "schedule_sum",
				"/fields/box_05_net_tax_due", map[string]any{
					"target": "box_05_net_tax_due", "schedule": "employees", "column": "missing",
				})
			set(def, "validations", []any{rule})
		}},
		{"sum rule column type differs", "column type does not match target", func(def map[string]any) {
			set(def, "schedules", []any{f4iVATSchedule()})
			rule := f4iScheduleRule(ValidationKindScheduleSumEqual, "schedule_sum",
				"/fields/box_05_net_tax_due", map[string]any{
					"target": "box_05_net_tax_due", "schedule": "employees", "column": "note",
				})
			set(def, "validations", []any{rule})
		}},
		{"row rule names unknown left column", "names unknown left column", func(def map[string]any) {
			set(def, "schedules", []any{f4iVATSchedule()})
			rule := f4iScheduleRule(ValidationKindRowCompare, "row_rule",
				"/schedules/employees/rows/{row}/x", map[string]any{
					"schedule": "employees", "left": "missing", "operator": "lte", "right": "gross",
				})
			set(def, "validations", []any{rule})
		}},
		{"row rule names unknown right column", "names unknown right column", func(def map[string]any) {
			set(def, "schedules", []any{f4iVATSchedule()})
			rule := f4iScheduleRule(ValidationKindRowCompare, "row_rule",
				"/schedules/employees/rows/{row}/x", map[string]any{
					"schedule": "employees", "left": "withheld", "operator": "lte", "right": "missing",
				})
			set(def, "validations", []any{rule})
		}},
		{"row rule compares different column types", "compares different column types", func(def map[string]any) {
			set(def, "schedules", []any{f4iVATSchedule()})
			rule := f4iScheduleRule(ValidationKindRowCompare, "row_rule",
				"/schedules/employees/rows/{row}/x", map[string]any{
					"schedule": "employees", "left": "withheld", "operator": "lte", "right": "id",
				})
			set(def, "validations", []any{rule})
		}},
		{"row rule has invalid value", "has invalid value", func(def map[string]any) {
			set(def, "schedules", []any{f4iVATSchedule()})
			rule := f4iScheduleRule(ValidationKindRowCompare, "row_rule",
				"/schedules/employees/rows/{row}/x", map[string]any{
					"schedule": "employees", "left": "withheld", "operator": "gte", "value": "bad",
				})
			set(def, "validations", []any{rule})
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			_, err := f1fLoad(t, func(_ map[string]any, defs map[string]map[string]any) {
				tc.mutate(defs[f1fVATFileOne])
			})
			assertNamedFailure(t, err, f1hDefinitionsSetting, "")
			if !strings.Contains(err.Error(), tc.reason) {
				t.Fatalf("error %q does not contain %q", err, tc.reason)
			}
		})
	}
}

func TestF4iLoaderValidatesPackScheduleLimit(t *testing.T) {
	t.Parallel()
	_, err := f1fLoad(t, func(pack map[string]any, _ map[string]map[string]any) {
		delete(obj(pack, "filing"), "schedules")
	})
	assertNamedFailure(t, err, "filing.schedules.maxRows", "")
	if !strings.Contains(err.Error(), "impossible range") {
		t.Fatalf("error %q does not name impossible range", err)
	}
	pack, err := loadMutated(t, func(m map[string]any) {
		set(obj(obj(m, "filing"), "schedules"), "maxRows", 0)
	})
	if err == nil || pack != nil {
		t.Fatal("zero pack schedule limit loaded")
	}
	assertNamedFailure(t, err, "filing.schedules.maxRows", "")
	_, err = loadMutated(t, func(m map[string]any) {
		set(obj(obj(m, "filing"), "schedules"), "maxRows", maxScheduleRows+1)
	})
	assertNamedFailure(t, err, "filing.schedules.maxRows", "")
}

func TestF4iLoaderAcceptsChoiceScheduleColumn(t *testing.T) {
	t.Parallel()
	_, err := f1fLoad(t, func(_ map[string]any, defs map[string]map[string]any) {
		schedule := f4iVATSchedule()
		columns := arr(schedule, "columns")
		choice := map[string]any{"id": "status", "type": FieldTypeChoice, "required": false,
			"choices": []any{"open", "closed"}}
		set(schedule, "columns", append(columns, choice))
		set(defs[f1fVATFileOne], "schedules", []any{schedule})
	})
	if err != nil {
		t.Fatalf("load schedule with choice column: %v", err)
	}
}
