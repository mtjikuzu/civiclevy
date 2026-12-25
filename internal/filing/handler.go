package filing

import (
	"encoding/json"
	"net/http"

	"github.com/mtjikuzu/civiclevy/internal/api"
	"github.com/mtjikuzu/civiclevy/internal/clock"
	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/httproute"
)

// ReturnDefinitionsPath is the collection path for pack-published return
// definitions.
const ReturnDefinitionsPath = "/api/v1/return-definitions"

const (
	reasonDefinitionNotFound = "definition_not_found"
	validationFailedDetail   = "validation failed"
)

// ReturnDefinitionField is the served shape of one declared return field.
type ReturnDefinitionField struct {
	ID       string   `json:"id"`
	Type     string   `json:"type"`
	Required bool     `json:"required"`
	Choices  []string `json:"choices,omitempty"`
}

// ReturnRateRow is one served dated rate row.
type ReturnRateRow struct {
	From  string `json:"from"`
	Until string `json:"until,omitempty"`
	Rate  string `json:"rate"`
}

// ReturnRateTable is one named table of dated rates.
type ReturnRateTable struct {
	Rows []ReturnRateRow `json:"rows"`
}

// ReturnBracketBand is one progressive slice of a served dated bracket row.
type ReturnBracketBand struct {
	UpTo string `json:"up_to,omitempty"`
	Rate string `json:"rate"`
}

// ReturnBracketRow is one served dated progressive band schedule.
type ReturnBracketRow struct {
	From  string              `json:"from"`
	Until string              `json:"until,omitempty"`
	Bands []ReturnBracketBand `json:"bands"`
}

// ReturnBracketTable is one named table of dated progressive band schedules.
type ReturnBracketTable struct {
	Rows []ReturnBracketRow `json:"rows"`
}

// ReturnScheduleColumn is one typed column of a served return schedule.
type ReturnScheduleColumn struct {
	ID       string   `json:"id"`
	Type     string   `json:"type"`
	Required bool     `json:"required"`
	Choices  []string `json:"choices,omitempty"`
}

// ReturnSchedule is one schedule declared by a served return definition.
type ReturnSchedule struct {
	Code     string                 `json:"code"`
	RowKey   string                 `json:"row_key"`
	MaxRows  int                    `json:"max_rows"`
	Required bool                   `json:"required"`
	Columns  []ReturnScheduleColumn `json:"columns"`
}

// ReturnDefinition is the served shape of one version of one return form.
type ReturnDefinition struct {
	ReturnType     string                        `json:"return_type"`
	Version        int                           `json:"version"`
	Edition        string                        `json:"edition"`
	EffectiveFrom  string                        `json:"effective_from"`
	EffectiveUntil string                        `json:"effective_until,omitempty"`
	Fields         []ReturnDefinitionField       `json:"fields"`
	Schedules      []ReturnSchedule              `json:"schedules,omitempty"`
	TaxDueField    string                        `json:"tax_due_field"`
	NilTemplate    map[string]json.RawMessage    `json:"nil_template"`
	Channels       []string                      `json:"channels"`
	Attachments    []string                      `json:"attachments,omitempty"`
	RateTables     map[string]ReturnRateTable    `json:"rate_tables,omitempty"`
	BracketTables  map[string]ReturnBracketTable `json:"bracket_tables,omitempty"`
}

type handler struct {
	pack  *countrypack.Pack
	clock clock.Clock
}

var definitionsAccess = httproute.Access{
	Ownership:         accessNoneValue,
	Office:            accessNoneValue,
	RequiresPrincipal: true,
	Description:       "Any authenticated principal with an assigned active office; return definitions are read-only pack data and no role or ownership check runs in the handler.",
}

// NewHandler serves the pack's versioned return definitions. It needs no
// store: definitions are validated pack data.
func NewHandler(pack *countrypack.Pack, c clock.Clock) http.Handler {
	if c == nil {
		c = clock.RealClock{}
	}
	h := handler{pack: pack, clock: c}
	mux := httproute.NewMux()
	mux.Handle(ReturnDefinitionsPath, h.handleList, httproute.GET(definitionsAccess))
	mux.Handle(ReturnDefinitionsPath+"/{return_type}", h.handleItem, httproute.GET(definitionsAccess))
	mux.HandleUnattended("/", h.handleNotFound)
	return mux
}

func (h handler) handleList(w http.ResponseWriter, r *http.Request) {
	if !requireGet(w, r) {
		return
	}
	defs := h.pack.ReturnDefinitions()
	out := make([]ReturnDefinition, 0, len(defs))
	for _, def := range defs {
		out = append(out, definitionView(def))
	}
	writeJSON(w, http.StatusOK, out)
}

func (h handler) handleItem(w http.ResponseWriter, r *http.Request) {
	if !requireGet(w, r) {
		return
	}
	day, ok := h.requestDay(w, r)
	if !ok {
		return
	}
	def, found := h.pack.ReturnDefinition(r.PathValue("return_type"), day)
	if !found {
		writeDefinitionNotFound(w, r)
		return
	}
	writeJSON(w, http.StatusOK, definitionView(def))
}

