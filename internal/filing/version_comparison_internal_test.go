package filing

import (
	"encoding/json"
	"testing"

	"github.com/mtjikuzu/civiclevy/internal/countrypack"
)

func f2lTestPack() *countrypack.Pack {
	return &countrypack.Pack{Currency: "example", FractionalDigits: 2}
}

func f2lRawText(text string) json.RawMessage {
	raw, _ := json.Marshal(text)
	return raw
}

func f2lContent(fields map[string]json.RawMessage,
	schedules map[string][]map[string]json.RawMessage,
) ReturnVersionContent {
	return ReturnVersionContent{Fields: fields, Schedules: schedules}
}

func f2lDefinition(fields []countrypack.ReturnField,
	schedules []countrypack.ReturnSchedule,
) countrypack.ReturnDefinition {
	return countrypack.ReturnDefinition{
		ReturnType: "vat_monthly", Version: 1, Fields: fields,
		TaxDueField: "tax", Schedules: schedules,
	}
}

func f2lAmountRow(key, amount string, count int) map[string]json.RawMessage {
	return map[string]json.RawMessage{
		"key": f2lRawText(key), "amount": f2lRawText(amount),
		"count": f2lCount(count),
	}
}

func f2lCount(count int) json.RawMessage {
	raw, _ := json.Marshal(count)
	return raw
}

func f2lFindChange(t *testing.T, changes []ReturnChange, pointer string) ReturnChange {
	t.Helper()
	for _, change := range changes {
		if change.Pointer == pointer {
			return change
		}
	}
	t.Fatalf("changes %+v do not contain %s", changes, pointer)
	return ReturnChange{}
}

func TestCompareReturnContentReportsIntroductionsAndMoneyDifferencesAcrossFormVersions(
	t *testing.T,
) {
	t.Parallel()
	fromDef := f2lDefinition([]countrypack.ReturnField{
		{ID: "a", Type: countrypack.FieldTypeMoney},
		{ID: "b", Type: countrypack.FieldTypeText},
		{ID: "c", Type: countrypack.FieldTypeText},
		{ID: "e", Type: countrypack.FieldTypeText},
		{ID: "tax", Type: countrypack.FieldTypeMoney},
	}, nil)
	toDef := f2lDefinition([]countrypack.ReturnField{
		{ID: "a", Type: countrypack.FieldTypeMoney},
		{ID: "b", Type: countrypack.FieldTypeText},
		{ID: "d", Type: countrypack.FieldTypeText},
		{ID: "e", Type: countrypack.FieldTypeText},
		{ID: "tax", Type: countrypack.FieldTypeMoney},
	}, nil)
	from := f2lContent(map[string]json.RawMessage{
		"a": f2lRawText("1.00"), "b": f2lRawText("same"), "c": f2lRawText("old"),
		"e": f2lRawText("before"), "tax": f2lRawText("10.00"),
	}, nil)
	to := f2lContent(map[string]json.RawMessage{
		"a": f2lRawText("2.50"), "b": f2lRawText("same"), "d": f2lRawText("new"),
		"e": f2lRawText("after"), "tax": f2lRawText("7.25"),
	}, nil)

	changes, taxDueChange, err := CompareReturnContent(f2lTestPack(), from, to,
		fromDef, toDef)
	if err != nil {
		t.Fatalf("CompareReturnContent: %v", err)
	}
	if taxDueChange != "-2.75" {
		t.Fatalf("tax due change = %q, want -2.75", taxDueChange)
	}
	if len(changes) != 5 {
		t.Fatalf("changes = %+v, want five changed fields", changes)
	}
	tax := f2lFindChange(t, changes, "/fields/tax")
	if tax.Difference != "-2.75" {
		t.Fatalf("tax field change = %+v, want difference -2.75", tax)
	}
	a := f2lFindChange(t, changes, "/fields/a")
	if string(a.Original) != `"1.00"` || string(a.Revised) != `"2.50"` ||
		a.Difference != "1.50" {
		t.Fatalf("field a change = %+v, want money difference 1.50", a)
	}
	c := f2lFindChange(t, changes, "/fields/c")
	if string(c.Original) != `"old"` || c.Revised != nil || c.Difference != "" {
		t.Fatalf("field c change = %+v, want removed text without difference", c)
	}
	d := f2lFindChange(t, changes, "/fields/d")
	if d.Original != nil || string(d.Revised) != `"new"` || d.Difference != "" {
		t.Fatalf("field d change = %+v, want introduced text without difference", d)
	}
	e := f2lFindChange(t, changes, "/fields/e")
	if string(e.Original) != `"before"` || string(e.Revised) != `"after"` ||
		e.Difference != "" {
		t.Fatalf("field e change = %+v, want changed text without difference", e)
	}
}

