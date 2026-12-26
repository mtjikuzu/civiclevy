package filing

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/api"
	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/domain"
	"github.com/mtjikuzu/civiclevy/internal/filing/canon"
)

// Fixed schedule validation reasons from the roadmap.
const (
	reasonScheduleRowLimit  = "schedule_row_limit"
	reasonDuplicateRowKey   = "duplicate_row_key"
	reasonScheduleMissing   = "required"
	scheduleRowsPointerPart = "/rows/"
)

// scheduleRowInsert is one schedule row persisted with a submitted version.
type scheduleRowInsert struct {
	ScheduleCode string
	RowNo        int
	RowKey       string
	Content      []byte
}

// scheduleRowRecord is one stored schedule row loaded for a return version.
type scheduleRowRecord struct {
	ScheduleCode string
	RowNo        int
	RowKey       string
	Content      json.RawMessage
}

func schedulePointer(code string) string {
	return "/schedules/" + escapePointerToken(code)
}

func scheduleRowPointer(code string, row int, column string) string {
	pointer := schedulePointer(code) + scheduleRowsPointerPart + strconv.Itoa(row)
	if column != "" {
		pointer += "/" + escapePointerToken(column)
	}
	return pointer
}

func columnField(column countrypack.ReturnColumn) countrypack.ReturnField {
	return countrypack.ReturnField{
		ID: column.ID, Type: column.Type, Required: column.Required, Choices: column.Choices,
	}
}

func scheduleRowLimit(pack *countrypack.Pack, schedule countrypack.ReturnSchedule) int {
	if schedule.MaxRows > 0 {
		return schedule.MaxRows
	}
	if pack != nil {
		return pack.Filing.Schedules.MaxRows
	}
	return 0
}

func findSchedule(def countrypack.ReturnDefinition, code string) (countrypack.ReturnSchedule, bool) {
	for _, schedule := range def.Schedules {
		if schedule.Code == code {
			return schedule, true
		}
	}
	return countrypack.ReturnSchedule{}, false
}

func scheduleKeyColumn(schedule countrypack.ReturnSchedule) (countrypack.ReturnColumn, bool) {
	for _, column := range schedule.Columns {
		if column.ID == schedule.RowKey {
			return column, true
		}
	}
	return countrypack.ReturnColumn{}, false
}

// validateDraftSchedules checks the shape of every submitted schedule on a
// draft save and returns rows in their sent order. Missing required columns or
// schedules stay allowed because a draft may be incomplete.
func validateDraftSchedules(def countrypack.ReturnDefinition, pack *countrypack.Pack,
	raw map[string]json.RawMessage,
) (map[string][]map[string]json.RawMessage, []api.FieldError) {
	if raw == nil {
		return nil, nil
	}
	issues := make([]api.FieldError, 0)
	normalized := make(map[string][]map[string]json.RawMessage, len(raw))
	known := make(map[string]bool, len(def.Schedules))
	for _, schedule := range def.Schedules {
		known[schedule.Code] = true
		value, present := raw[schedule.Code]
		if !present {
			continue
		}
		rows, rowIssues := validateDraftSchedule(schedule, pack, value)
		issues = append(issues, rowIssues...)
		normalized[schedule.Code] = rows
	}
	for _, code := range sortedJSONKeys(raw) {
		if known[code] {
			continue
		}
		issues = append(issues, api.FieldError{
			Pointer: schedulePointer(code), Reason: reasonFieldUnknown,
			Detail: "schedule is not defined by the return definition",
		})
	}
	return normalized, issues
}

func validateDraftSchedule(schedule countrypack.ReturnSchedule, pack *countrypack.Pack,
	value json.RawMessage,
) ([]map[string]json.RawMessage, []api.FieldError) {
	issues := make([]api.FieldError, 0)
	if isJSONNull(value) {
		return nil, []api.FieldError{newScheduleShapeIssue(schedulePointer(schedule.Code),
			reasonFieldWrongType, "schedule must be an array of rows")}
	}
	var rawRows []json.RawMessage
	if err := json.Unmarshal(value, &rawRows); err != nil {
		return nil, []api.FieldError{newScheduleShapeIssue(schedulePointer(schedule.Code),
			reasonFieldWrongType, "schedule must be an array of rows")}
	}
	if limit := scheduleRowLimit(pack, schedule); limit > 0 && len(rawRows) > limit {
		issues = append(issues, newScheduleShapeIssue(schedulePointer(schedule.Code),
			reasonScheduleRowLimit, fmt.Sprintf("schedule allows at most %d rows", limit)))
	}
	rows := make([]map[string]json.RawMessage, 0, len(rawRows))
	for i, rawRow := range rawRows {
		row, rowIssues := validateDraftScheduleRow(schedule, pack, i+1, rawRow)
		issues = append(issues, rowIssues...)
		rows = append(rows, row)
	}
	return rows, issues
}

