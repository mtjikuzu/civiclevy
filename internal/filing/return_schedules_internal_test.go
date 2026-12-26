package filing

import (
	"encoding/json"
	"testing"

	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/domain"
)

func f4iInternalSchedule() countrypack.ReturnSchedule {
	return countrypack.ReturnSchedule{
		Code: "rows", RowKey: "id", MaxRows: 2, Required: true,
		Columns: []countrypack.ReturnColumn{
			{ID: "id", Type: countrypack.FieldTypeText, Required: true},
			{ID: "amount", Type: countrypack.FieldTypeMoney, Required: true},
			{ID: "count", Type: countrypack.FieldTypeWholeNumber},
			{ID: "rate", Type: countrypack.FieldTypeRate},
			{ID: "day", Type: countrypack.FieldTypeDate},
			{ID: "note", Type: countrypack.FieldTypeText},
			{ID: "status", Type: countrypack.FieldTypeChoice, Choices: []string{"open"}},
			{ID: "flag", Type: countrypack.FieldTypeBoolean},
		},
	}
}

func f4iInternalDef() countrypack.ReturnDefinition {
	return countrypack.ReturnDefinition{
		ReturnType: "internal_schedule", Version: 1,
		Fields: []countrypack.ReturnField{
			{ID: "total", Type: countrypack.FieldTypeMoney, Required: true},
		},
		Schedules: []countrypack.ReturnSchedule{f4iInternalSchedule()},
	}
}

func f4iInternalPack() *countrypack.Pack {
	return &countrypack.Pack{
		Currency: "example", FractionalDigits: 2, Rounding: domain.HalfUp,
		Filing: countrypack.FilingPolicy{Schedules: countrypack.FilingSchedules{MaxRows: 5}},
	}
}

func f4iInternalRow(id string) map[string]json.RawMessage {
	return map[string]json.RawMessage{
		"id": json.RawMessage(`"` + id + `"`), "amount": json.RawMessage(`"10.00"`),
	}
}

func TestF4iInternalPointerLimitAndKeyHelpers(t *testing.T) {
	t.Parallel()
	if got := schedulePointer("a/b"); got != "/schedules/a~1b" {
		t.Fatalf("schedulePointer = %q", got)
	}
	if got := scheduleRowPointer("a/b", 2, "c~d"); got != "/schedules/a~1b/rows/2/c~0d" {
		t.Fatalf("scheduleRowPointer = %q", got)
	}
	schedule := f4iInternalSchedule()
	if got := scheduleRowLimit(f4iInternalPack(), schedule); got != 2 {
		t.Fatalf("schedule row limit = %d, want 2", got)
	}
	schedule.MaxRows = 0
	if got := scheduleRowLimit(f4iInternalPack(), schedule); got != 5 {
		t.Fatalf("fallback row limit = %d, want 5", got)
	}
	if got := scheduleRowLimit(nil, schedule); got != 0 {
		t.Fatalf("nil pack row limit = %d, want 0", got)
	}
	if _, ok := findSchedule(f4iInternalDef(), "missing"); ok {
		t.Fatal("findSchedule found an unknown code")
	}
	schedule.RowKey = "missing"
	if _, ok := scheduleKeyColumn(schedule); ok {
		t.Fatal("scheduleKeyColumn found an unknown column")
	}
	if got := columnField(countrypack.ReturnColumn{ID: "x", Type: "text", Required: true}); got.ID != "x" || !got.Required {
		t.Fatalf("columnField = %+v", got)
	}
}

func TestF4iInternalZeroValuesAndKeyValue(t *testing.T) {
	t.Parallel()
	pack := f4iInternalPack()
	columns := []countrypack.ReturnColumn{
		{ID: "m", Type: countrypack.FieldTypeMoney},
		{ID: "n", Type: countrypack.FieldTypeWholeNumber},
		{ID: "r", Type: countrypack.FieldTypeRate},
		{ID: "d", Type: countrypack.FieldTypeDate},
		{ID: "t", Type: countrypack.FieldTypeText},
		{ID: "c", Type: countrypack.FieldTypeChoice},
		{ID: "b", Type: countrypack.FieldTypeBoolean},
	}
	for _, column := range columns {
		if _, err := zeroScheduleValue(column, pack); err != nil {
			t.Fatalf("zero %s: %v", column.Type, err)
		}
	}
	if _, err := zeroScheduleValue(countrypack.ReturnColumn{Type: countrypack.FieldTypeMoney}, nil); err == nil {
		t.Fatal("zero money with nil pack succeeded")
	}
	if _, err := zeroScheduleValue(countrypack.ReturnColumn{Type: "unknown"}, pack); err == nil {
		t.Fatal("zero unknown column type succeeded")
	}
	for _, tc := range []struct {
		value any
		want  string
	}{
		{"text", "text"}, {int64(42), "42"}, {true, "true"},
	} {
		got, err := scheduleKeyValue(tc.value)
		if err != nil || got != tc.want {
			t.Fatalf("scheduleKeyValue(%v) = %q, %v", tc.value, got, err)
		}
	}
	if _, err := scheduleKeyValue(1.5); err == nil {
		t.Fatal("scheduleKeyValue accepted a float")
	}
}

