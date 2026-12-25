package countrypack

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io/fs"
	"path"
	"slices"
	"strings"

	"github.com/mtjikuzu/civiclevy/internal/domain"
)

// Data types a return form field may hold.
const (
	FieldTypeMoney       = "money"
	FieldTypeWholeNumber = "whole_number"
	FieldTypeRate        = "rate"
	FieldTypeDate        = "date"
	FieldTypeText        = "text"
	FieldTypeChoice      = "choice"
	FieldTypeBoolean     = "boolean"
)

// Channels a form may permit for a return version.
const (
	ReturnChannelAPI     = "api"
	ReturnChannelPortal  = "portal"
	ReturnChannelUpload  = "upload"
	ReturnChannelBulk    = "bulk"
	ReturnChannelCounter = "counter"
)

const (
	maxRateFractionDigits    = 9
	settingReturnTypesPrefix = "filing.returnTypes."
)

var returnChannels = map[string]bool{
	ReturnChannelAPI:     true,
	ReturnChannelPortal:  true,
	ReturnChannelUpload:  true,
	ReturnChannelBulk:    true,
	ReturnChannelCounter: true,
}

// ReturnDefinition is one version of one return form loaded from its own pack
// file. Its effective interval includes EffectiveFrom and excludes
// EffectiveUntil; an empty EffectiveUntil runs through the edition's last day.
type ReturnDefinition struct {
	ReturnType     string                     `json:"returnType"`
	Version        int                        `json:"version"`
	Edition        string                     `json:"edition"`
	EffectiveFrom  string                     `json:"effectiveFrom"`
	EffectiveUntil string                     `json:"effectiveUntil,omitempty"`
	Fields         []ReturnField              `json:"fields"`
	TaxDueField    string                     `json:"taxDueField"`
	NilTemplate    map[string]json.RawMessage `json:"nilTemplate"`
	Channels       []string                   `json:"channels"`
	Attachments    AttachmentCodes            `json:"attachments,omitempty"`
	Computations   []Computation              `json:"computations,omitempty"`
	Validations    []ValidationRule           `json:"validations,omitempty"`
	RateTables     map[string]RateTable       `json:"rateTables,omitempty"`
	BracketTables  map[string]BracketTable    `json:"bracketTables,omitempty"`
	Schedules      []ReturnSchedule           `json:"schedules,omitempty"`
}

// ReturnSchedule declares one table of repeated rows on a return form. Rows
// are keyed by the named column, capped by MaxRows and typed by Columns.
type ReturnSchedule struct {
	Code     string         `json:"code"`
	RowKey   string         `json:"rowKey"`
	MaxRows  int            `json:"maxRows"`
	Required bool           `json:"required,omitempty"`
	Columns  []ReturnColumn `json:"columns"`
}

// ReturnColumn declares one typed column of a return schedule.
type ReturnColumn struct {
	ID       string   `json:"id"`
	Type     string   `json:"type"`
	Required bool     `json:"required"`
	Choices  []string `json:"choices,omitempty"`
}

// AttachmentCodes lists the mandatory attachment checklist codes of a return
// form. In a pack file each entry is a code string; an object with a code and
// an optional required flag is also accepted for readability.
type AttachmentCodes []string

// UnmarshalJSON accepts either a list of checklist code strings or objects
// carrying a code and an optional required flag.
func (a *AttachmentCodes) UnmarshalJSON(data []byte) error {
	if string(bytes.TrimSpace(data)) == "null" {
		*a = nil
		return nil
	}
	var raw []json.RawMessage
	if err := json.Unmarshal(data, &raw); err != nil {
		return fmt.Errorf("attachments must be a list of codes")
	}
	codes := make(AttachmentCodes, 0, len(raw))
	for _, item := range raw {
		var code string
		if err := json.Unmarshal(item, &code); err == nil {
			codes = append(codes, code)
			continue
		}
		var entry struct {
			Code     string `json:"code"`
			Required *bool  `json:"required"`
		}
		if err := json.Unmarshal(item, &entry); err != nil || entry.Code == "" {
			return fmt.Errorf("attachment must be a code string or an object with a code")
		}
		if entry.Required != nil && !*entry.Required {
			continue
		}
		codes = append(codes, entry.Code)
	}
	*a = codes
	return nil
}

// ReturnField declares one named field of a return form.
type ReturnField struct {
	ID        string   `json:"id"`
	Type      string   `json:"type"`
	Required  bool     `json:"required"`
	Choices   []string `json:"choices,omitempty"`
	RateTable string   `json:"rateTable,omitempty"`
}

// RateTable holds dated rate rows referenced by a form.
type RateTable struct {
	Rows []RateRow `json:"rows"`
}