func validateDraftScheduleRow(schedule countrypack.ReturnSchedule, pack *countrypack.Pack,
	rowNo int, rawRow json.RawMessage,
) (map[string]json.RawMessage, []api.FieldError) {
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(rawRow, &fields); err != nil || fields == nil {
		return map[string]json.RawMessage{}, []api.FieldError{newScheduleShapeIssue(
			scheduleRowPointer(schedule.Code, rowNo, ""), reasonFieldWrongType,
			"schedule row must be an object")}
	}
	issues := make([]api.FieldError, 0)
	normalized := make(map[string]json.RawMessage, len(fields))
	known := make(map[string]bool, len(schedule.Columns))
	for _, column := range schedule.Columns {
		known[column.ID] = true
		raw, present := fields[column.ID]
		if !present {
			continue
		}
		pointer := scheduleRowPointer(schedule.Code, rowNo, column.ID)
		encoded, issue := normalizeCell(columnField(column), pack, raw, pointer)
		if issue != nil {
			issues = append(issues, *issue)
			continue
		}
		normalized[column.ID] = encoded
	}
	for _, id := range sortedJSONKeys(fields) {
		if known[id] {
			continue
		}
		issues = append(issues, *newFieldIssue(scheduleRowPointer(schedule.Code, rowNo, id),
			reasonFieldUnknown, "column is not defined by the schedule"))
	}
	return normalized, issues
}

func normalizeCell(field countrypack.ReturnField, pack *countrypack.Pack,
	raw json.RawMessage, pointer string,
) (json.RawMessage, *api.FieldError) {
	if isJSONNull(raw) {
		return nil, newFieldIssue(pointer, reasonFieldRequired, "field value must not be null")
	}
	value, reason, detail := decodeReturnField(field, pack, raw)
	if reason != "" {
		return nil, newFieldIssue(pointer, reason, detail)
	}
	encoded, err := json.Marshal(value)
	if err != nil {
		return nil, newFieldIssue(pointer, reasonFieldWrongType, "field value cannot be encoded")
	}
	return encoded, nil
}

func newScheduleShapeIssue(pointer, reason, detail string) api.FieldError {
	return api.FieldError{Pointer: pointer, Reason: reason, Detail: detail}
}

// scheduleValidation checks schedule completeness, row limits, duplicate row
// keys and converts rows for the formula engine. A schedule with an incomplete
// row is left out of the formula input so its sum and row rules do not report
// cascading failures on an incomplete draft.
func scheduleValidation(def countrypack.ReturnDefinition, pack *countrypack.Pack,
	raw map[string][]map[string]json.RawMessage,
) ([]api.FieldError, map[string][]map[string]any, error) {
	issues := make([]api.FieldError, 0)
	typed := make(map[string][]map[string]any)
	for _, schedule := range def.Schedules {
		rows, present := raw[schedule.Code]
		if !present {
			if schedule.Required {
				issues = append(issues, newScheduleShapeIssue(schedulePointer(schedule.Code),
					reasonScheduleMissing, "required schedule is missing"))
			}
			continue
		}
		if limit := scheduleRowLimit(pack, schedule); limit > 0 && len(rows) > limit {
			issues = append(issues, newScheduleShapeIssue(schedulePointer(schedule.Code),
				reasonScheduleRowLimit, fmt.Sprintf("schedule allows at most %d rows", limit)))
		}
		typedRows, rowIssues, complete, err := scheduleFormulaRows(schedule, pack, rows)
		if err != nil {
			return nil, nil, err
		}
		issues = append(issues, rowIssues...)
		if complete {
			typed[schedule.Code] = typedRows
		}
	}
	return issues, typed, nil
}

func scheduleFormulaRows(schedule countrypack.ReturnSchedule, pack *countrypack.Pack,
	rows []map[string]json.RawMessage,
) ([]map[string]any, []api.FieldError, bool, error) {
	issues := make([]api.FieldError, 0)
	typedRows := make([]map[string]any, 0, len(rows))
	seenKeys := make(map[string]int, len(rows))
	complete := true
	for i, row := range rows {
		formulaRow, rowIssues, rowComplete, err := scheduleFormulaRow(
			schedule, pack, row, i+1, seenKeys)
		if err != nil {
			return nil, nil, false, err
		}
		issues = append(issues, rowIssues...)
		if !rowComplete {
			complete = false
		}
		typedRows = append(typedRows, formulaRow)
	}
	return typedRows, issues, complete, nil
}