func TestCompareReturnContentDiffsScheduleRowsByDeclaredOrder(t *testing.T) {
	t.Parallel()
	schedule := countrypack.ReturnSchedule{
		Code: "s", RowKey: "key", MaxRows: 10,
		Columns: []countrypack.ReturnColumn{
			{ID: "key", Type: countrypack.FieldTypeText},
			{ID: "amount", Type: countrypack.FieldTypeMoney},
			{ID: "count", Type: countrypack.FieldTypeWholeNumber},
		},
	}
	toOnly := countrypack.ReturnSchedule{
		Code: "t", RowKey: "key", MaxRows: 10,
		Columns: []countrypack.ReturnColumn{
			{ID: "key", Type: countrypack.FieldTypeText},
			{ID: "amount", Type: countrypack.FieldTypeMoney},
		},
	}
	removed := countrypack.ReturnSchedule{
		Code: "u", RowKey: "key", MaxRows: 10,
		Columns: []countrypack.ReturnColumn{
			{ID: "key", Type: countrypack.FieldTypeText},
			{ID: "amount", Type: countrypack.FieldTypeMoney},
		},
	}
	fromDef := f2lDefinition([]countrypack.ReturnField{
		{ID: "tax", Type: countrypack.FieldTypeMoney},
	}, []countrypack.ReturnSchedule{schedule, removed})
	toDef := f2lDefinition([]countrypack.ReturnField{
		{ID: "tax", Type: countrypack.FieldTypeMoney},
	}, []countrypack.ReturnSchedule{schedule, toOnly})
	from := f2lContent(map[string]json.RawMessage{"tax": f2lRawText("0.00")},
		map[string][]map[string]json.RawMessage{
			"s": {
				f2lAmountRow("k1", "5.00", 1),
				f2lAmountRow("k2", "10.00", 2),
			},
			"u": {{"key": f2lRawText("gone"), "amount": f2lRawText("8.00")}},
		})
	to := f2lContent(map[string]json.RawMessage{"tax": f2lRawText("0.00")},
		map[string][]map[string]json.RawMessage{
			"s": {
				f2lAmountRow("k1", "7.00", 1),
				f2lAmountRow("k3", "3.00", 2),
				f2lAmountRow("k4", "1.00", 0),
			},
			"t": {{"key": f2lRawText("new"), "amount": f2lRawText("9.00")}},
		})

	changes, taxDueChange, err := CompareReturnContent(f2lTestPack(), from, to,
		fromDef, toDef)
	if err != nil {
		t.Fatalf("CompareReturnContent: %v", err)
	}
	if taxDueChange != "0.00" {
		t.Fatalf("tax due change = %q, want 0.00", taxDueChange)
	}
	if len(changes) != 10 {
		t.Fatalf("changes = %+v, want ten schedule cell changes", changes)
	}
	amount := f2lFindChange(t, changes, "/schedules/s/rows/1/amount")
	if string(amount.Original) != `"5.00"` || string(amount.Revised) != `"7.00"` ||
		amount.Difference != "2.00" {
		t.Fatalf("row 1 amount change = %+v, want difference 2.00", amount)
	}
	key := f2lFindChange(t, changes, "/schedules/s/rows/2/key")
	if string(key.Original) != `"k2"` || string(key.Revised) != `"k3"` ||
		key.Difference != "" {
		t.Fatalf("row 2 key change = %+v, want text change without difference", key)
	}
	row2Amount := f2lFindChange(t, changes, "/schedules/s/rows/2/amount")
	if row2Amount.Difference != "-7.00" {
		t.Fatalf("row 2 amount change = %+v, want difference -7.00", row2Amount)
	}
	added := f2lFindChange(t, changes, "/schedules/s/rows/3/amount")
	if added.Original != nil || string(added.Revised) != `"1.00"` ||
		added.Difference != "" {
		t.Fatalf("added row amount change = %+v, want no original and no difference", added)
	}
	gone := f2lFindChange(t, changes, "/schedules/u/rows/1/amount")
	if string(gone.Original) != `"8.00"` || gone.Revised != nil ||
		gone.Difference != "" {
		t.Fatalf("removed row amount change = %+v, want no revised and no difference", gone)
	}
	introduced := f2lFindChange(t, changes, "/schedules/t/rows/1/amount")
	if introduced.Original != nil || string(introduced.Revised) != `"9.00"` {
		t.Fatalf("introduced schedule change = %+v", introduced)
	}
}