// RateRow is one dated rate. From includes and Until excludes; an omitted
// Until runs to the end of the form's effective interval.
type RateRow struct {
	From  string `json:"from"`
	Until string `json:"until,omitempty"`
	Rate  string `json:"rate"`
}

// BracketTable holds dated progressive band schedules referenced by a bracket
// computation. Each row is in force from From inclusive until Until exclusive;
// an omitted Until runs to the end of the form's effective interval.
type BracketTable struct {
	Rows []BracketRow `json:"rows"`
}

// BracketRow is one dated progressive band schedule.
type BracketRow struct {
	From  string        `json:"from"`
	Until string        `json:"until,omitempty"`
	Bands []BracketBand `json:"bands"`
}

// BracketBand is one progressive slice. UpTo is the inclusive upper bound in
// the pack money scale; an omitted UpTo on the final band covers every amount
// above the previous band. Rate is a percentage.
type BracketBand struct {
	UpTo string `json:"upTo,omitempty"`
	Rate string `json:"rate"`
}

// ReturnDefinitions returns a copy of every loaded form definition ordered by
// return type and version.
func (p *Pack) ReturnDefinitions() []ReturnDefinition {
	if p == nil {
		return nil
	}
	return slices.Clone(p.Filing.Definitions)
}

// ReturnDefinition returns the version of returnType in force on day. The
// second result is false when no version covers the day or the day is outside
// the pack edition.
func (p *Pack) ReturnDefinition(returnType, day string) (ReturnDefinition, bool) {
	if p == nil || returnType == "" || !validDay(day) || day < p.ValidFrom || day > p.ValidUntil {
		return ReturnDefinition{}, false
	}
	for _, def := range p.Filing.Definitions {
		if def.ReturnType != returnType {
			continue
		}
		if day >= def.EffectiveFrom && (def.EffectiveUntil == "" || day < def.EffectiveUntil) {
			return def, true
		}
	}
	return ReturnDefinition{}, false
}

// loadDefinitions reads each return type's declared form files. Structural
// form validation runs later in checkReturnDefinitions so every rule reports
// the same startup failure shape.
func (p *Pack) loadDefinitions(fsys fs.FS, baseDir string) error {
	p.Filing.Definitions = nil
	defs := make([]ReturnDefinition, 0)
	for i := range p.Filing.ReturnTypes {
		rt := &p.Filing.ReturnTypes[i]
		for _, name := range rt.DefinitionFiles {
			def, err := p.readDefinition(fsys, baseDir, rt.Code, name)
			if err != nil {
				return err
			}
			defs = append(defs, def)
		}
	}
	slices.SortFunc(defs, compareDefinitions)
	p.Filing.Definitions = defs
	return nil
}

func (p *Pack) readDefinition(fsys fs.FS, baseDir, code, name string) (ReturnDefinition, error) {
	setting := settingReturnTypesPrefix + code + ".definitionFiles"
	if err := checkDefinitionPath(name); err != nil {
		return ReturnDefinition{}, invalid(setting, err.Error())
	}
	if fsys == nil {
		return ReturnDefinition{}, invalid(setting, "missing definition file")
	}
	data, err := fs.ReadFile(fsys, path.Join(baseDir, name))
	if err != nil {
		return ReturnDefinition{}, fmt.Errorf("pack %s: missing definition file: %w", setting, err)
	}
	var def ReturnDefinition
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&def); err != nil {
		return ReturnDefinition{}, fmt.Errorf("pack %s: invalid definition file: %w", setting, err)
	}
	if err := checkTrailingJSON(dec); err != nil {
		return ReturnDefinition{}, fmt.Errorf("pack %s: invalid definition file: %w", setting, err)
	}
	if def.ReturnType != code {
		return ReturnDefinition{}, invalid(setting, "definition return type does not match return type")
	}
	return def, nil
}

func checkDefinitionPath(name string) error {
	if name == "" || path.IsAbs(name) || path.Clean(name) != name || strings.HasPrefix(path.Clean(name), "..") {
		return fmt.Errorf("invalid definition file path")
	}
	return nil
}

func compareDefinitions(a, b ReturnDefinition) int {
	if a.ReturnType != b.ReturnType {
		return strings.Compare(a.ReturnType, b.ReturnType)
	}
	if a.Version != b.Version {
		return a.Version - b.Version
	}
	return strings.Compare(a.EffectiveFrom, b.EffectiveFrom)
}