func scheduleFormulaRow(schedule countrypack.ReturnSchedule, pack *countrypack.Pack,
	row map[string]json.RawMessage, rowNo int, seenKeys map[string]int,
) (map[string]any, []api.FieldError, bool, error) {
	issues := make([]api.FieldError, 0)
	formulaRow := make(map[string]any, len(schedule.Columns))
	complete := true
	for _, column := range schedule.Columns {
		raw, present := row[column.ID]
		pointer := scheduleRowPointer(schedule.Code, rowNo, column.ID)
		if !present || isJSONNull(raw) {
			issue, err := missingScheduleCell(column, pack, pointer, formulaRow)
			if err != nil {
				return nil, nil, false, err
			}
			if issue != nil {
				issues = append(issues, *issue)
				complete = false
			}
			continue
		}
		issue, completeCell := scheduleFormulaCell(schedule, column, pack, raw, formulaRow, rowNo, seenKeys)
		if issue != nil {
			issues = append(issues, *issue)
		}
		if !completeCell {
			complete = false
		}
	}
	return formulaRow, issues, complete, nil
}

func missingScheduleCell(column countrypack.ReturnColumn, pack *countrypack.Pack,
	pointer string, formulaRow map[string]any,
) (*api.FieldError, error) {
	value, err := zeroScheduleValue(column, pack)
	if err != nil {
		return nil, err
	}
	formulaRow[column.ID] = value
	if !column.Required {
		return nil, nil
	}
	issue := newScheduleShapeIssue(pointer, reasonFieldRequired, "required field is missing")
	return &issue, nil
}

func scheduleFormulaCell(schedule countrypack.ReturnSchedule, column countrypack.ReturnColumn,
	pack *countrypack.Pack, raw json.RawMessage, formulaRow map[string]any,
	rowNo int, seenKeys map[string]int,
) (*api.FieldError, bool) {
	pointer := scheduleRowPointer(schedule.Code, rowNo, column.ID)
	wire, reason, detail := decodeReturnField(columnField(column), pack, raw)
	if reason != "" {
		issue := newScheduleShapeIssue(pointer, reason, detail)
		return &issue, false
	}
	typed, err := formulaFieldValue(columnField(column), wire, pack)
	if err != nil {
		issue := newScheduleShapeIssue(pointer, reasonFieldWrongType, "value cannot be read")
		return &issue, false
	}
	formulaRow[column.ID] = typed
	if column.ID != schedule.RowKey {
		return nil, true
	}
	return recordScheduleRowKey(schedule, column, wire, rowNo, seenKeys), true
}

func recordScheduleRowKey(schedule countrypack.ReturnSchedule, column countrypack.ReturnColumn,
	wire any, rowNo int, seen map[string]int,
) *api.FieldError {
	key, err := scheduleKeyValue(wire)
	if err != nil {
		return nil
	}
	if first, exists := seen[key]; exists {
		issue := newScheduleShapeIssue(scheduleRowPointer(schedule.Code, rowNo, column.ID),
			reasonDuplicateRowKey, fmt.Sprintf("row key duplicates row %d", first))
		return &issue
	}
	seen[key] = rowNo
	return nil
}

func scheduleKeyValue(value any) (string, error) {
	switch typed := value.(type) {
	case string:
		return typed, nil
	case int64:
		return strconv.FormatInt(typed, 10), nil
	case bool:
		return strconv.FormatBool(typed), nil
	default:
		return "", fmt.Errorf("unsupported row key value %T", value)
	}
}

func zeroScheduleValue(column countrypack.ReturnColumn, pack *countrypack.Pack) (any, error) {
	switch column.Type {
	case countrypack.FieldTypeMoney:
		if pack == nil {
			return nil, errors.New("filing pack unavailable")
		}
		return domain.NewMoney(pack.Currency, pack.FractionalDigits, 0)
	case countrypack.FieldTypeWholeNumber:
		return int64(0), nil
	case countrypack.FieldTypeRate:
		return domain.ParseDecimal("0", maxRateFractionDigits)
	case countrypack.FieldTypeDate, countrypack.FieldTypeText, countrypack.FieldTypeChoice:
		return "", nil
	case countrypack.FieldTypeBoolean:
		return false, nil
	default:
		return nil, fmt.Errorf("unsupported schedule column type %q", column.Type)
	}
}