func (h handler) requestDay(w http.ResponseWriter, r *http.Request) (string, bool) {
	day := r.URL.Query().Get("date")
	if day != "" {
		return day, true
	}
	day, err := h.pack.LocalDay(h.clock.Now())
	if err != nil {
		api.WriteProblem(w, r, api.Problem{
			Type:     api.TypeBlank,
			Title:    http.StatusText(http.StatusInternalServerError),
			Status:   http.StatusInternalServerError,
			Detail:   api.SafeDetail(http.StatusInternalServerError),
			Instance: api.RequestID(r.Context()),
		})
		return "", false
	}
	return day, true
}

func scheduleViews(schedules []countrypack.ReturnSchedule) []ReturnSchedule {
	if len(schedules) == 0 {
		return nil
	}
	views := make([]ReturnSchedule, 0, len(schedules))
	for _, schedule := range schedules {
		columns := make([]ReturnScheduleColumn, 0, len(schedule.Columns))
		for _, column := range schedule.Columns {
			view := ReturnScheduleColumn{
				ID: column.ID, Type: column.Type, Required: column.Required,
			}
			if len(column.Choices) > 0 {
				view.Choices = append([]string(nil), column.Choices...)
			}
			columns = append(columns, view)
		}
		views = append(views, ReturnSchedule{
			Code: schedule.Code, RowKey: schedule.RowKey, MaxRows: schedule.MaxRows,
			Required: schedule.Required, Columns: columns,
		})
	}
	return views
}

func definitionView(def countrypack.ReturnDefinition) ReturnDefinition {
	fields := make([]ReturnDefinitionField, 0, len(def.Fields))
	for _, field := range def.Fields {
		view := ReturnDefinitionField{ID: field.ID, Type: field.Type, Required: field.Required}
		if len(field.Choices) > 0 {
			view.Choices = append([]string(nil), field.Choices...)
		}
		fields = append(fields, view)
	}
	nilTemplate := make(map[string]json.RawMessage, len(def.NilTemplate))
	for id, value := range def.NilTemplate {
		nilTemplate[id] = append(json.RawMessage(nil), value...)
	}
	var rates map[string]ReturnRateTable
	if len(def.RateTables) > 0 {
		rates = make(map[string]ReturnRateTable, len(def.RateTables))
		for name, table := range def.RateTables {
			rows := make([]ReturnRateRow, 0, len(table.Rows))
			for _, row := range table.Rows {
				rows = append(rows, ReturnRateRow{From: row.From, Until: row.Until, Rate: row.Rate})
			}
			rates[name] = ReturnRateTable{Rows: rows}
		}
	}
	return ReturnDefinition{
		ReturnType:     def.ReturnType,
		Version:        def.Version,
		Edition:        def.Edition,
		EffectiveFrom:  def.EffectiveFrom,
		EffectiveUntil: def.EffectiveUntil,
		Fields:         fields,
		Schedules:      scheduleViews(def.Schedules),
		TaxDueField:    def.TaxDueField,
		NilTemplate:    nilTemplate,
		Channels:       append([]string(nil), def.Channels...),
		Attachments:    append([]string(nil), def.Attachments...),
		RateTables:     rates,
		BracketTables:  bracketTableView(def.BracketTables),
	}
}

func bracketTableView(tables map[string]countrypack.BracketTable) map[string]ReturnBracketTable {
	if len(tables) == 0 {
		return nil
	}
	out := make(map[string]ReturnBracketTable, len(tables))
	for name, table := range tables {
		rows := make([]ReturnBracketRow, 0, len(table.Rows))
		for _, row := range table.Rows {
			bands := make([]ReturnBracketBand, 0, len(row.Bands))
			for _, band := range row.Bands {
				bands = append(bands, ReturnBracketBand{UpTo: band.UpTo, Rate: band.Rate})
			}
			rows = append(rows, ReturnBracketRow{From: row.From, Until: row.Until, Bands: bands})
		}
		out[name] = ReturnBracketTable{Rows: rows}
	}
	return out
}

func requireGet(w http.ResponseWriter, r *http.Request) bool {
	if r.Method == http.MethodGet {
		return true
	}
	w.Header().Set("Allow", http.MethodGet)
	api.WriteProblem(w, r, api.Problem{
		Type:     api.TypeBlank,
		Title:    http.StatusText(http.StatusMethodNotAllowed),
		Status:   http.StatusMethodNotAllowed,
		Detail:   api.SafeDetail(http.StatusMethodNotAllowed),
		Instance: api.RequestID(r.Context()),
	})
	return false
}

func writeDefinitionNotFound(w http.ResponseWriter, r *http.Request) {
	api.WriteProblem(w, r, api.Problem{
		Type:     api.TypeBlank,
		Title:    http.StatusText(http.StatusUnprocessableEntity),
		Status:   http.StatusUnprocessableEntity,
		Detail:   validationFailedDetail,
		Instance: api.RequestID(r.Context()),
		Errors: []api.FieldError{{
			Pointer: "/date",
			Reason:  reasonDefinitionNotFound,
			Detail:  "no return definition is in force for that return type and date",
		}},
	})
}

func (h handler) handleNotFound(w http.ResponseWriter, r *http.Request) {
	api.WriteProblem(w, r, api.Problem{
		Type:     api.TypeBlank,
		Title:    http.StatusText(http.StatusNotFound),
		Status:   http.StatusNotFound,
		Detail:   api.SafeDetail(http.StatusNotFound),
		Instance: api.RequestID(r.Context()),
	})
}

func writeJSON(w http.ResponseWriter, status int, body any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(body)
}