func (p *Pack) checkReturnDefinitions() error {
	byType := map[string][]ReturnDefinition{}
	for i := range p.Filing.Definitions {
		def := &p.Filing.Definitions[i]
		if _, ok := p.ReturnType(def.ReturnType); !ok {
			return invalid("filing.definitions", "definition for unknown return type")
		}
		if err := p.checkReturnDefinition(def); err != nil {
			return err
		}
		byType[def.ReturnType] = append(byType[def.ReturnType], *def)
	}
	codes := make([]string, 0, len(byType))
	for code := range byType {
		codes = append(codes, code)
	}
	slices.Sort(codes)
	for _, code := range codes {
		if err := checkDefinitionCoverage(code, byType[code]); err != nil {
			return err
		}
	}
	return nil
}

func (p *Pack) checkReturnDefinition(def *ReturnDefinition) error {
	setting := settingReturnTypesPrefix + def.ReturnType + ".definitions"
	if def.Version < 1 {
		return invalid(setting, "version must be positive")
	}
	if strings.TrimSpace(def.Edition) == "" {
		return invalid(setting, "missing edition")
	}
	if err := checkEffectiveRange(def.EffectiveFrom, def.EffectiveUntil); err != nil {
		return invalid(setting, err.Error())
	}
	if err := checkDefinitionFields(*def, setting); err != nil {
		return err
	}
	if err := p.checkDefinitionNilTemplate(*def, setting); err != nil {
		return err
	}
	if err := checkDefinitionChannels(*def, setting); err != nil {
		return err
	}
	if err := checkDefinitionAttachments(*def, setting); err != nil {
		return err
	}
	if err := p.checkDefinitionSchedules(*def, setting); err != nil {
		return err
	}
	if err := checkDefinitionRateTables(*def, setting); err != nil {
		return err
	}
	if err := p.checkDefinitionBracketTables(*def, setting); err != nil {
		return err
	}
	if err := p.checkDefinitionComputations(*def, setting); err != nil {
		return err
	}
	return p.checkDefinitionValidations(def, setting)
}

func checkEffectiveRange(from, until string) error {
	if !validDay(from) {
		return fmt.Errorf("invalid effectiveFrom date")
	}
	if until != "" && (!validDay(until) || until <= from) {
		return fmt.Errorf("effectiveUntil must be after effectiveFrom")
	}
	return nil
}

func checkDefinitionFields(def ReturnDefinition, setting string) error {
	if len(def.Fields) == 0 {
		return invalid(setting, "missing fields")
	}
	seen := make(map[string]bool, len(def.Fields))
	taxDue := false
	for _, field := range def.Fields {
		if strings.TrimSpace(field.ID) == "" || seen[field.ID] {
			return invalid(setting, "field ids must be unique and nonempty")
		}
		seen[field.ID] = true
		if err := checkReturnField(field, def, setting); err != nil {
			return err
		}
		if field.ID == def.TaxDueField {
			taxDue = true
			if field.Type != FieldTypeMoney {
				return invalid(setting, "tax due field must be money")
			}
		}
	}
	if def.TaxDueField == "" || !taxDue {
		return invalid(setting, "missing tax due field")
	}
	return nil
}

func checkReturnField(field ReturnField, def ReturnDefinition, setting string) error {
	if err := checkFieldType(field, setting); err != nil {
		return err
	}
	if field.RateTable != "" {
		if _, ok := def.RateTables[field.RateTable]; !ok {
			return invalid(setting, "referenced rate table missing")
		}
	}
	return nil
}

func checkFieldType(field ReturnField, setting string) error {
	switch field.Type {
	case FieldTypeMoney, FieldTypeWholeNumber, FieldTypeRate, FieldTypeDate, FieldTypeText, FieldTypeBoolean:
		if len(field.Choices) > 0 {
			return invalid(setting, "choices only apply to choice fields")
		}
	case FieldTypeChoice:
		return checkFieldChoices(field, setting)
	default:
		return invalid(setting, "unknown field type")
	}
	return nil
}

func checkFieldChoices(field ReturnField, setting string) error {
	if len(field.Choices) == 0 {
		return invalid(setting, "choice field requires choices")
	}
	seen := make(map[string]bool, len(field.Choices))
	for _, choice := range field.Choices {
		if choice == "" || seen[choice] {
			return invalid(setting, "choice values must be unique and nonempty")
		}
		seen[choice] = true
	}
	return nil
}