// canonicalSchedules builds the canonical schedule content in row order and
// the per-row records persisted with the submitted version.
func canonicalSchedules(def countrypack.ReturnDefinition, pack *countrypack.Pack,
	raw map[string][]map[string]json.RawMessage, channel string,
) (map[string]any, []scheduleRowInsert, error) {
	incomplete := false
	schedules := make(map[string]any, len(def.Schedules))
	inserts := make([]scheduleRowInsert, 0)
	for _, schedule := range def.Schedules {
		rawRows := raw[schedule.Code]
		rows := make([]map[string]any, 0, len(rawRows))
		for i, rawRow := range rawRows {
			row, err := canonicalScheduleRow(schedule, pack, rawRow)
			if err != nil {
				return nil, nil, err
			}
			rows = append(rows, row)
			if _, keyed := rawRow[schedule.RowKey]; !keyed && channel == ReturnChannelCounter {
				incomplete = true
				continue
			}
			insert, err := scheduleRowForInsert(schedule, pack, rawRow, i+1, row)
			if err != nil {
				return nil, nil, err
			}
			inserts = append(inserts, insert)
		}
		schedules[schedule.Code] = rows
	}
	// Keyless rows fail assessment. Keep the entire schedule in canonical
	// content for review without creating a partial keyed projection.
	if incomplete {
		return schedules, nil, nil
	}
	return schedules, inserts, nil
}

func canonicalScheduleRow(schedule countrypack.ReturnSchedule, pack *countrypack.Pack,
	rawRow map[string]json.RawMessage,
) (map[string]any, error) {
	row := make(map[string]any, len(rawRow))
	for _, column := range schedule.Columns {
		raw, present := rawRow[column.ID]
		if !present {
			continue
		}
		value, err := canonicalFieldValue(columnField(column), pack, raw)
		if err != nil {
			return nil, fmt.Errorf("canonicalise schedule %s column %s: %w",
				schedule.Code, column.ID, err)
		}
		row[column.ID] = value
	}
	return row, nil
}

func scheduleRowForInsert(schedule countrypack.ReturnSchedule, pack *countrypack.Pack,
	rawRow map[string]json.RawMessage, rowNo int, row map[string]any,
) (scheduleRowInsert, error) {
	keyColumn, ok := scheduleKeyColumn(schedule)
	if !ok {
		return scheduleRowInsert{}, fmt.Errorf("schedule %s has no row key column", schedule.Code)
	}
	rawKey, ok := rawRow[schedule.RowKey]
	if !ok {
		return scheduleRowInsert{}, fmt.Errorf("schedule %s row %d has no row key", schedule.Code, rowNo)
	}
	wireKey, reason, detail := decodeReturnField(columnField(keyColumn), pack, rawKey)
	if reason != "" {
		return scheduleRowInsert{}, fmt.Errorf("schedule %s row %d row key: %s", schedule.Code, rowNo, detail)
	}
	key, err := scheduleKeyValue(wireKey)
	if err != nil {
		return scheduleRowInsert{}, err
	}
	content, err := canon.Canonicalise(row)
	if err != nil {
		return scheduleRowInsert{}, fmt.Errorf("canonicalise schedule %s row %d: %w",
			schedule.Code, rowNo, err)
	}
	return scheduleRowInsert{ScheduleCode: schedule.Code, RowNo: rowNo, RowKey: key, Content: content}, nil
}

// decodeStoredSchedules turns canonical schedule content stored on a submitted
// version back into wire values for reading.
func decodeStoredSchedules(def countrypack.ReturnDefinition, pack *countrypack.Pack,
	stored map[string][]map[string]json.RawMessage,
) (map[string][]map[string]json.RawMessage, error) {
	if stored == nil {
		return nil, nil
	}
	out := make(map[string][]map[string]json.RawMessage, len(stored))
	for code, rows := range stored {
		schedule, ok := findSchedule(def, code)
		if !ok {
			return nil, fmt.Errorf("stored content names unknown schedule %s", code)
		}
		if err := decodeStoredScheduleRows(schedule, pack, code, rows, out); err != nil {
			return nil, err
		}
	}
	return out, nil
}

func decodeStoredScheduleRows(schedule countrypack.ReturnSchedule, pack *countrypack.Pack,
	code string, rows []map[string]json.RawMessage,
	out map[string][]map[string]json.RawMessage,
) error {
	wireRows := make([]map[string]json.RawMessage, 0, len(rows))
	for _, rawRow := range rows {
		values, err := decodeStoredScheduleRowValues(rawRow)
		if err != nil {
			return err
		}
		wireRow, err := storedScheduleRowWire(schedule, pack, values)
		if err != nil {
			return fmt.Errorf("schedule %s row: %w", code, err)
		}
		wireRows = append(wireRows, wireRow)
	}
	out[code] = wireRows
	return nil
}