func TestCompareReturnContentRejectsUnreadableStoredMoney(t *testing.T) {
	t.Parallel()
	pack := f2lTestPack()
	fromDef := f2lDefinition([]countrypack.ReturnField{
		{ID: "tax", Type: countrypack.FieldTypeMoney},
	}, nil)
	toDef := fromDef
	valid := f2lContent(map[string]json.RawMessage{"tax": f2lRawText("1.00")}, nil)
	cases := []struct {
		name string
		from ReturnVersionContent
		to   ReturnVersionContent
	}{
		{"non-string field", f2lContent(map[string]json.RawMessage{
			"tax": json.RawMessage(`5`),
		}, nil), valid},
		{"invalid decimal", f2lContent(map[string]json.RawMessage{
			"tax": f2lRawText("not-money"),
		}, nil), valid},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if _, _, err := CompareReturnContent(pack, tc.from, tc.to,
				fromDef, toDef); err == nil {
				t.Fatalf("CompareReturnContent(%s) = nil error, want rejection",
					tc.name)
			}
		})
	}
	if _, err := compareTaxDue(pack, map[string]json.RawMessage{
		"tax": json.RawMessage(`5`),
	}, map[string]json.RawMessage{"tax": f2lRawText("1.00")}, fromDef, toDef); err == nil {
		t.Fatal("compareTaxDue accepted a non-string stored tax due")
	}
	if got, err := compareTaxDue(pack, map[string]json.RawMessage{},
		map[string]json.RawMessage{"tax": f2lRawText("1.00")}, fromDef, toDef); err != nil ||
		got != "" {
		t.Fatalf("compareTaxDue missing original = %q/%v, want empty", got, err)
	}
}

func f2lScheduleMoneyCell(t *testing.T, amount string) ReturnVersionContent {
	t.Helper()
	return f2lContent(nil, map[string][]map[string]json.RawMessage{
		"s": {{"amount": f2lRawText(amount)}},
	})
}

func TestCompareReturnContentRejectsUnreadableStoredScheduleMoney(t *testing.T) {
	t.Parallel()
	def := f2lDefinition(nil, []countrypack.ReturnSchedule{{
		Code: "s", RowKey: "key", MaxRows: 10,
		Columns: []countrypack.ReturnColumn{
			{ID: "amount", Type: countrypack.FieldTypeMoney},
		},
	}})
	if _, _, err := CompareReturnContent(f2lTestPack(),
		f2lScheduleMoneyCell(t, "bad"), f2lScheduleMoneyCell(t, "1.00"),
		def, def); err == nil {
		t.Fatal("CompareReturnContent accepted malformed schedule money")
	}
}