func (p *Pack) checkDefinitionNilTemplate(def ReturnDefinition, setting string) error {
	if def.NilTemplate == nil {
		return invalid(setting, "missing nil template")
	}
	fields := make(map[string]ReturnField, len(def.Fields))
	for _, field := range def.Fields {
		fields[field.ID] = field
		if field.Required {
			if _, ok := def.NilTemplate[field.ID]; !ok {
				return invalid(setting, "nil template missing required field")
			}
		}
	}
	for _, id := range sortedKeys(def.NilTemplate) {
		field, ok := fields[id]
		if !ok {
			return invalid(setting, "nil template names unknown field")
		}
		if err := p.checkNilTemplateValue(field, def.NilTemplate[id]); err != nil {
			return invalid(setting, err.Error())
		}
	}
	return nil
}

func (p *Pack) checkNilTemplateValue(field ReturnField, raw json.RawMessage) error {
	var valid bool
	switch field.Type {
	case FieldTypeMoney:
		valid = p.validNilMoney(raw)
	case FieldTypeWholeNumber:
		valid = validNilWholeNumber(raw)
	case FieldTypeRate:
		valid = validNilRate(raw)
	case FieldTypeDate:
		valid = validNilDate(raw)
	case FieldTypeText:
		valid = validNilText(raw)
	case FieldTypeChoice:
		valid = validNilChoice(field, raw)
	case FieldTypeBoolean:
		valid = validNilBoolean(raw)
	}
	if !valid {
		return fmt.Errorf("invalid nil template value")
	}
	return nil
}

func (p *Pack) validNilMoney(raw json.RawMessage) bool {
	var value string
	if err := json.Unmarshal(raw, &value); err != nil {
		return false
	}
	_, _, err := domain.ParseMoneyInput(value, p.FractionalDigits)
	return err == nil
}

func validNilWholeNumber(raw json.RawMessage) bool {
	var value int64
	return json.Unmarshal(raw, &value) == nil
}

func validNilRate(raw json.RawMessage) bool {
	var value string
	if err := json.Unmarshal(raw, &value); err != nil {
		return false
	}
	_, err := domain.ParseDecimal(value, maxRateFractionDigits)
	return err == nil
}

func validNilDate(raw json.RawMessage) bool {
	var value string
	return json.Unmarshal(raw, &value) == nil && validDay(value)
}

func validNilText(raw json.RawMessage) bool {
	var value string
	return json.Unmarshal(raw, &value) == nil
}

func validNilChoice(field ReturnField, raw json.RawMessage) bool {
	var value string
	return json.Unmarshal(raw, &value) == nil && slices.Contains(field.Choices, value)
}

func validNilBoolean(raw json.RawMessage) bool {
	var value bool
	return json.Unmarshal(raw, &value) == nil
}

func checkDefinitionChannels(def ReturnDefinition, setting string) error {
	if len(def.Channels) == 0 {
		return invalid(setting, "missing channels")
	}
	seen := make(map[string]bool, len(def.Channels))
	for _, channel := range def.Channels {
		if !returnChannels[channel] || seen[channel] {
			return invalid(setting, "unknown or duplicate channel")
		}
		seen[channel] = true
	}
	return nil
}

func checkDefinitionAttachments(def ReturnDefinition, setting string) error {
	seen := make(map[string]bool, len(def.Attachments))
	for _, code := range def.Attachments {
		if strings.TrimSpace(code) == "" || code != strings.TrimSpace(code) || strings.Contains(code, "/") {
			return invalid(setting, "attachment codes must be nonempty and contain no whitespace or slash")
		}
		if seen[code] {
			return invalid(setting, "duplicate attachment code")
		}
		seen[code] = true
	}
	return nil
}

func (p *Pack) checkDefinitionSchedules(def ReturnDefinition, setting string) error {
	seen := make(map[string]bool, len(def.Schedules))
	for _, schedule := range def.Schedules {
		if strings.TrimSpace(schedule.Code) == "" || seen[schedule.Code] {
			return invalid(setting, "schedule codes must be unique and nonempty")
		}
		seen[schedule.Code] = true
		if err := p.checkSchedule(schedule, setting); err != nil {
			return err
		}
	}
	return nil
}

func (p *Pack) checkSchedule(schedule ReturnSchedule, setting string) error {
	if schedule.MaxRows <= 0 {
		return invalid(setting, "schedule maxRows must be positive")
	}
	if p.Filing.Schedules.MaxRows > 0 && schedule.MaxRows > p.Filing.Schedules.MaxRows {
		return invalid(setting, "schedule maxRows exceeds pack limit")
	}
	if len(schedule.Columns) == 0 {
		return invalid(setting, "schedule has no columns")
	}
	columns, err := checkScheduleColumns(schedule, setting)
	if err != nil {
		return err
	}
	key, ok := columns[schedule.RowKey]
	if !ok {
		return invalid(setting, "schedule row key names unknown column")
	}
	if !key.Required {
		return invalid(setting, "schedule row key column must be required")
	}
	return nil
}