func decodeStoredScheduleRowValues(rawRow map[string]json.RawMessage) (map[string]any, error) {
	values := make(map[string]any, len(rawRow))
	for id, raw := range rawRow {
		decoder := json.NewDecoder(bytes.NewReader(raw))
		decoder.UseNumber()
		var value any
		if err := decoder.Decode(&value); err != nil {
			return nil, fmt.Errorf("decode stored schedule column %s: %w", id, err)
		}
		values[id] = value
	}
	return values, nil
}

func storedScheduleRowWire(schedule countrypack.ReturnSchedule, pack *countrypack.Pack,
	values map[string]any,
) (map[string]json.RawMessage, error) {
	columns := make(map[string]countrypack.ReturnColumn, len(schedule.Columns))
	for _, column := range schedule.Columns {
		columns[column.ID] = column
	}
	row := make(map[string]json.RawMessage, len(values))
	for id, value := range values {
		column, ok := columns[id]
		if !ok {
			return nil, fmt.Errorf("unknown schedule column %s", id)
		}
		wire, err := submittedFieldWire(columnField(column), pack, value)
		if err != nil {
			return nil, fmt.Errorf("column %s: %w", id, err)
		}
		row[id] = wire
	}
	return row, nil
}

func scheduledRowRecordsContent(def countrypack.ReturnDefinition, pack *countrypack.Pack,
	records map[string][]scheduleRowRecord,
) (map[string][]map[string]json.RawMessage, error) {
	if records == nil {
		return nil, nil
	}
	out := make(map[string][]map[string]json.RawMessage, len(records))
	for code, rows := range records {
		schedule, ok := findSchedule(def, code)
		if !ok {
			return nil, fmt.Errorf("stored schedule row names unknown schedule %s", code)
		}
		wireRows := make([]map[string]json.RawMessage, 0, len(rows))
		for _, row := range rows {
			wireRow, err := storedScheduleRowFromContent(schedule, pack, row.Content)
			if err != nil {
				return nil, fmt.Errorf("schedule %s row %d: %w", code, row.RowNo, err)
			}
			wireRows = append(wireRows, wireRow)
		}
		out[code] = wireRows
	}
	return out, nil
}

func storedScheduleRowFromContent(schedule countrypack.ReturnSchedule, pack *countrypack.Pack,
	content json.RawMessage,
) (map[string]json.RawMessage, error) {
	decoder := json.NewDecoder(bytes.NewReader(content))
	decoder.UseNumber()
	var values map[string]any
	if err := decoder.Decode(&values); err != nil {
		return nil, fmt.Errorf("decode stored row content: %w", err)
	}
	return storedScheduleRowWire(schedule, pack, values)
}

func loadScheduleRows(ctx context.Context, q returnVersionQueryer, ref string,
	version int,
) (map[string][]scheduleRowRecord, error) {
	rows, err := q.Query(ctx,
		`SELECT schedule_code, row_no, row_key, content
		 FROM return_schedule_row
		 WHERE "return" = $1 AND version_no = $2
		 ORDER BY schedule_code, row_no`, ref, version)
	if err != nil {
		return nil, fmt.Errorf("load schedule rows %s/v%d: %w", ref, version, err)
	}
	defer rows.Close()
	out := make(map[string][]scheduleRowRecord)
	for rows.Next() {
		var record scheduleRowRecord
		if err := rows.Scan(&record.ScheduleCode, &record.RowNo, &record.RowKey,
			&record.Content); err != nil {
			return nil, fmt.Errorf("scan schedule row %s/v%d: %w", ref, version, err)
		}
		out[record.ScheduleCode] = append(out[record.ScheduleCode], record)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate schedule rows %s/v%d: %w", ref, version, err)
	}
	return out, nil
}

func insertScheduleRows(ctx context.Context, tx pgx.Tx, ref string, version int,
	rows []scheduleRowInsert,
) error {
	for _, row := range rows {
		if _, err := tx.Exec(ctx,
			`INSERT INTO return_schedule_row
			 ("return", version_no, schedule_code, row_no, row_key, content)
			 VALUES ($1, $2, $3, $4, $5, $6)`,
			ref, version, row.ScheduleCode, row.RowNo, row.RowKey, row.Content); err != nil {
			return fmt.Errorf("insert schedule row %s/v%d/%s/%d: %w",
				ref, version, row.ScheduleCode, row.RowNo, err)
		}
	}
	return nil
}