func TestF4iInternalDraftScheduleShape(t *testing.T) {
	t.Parallel()
	def := f4iInternalDef()
	pack := f4iInternalPack()
	if rows, issues := validateDraftSchedules(def, pack, nil); rows != nil || issues != nil {
		t.Fatalf("nil schedules = %v/%v", rows, issues)
	}
	rows, issues := validateDraftSchedules(def, pack, map[string]json.RawMessage{
		"rows": json.RawMessage(`[` +
			`{"id":"a","amount":"10.00","count":1,"rate":"2","day":"2026-12-01","note":"x","status":"open","flag":true},` +
			`{"id":"b","amount":"20.00"}]`),
	})
	if len(issues) != 0 || len(rows["rows"]) != 2 || len(rows["rows"][0]) != 8 {
		t.Fatalf("valid schedules = %v issues=%+v", rows, issues)
	}
	_, issues = validateDraftSchedules(def, pack, map[string]json.RawMessage{
		"rows":    json.RawMessage(`[null,{"id":"a","amount":null}]`),
		"unknown": json.RawMessage(`[]`),
	})
	if len(issues) != 3 ||
		issues[0].Pointer != "/schedules/rows/rows/1" || issues[0].Reason != reasonFieldWrongType ||
		issues[1].Pointer != "/schedules/rows/rows/2/amount" || issues[1].Reason != reasonFieldRequired ||
		issues[2].Pointer != "/schedules/unknown" || issues[2].Reason != reasonFieldUnknown {
		t.Fatalf("issues = %+v, want row shape, required cell and unknown schedule", issues)
	}
}

func TestF4iInternalScheduleValidationInputs(t *testing.T) {
	t.Parallel()
	def := f4iInternalDef()
	pack := f4iInternalPack()
	issues, typed, err := scheduleValidation(def, pack, nil)
	if err != nil || len(issues) != 1 || issues[0].Reason != reasonScheduleMissing || len(typed) != 0 {
		t.Fatalf("missing schedule = %+v %v %v", issues, typed, err)
	}
	rows := map[string][]map[string]json.RawMessage{
		"rows": {f4iInternalRow("a"), f4iInternalRow("b"), f4iInternalRow("c")},
	}
	issues, typed, err = scheduleValidation(def, pack, rows)
	if err != nil || len(issues) != 1 || issues[0].Reason != reasonScheduleRowLimit || len(typed) != 1 {
		t.Fatalf("over limit = %+v %v %v", issues, typed, err)
	}
	rows["rows"] = append(rows["rows"][:2], map[string]json.RawMessage{
		"id": json.RawMessage(`"a"`), "amount": json.RawMessage(`"bad"`),
	})
	issues, typed, err = scheduleValidation(def, pack, rows)
	if err != nil || len(issues) < 2 || len(typed) != 0 {
		t.Fatalf("incomplete duplicate = %+v %v %v", issues, typed, err)
	}
	badDef := def
	badDef.Schedules = append([]countrypack.ReturnSchedule(nil), def.Schedules...)
	badDef.Schedules[0].Columns = append([]countrypack.ReturnColumn(nil), def.Schedules[0].Columns...)
	badDef.Schedules[0].Columns[0].Type = "unknown"
	_, _, err = scheduleValidation(badDef, pack, map[string][]map[string]json.RawMessage{
		"rows": {{}},
	})
	if err == nil {
		t.Fatal("unsupported schedule column succeeded")
	}
}