func checkScheduleColumns(schedule ReturnSchedule, setting string) (map[string]ReturnColumn, error) {
	columns := make(map[string]ReturnColumn, len(schedule.Columns))
	for _, column := range schedule.Columns {
		if strings.TrimSpace(column.ID) == "" {
			return nil, invalid(setting, "schedule column ids must be unique and nonempty")
		}
		if _, exists := columns[column.ID]; exists {
			return nil, invalid(setting, "schedule column ids must be unique and nonempty")
		}
		field := ReturnField{ID: column.ID, Type: column.Type, Choices: column.Choices}
		if err := checkFieldType(field, setting); err != nil {
			return nil, err
		}
		columns[column.ID] = column
	}
	return columns, nil
}

func checkDefinitionRateTables(def ReturnDefinition, setting string) error {
	for _, name := range sortedKeys(def.RateTables) {
		if strings.TrimSpace(name) == "" {
			return invalid(setting, "rate table name missing")
		}
		table := def.RateTables[name]
		if len(table.Rows) == 0 {
			return invalid(setting, "rate table has no rows")
		}
		for _, row := range table.Rows {
			if err := checkRateRow(row); err != nil {
				return invalid(setting, err.Error())
			}
		}
	}
	return nil
}

func checkRateRow(row RateRow) error {
	if !validDay(row.From) || row.Until != "" && (!validDay(row.Until) || row.Until <= row.From) {
		return fmt.Errorf("invalid rate row dates")
	}
	if _, err := domain.ParseDecimal(row.Rate, maxRateFractionDigits); err != nil {
		return fmt.Errorf("invalid rate")
	}
	return nil
}

func (p *Pack) checkDefinitionBracketTables(def ReturnDefinition, setting string) error {
	for _, name := range sortedKeys(def.BracketTables) {
		if strings.TrimSpace(name) == "" {
			return invalid(setting, "bracket table name missing")
		}
		table := def.BracketTables[name]
		if len(table.Rows) == 0 {
			return invalid(setting, "bracket table has no rows")
		}
		for _, row := range table.Rows {
			if err := p.checkBracketRow(row); err != nil {
				return invalid(setting, err.Error())
			}
		}
	}
	return nil
}

func (p *Pack) checkBracketRow(row BracketRow) error {
	if !validDay(row.From) || row.Until != "" && (!validDay(row.Until) || row.Until <= row.From) {
		return fmt.Errorf("invalid bracket row dates")
	}
	if len(row.Bands) == 0 {
		return fmt.Errorf("bracket row has no bands")
	}
	previous := int64(0)
	for i, band := range row.Bands {
		next, err := p.checkBracketBand(band, i == len(row.Bands)-1, previous)
		if err != nil {
			return err
		}
		previous = next
	}
	return nil
}

func (p *Pack) checkBracketBand(band BracketBand, last bool, previous int64) (int64, error) {
	if _, err := domain.ParseDecimal(band.Rate, maxRateFractionDigits); err != nil {
		return 0, fmt.Errorf("invalid bracket rate")
	}
	if band.UpTo == "" {
		if !last {
			return 0, fmt.Errorf("open bracket band must be last")
		}
		return previous, nil
	}
	if last {
		return 0, fmt.Errorf("last bracket band must be open-ended")
	}
	_, minor, err := domain.ParseMoneyInput(band.UpTo, p.FractionalDigits)
	if err != nil || minor <= previous {
		return 0, fmt.Errorf("invalid bracket upper bound")
	}
	return minor, nil
}

func checkDefinitionCoverage(code string, defs []ReturnDefinition) error {
	setting := settingReturnTypesPrefix + code + ".definitions"
	ordered := slices.Clone(defs)
	slices.SortFunc(ordered, func(a, b ReturnDefinition) int {
		return strings.Compare(a.EffectiveFrom, b.EffectiveFrom)
	})
	versions := make(map[int]bool, len(ordered))
	for i, def := range ordered {
		if versions[def.Version] {
			return invalid(setting, "duplicate definition version")
		}
		versions[def.Version] = true
		if i == 0 {
			continue
		}
		prev := ordered[i-1]
		if prev.EffectiveUntil == "" || prev.EffectiveUntil > def.EffectiveFrom {
			return invalid(setting, "definition versions overlap")
		}
		if prev.EffectiveUntil < def.EffectiveFrom {
			return invalid(setting, "definition versions have a gap")
		}
	}
	return nil
}

func sortedKeys[T any](m map[string]T) []string {
	keys := make([]string, 0, len(m))
	for key := range m {
		keys = append(keys, key)
	}
	slices.Sort(keys)
	return keys
}