func TestF4iInternalCanonicalAndStoredScheduleErrors(t *testing.T) {
	t.Parallel()
	def := f4iInternalDef()
	pack := f4iInternalPack()
	schedule := f4iInternalSchedule()
	row := f4iInternalRow("a")
	if _, _, err := canonicalSchedules(countrypack.ReturnDefinition{Schedules: []countrypack.ReturnSchedule{{
		Code: "rows", RowKey: "missing", Columns: schedule.Columns,
	}}}, pack, map[string][]map[string]json.RawMessage{"rows": {row}}, ReturnChannelAPI); err == nil {
		t.Fatal("canonical schedule without key column succeeded")
	}
	if _, _, err := canonicalSchedules(def, pack, map[string][]map[string]json.RawMessage{
		"rows": {{"amount": json.RawMessage(`"10.00"`)}},
	}, ReturnChannelAPI); err == nil {
		t.Fatal("canonical schedule without row key value succeeded")
	}
	if _, _, err := canonicalSchedules(def, pack, map[string][]map[string]json.RawMessage{
		"rows": {{"id": json.RawMessage(`"a"`), "amount": json.RawMessage(`"bad"`)}},
	}, ReturnChannelAPI); err == nil {
		t.Fatal("canonical schedule with bad amount succeeded")
	}
	content, inserts, err := canonicalSchedules(def, pack, map[string][]map[string]json.RawMessage{"rows": {row}}, ReturnChannelAPI)
	if err != nil || len(inserts) != 1 || inserts[0].RowKey != "a" ||
		len(content["rows"].([]map[string]any)) != 1 {
		t.Fatalf("canonical schedule = %v %+v %v", content, inserts, err)
	}
	if _, err := scheduleRowForInsert(schedule, pack, row, 1, map[string]any{"id": "a"}); err != nil {
		t.Fatalf("scheduleRowForInsert: %v", err)
	}
	badSchedule := schedule
	badSchedule.Columns = []countrypack.ReturnColumn{
		{ID: "id", Type: countrypack.FieldTypeWholeNumber, Required: true},
	}
	if _, err := scheduleRowForInsert(badSchedule, pack, map[string]json.RawMessage{
		"id": json.RawMessage(`"not-a-number"`),
	}, 1, map[string]any{"id": "not-a-number"}); err == nil {
		t.Fatal("scheduleRowForInsert accepted invalid key wire value")
	}
	if _, err := decodeStoredSchedules(def, pack, map[string][]map[string]json.RawMessage{
		"missing": {},
	}); err == nil {
		t.Fatal("decodeStoredSchedules accepted unknown schedule")
	}
	if _, err := decodeStoredSchedules(def, pack, map[string][]map[string]json.RawMessage{
		"rows": {{"id": json.RawMessage(`{`)}},
	}); err == nil {
		t.Fatal("decodeStoredSchedules accepted malformed cell")
	}
	if _, err := storedScheduleRowWire(schedule, pack, map[string]any{"missing": json.Number("1")}); err == nil {
		t.Fatal("storedScheduleRowWire accepted unknown column")
	}
	if _, err := storedScheduleRowWire(schedule, pack, map[string]any{"amount": "bad"}); err == nil {
		t.Fatal("storedScheduleRowWire accepted bad money")
	}
	if got, err := decodeStoredSchedules(def, pack, map[string][]map[string]json.RawMessage{
		"rows": {{"id": json.RawMessage(`"a"`), "amount": json.RawMessage(`100`)}},
	}); err != nil || string(got["rows"][0]["amount"]) != `"1.00"` {
		t.Fatalf("decodeStoredSchedules = %v, %v", got, err)
	}
	if _, err := scheduledRowRecordsContent(def, pack, map[string][]scheduleRowRecord{
		"missing": {},
	}); err == nil {
		t.Fatal("scheduledRowRecordsContent accepted unknown schedule")
	}
	if _, err := scheduledRowRecordsContent(def, pack, map[string][]scheduleRowRecord{
		"rows": {{ScheduleCode: "rows", RowNo: 1, Content: json.RawMessage(`{`)}},
	}); err == nil {
		t.Fatal("scheduledRowRecordsContent accepted malformed content")
	}
	if got, err := scheduledRowRecordsContent(def, pack, map[string][]scheduleRowRecord{
		"rows": {{ScheduleCode: "rows", RowNo: 1,
			Content: json.RawMessage(`{"id":"a","amount":100}`)}},
	}); err != nil || string(got["rows"][0]["amount"]) != `"1.00"` {
		t.Fatalf("scheduledRowRecordsContent = %v, %v", got, err)
	}
	if got, err := scheduledRowRecordsContent(def, pack, nil); got != nil || err != nil {
		t.Fatalf("nil records content = %v, %v", got, err)
	}
}
