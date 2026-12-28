package filing_test

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"slices"
	"strings"
	"testing"
	"testing/fstest"
	"time"

	"github.com/mtjikuzu/civiclevy/internal/api"
	"github.com/mtjikuzu/civiclevy/internal/clock"
	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/filing"
	"github.com/mtjikuzu/civiclevy/internal/httproute"
	"github.com/mtjikuzu/civiclevy/internal/testpack"
)

func f1fClock() clock.Clock {
	return clock.NewFixedClock(time.Date(2026, 12, 15, 12, 0, 0, 0, time.UTC))
}

func f1fReferencePack(t *testing.T) *countrypack.Pack {
	t.Helper()
	pack, err := testpack.Default(f1fClock())
	if err != nil {
		t.Fatalf("load reference pack: %v", err)
	}
	return pack
}

func f1fRequest(t *testing.T, handler http.Handler, method, target string) *httptest.ResponseRecorder {
	t.Helper()
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, httptest.NewRequestWithContext(t.Context(), method, target, http.NoBody))
	return rec
}

func f1fAssertProblem(t *testing.T, rec *httptest.ResponseRecorder, status int, pointer, reason string) {
	t.Helper()
	if rec.Code != status {
		t.Fatalf("status = %d, want %d; body=%s", rec.Code, status, rec.Body.String())
	}
	if got := rec.Header().Get("Content-Type"); got != api.ProblemMediaType {
		t.Fatalf("Content-Type = %q, want %q", got, api.ProblemMediaType)
	}
	var problem api.Problem
	if err := json.Unmarshal(rec.Body.Bytes(), &problem); err != nil {
		t.Fatalf("decode problem: %v; body=%s", err, rec.Body.String())
	}
	if problem.Status != status || problem.Detail == "" {
		t.Fatalf("problem = %+v, want status %d and non-empty detail", problem, status)
	}
	if pointer == "" && reason == "" {
		return
	}
	if len(problem.Errors) != 1 || problem.Errors[0].Pointer != pointer || problem.Errors[0].Reason != reason || problem.Errors[0].Detail == "" {
		t.Fatalf("problem errors = %+v, want one %s %s issue with detail", problem.Errors, pointer, reason)
	}
}

func TestF1fServesReturnDefinitionsThroughHTTP(t *testing.T) {
	t.Parallel()
	pack := f1fReferencePack(t)
	handler := filing.NewHandler(pack, f1fClock())

	list := f1fRequest(t, handler, http.MethodGet, filing.ReturnDefinitionsPath)
	if list.Code != http.StatusOK || list.Header().Get("Content-Type") != "application/json" {
		t.Fatalf("list = %d %q; body=%s", list.Code, list.Header().Get("Content-Type"), list.Body.String())
	}
	var definitions []filing.ReturnDefinition
	if err := json.Unmarshal(list.Body.Bytes(), &definitions); err != nil {
		t.Fatalf("decode definitions list: %v; body=%s", err, list.Body.String())
	}
	if len(definitions) != 5 {
		t.Fatalf("definitions = %d, want 5", len(definitions))
	}
	var vat filing.ReturnDefinition
	for _, def := range definitions {
		if def.ReturnType == "vat_monthly" {
			vat = def
		}
	}
	if vat.ReturnType == "" {
		t.Fatal("definitions list has no vat_monthly entry")
	}
	assertReferenceDefinition(t, vat)

	item := f1fRequest(t, handler, http.MethodGet, filing.ReturnDefinitionsPath+"/vat_monthly?date=2026-12-01")
	if item.Code != http.StatusOK || item.Header().Get("Content-Type") != "application/json" {
		t.Fatalf("item = %d %q; body=%s", item.Code, item.Header().Get("Content-Type"), item.Body.String())
	}
	var definition filing.ReturnDefinition
	if err := json.Unmarshal(item.Body.Bytes(), &definition); err != nil {
		t.Fatalf("decode definition: %v; body=%s", err, item.Body.String())
	}
	assertReferenceDefinition(t, definition)

	clockDefault := f1fRequest(t, handler, http.MethodGet, filing.ReturnDefinitionsPath+"/vat_monthly")
	if clockDefault.Code != http.StatusOK {
		t.Fatalf("definition without date = %d; body=%s", clockDefault.Code, clockDefault.Body.String())
	}
	var defaulted filing.ReturnDefinition
	if err := json.Unmarshal(clockDefault.Body.Bytes(), &defaulted); err != nil || defaulted.Version != 1 {
		t.Fatalf("definition without date = %+v, %v", defaulted, err)
	}
}

func assertReferenceDefinition(t *testing.T, def filing.ReturnDefinition) {
	t.Helper()
	if def.ReturnType != "vat_monthly" || def.Version != 1 || def.Edition != "Simple VAT 1" ||
		def.EffectiveFrom != "2026-01-01" || def.EffectiveUntil != "" {
		t.Fatalf("definition header = %+v", def)
	}
	wantIDs := []string{"box_01_std_sales", "box_02_output_vat", "box_03_input_vat", "box_04_import_vat", "box_05_net_tax_due"}
	if len(def.Fields) != len(wantIDs) {
		t.Fatalf("fields = %+v", def.Fields)
	}
	for i, field := range def.Fields {
		if field.ID != wantIDs[i] || field.Type != countrypack.FieldTypeMoney {
			t.Fatalf("field %d = %+v", i, field)
		}
		wantRequired := field.ID != "box_04_import_vat"
		if field.Required != wantRequired {
			t.Fatalf("field %s required = %v, want %v", field.ID, field.Required, wantRequired)
		}
		if string(def.NilTemplate[field.ID]) != `"0.00"` {
			t.Fatalf("nil template %s = %s", field.ID, def.NilTemplate[field.ID])
		}
	}
	if def.TaxDueField != "box_05_net_tax_due" {
		t.Fatalf("tax_due_field = %q", def.TaxDueField)
	}
	wantChannels := []string{"api", "portal", "upload", "bulk", "counter"}
	if !slices.Equal(def.Channels, wantChannels) {
		t.Fatalf("channels = %v, want %v", def.Channels, wantChannels)
	}
	table := def.RateTables["standard"]
	if len(table.Rows) != 1 || table.Rows[0].From != "2026-01-01" || table.Rows[0].Rate != "10" {
		t.Fatalf("rate tables = %+v", def.RateTables)
	}
}

func TestF1fServesTheVersionInForceOnADateThroughHTTP(t *testing.T) {
	t.Parallel()
	pack := f1fTwoVersionPack(t)
	handler := filing.NewHandler(pack, f1fClock())
	for _, tc := range []struct {
		date    string
		version int
		fields  int
	}{
		{date: "2026-12-01", version: 1, fields: 5},
		{date: "2026-12-31", version: 1, fields: 5},
		{date: "2027-01-01", version: 2, fields: 6},
		{date: "2027-02-01", version: 2, fields: 6},
	} {
		rec := f1fRequest(t, handler, http.MethodGet, filing.ReturnDefinitionsPath+"/vat_monthly?date="+tc.date)
		if rec.Code != http.StatusOK {
			t.Fatalf("date %s = %d; body=%s", tc.date, rec.Code, rec.Body.String())
		}
		var def filing.ReturnDefinition
		if err := json.Unmarshal(rec.Body.Bytes(), &def); err != nil {
			t.Fatalf("decode date %s: %v", tc.date, err)
		}
		if def.Version != tc.version || len(def.Fields) != tc.fields {
			t.Fatalf("date %s definition = version %d with %d fields, want %d and %d",
				tc.date, def.Version, len(def.Fields), tc.version, tc.fields)
		}
	}
}

func f1fTwoVersionPack(t *testing.T) *countrypack.Pack {
	t.Helper()
	mainData, err := os.ReadFile("../countrypack/packs/republic-of-example.json")
	if err != nil {
		t.Fatalf("read reference pack: %v", err)
	}
	defData, err := os.ReadFile("../countrypack/packs/republic-of-example/vat_monthly-v1.json")
	if err != nil {
		t.Fatalf("read reference definition: %v", err)
	}
	incomeData, err := os.ReadFile("../countrypack/packs/republic-of-example/income_annual-v1.json")
	if err != nil {
		t.Fatalf("read income definition: %v", err)
	}
	var income map[string]any
	if err := json.Unmarshal(incomeData, &income); err != nil {
		t.Fatalf("decode income definition: %v", err)
	}
	quarterlyData, err := os.ReadFile("../countrypack/packs/republic-of-example/vat_quarterly-v1.json")
	if err != nil {
		t.Fatalf("read quarterly definition: %v", err)
	}
	var quarterly map[string]any
	if err := json.Unmarshal(quarterlyData, &quarterly); err != nil {
		t.Fatalf("decode quarterly definition: %v", err)
	}
	payeData, err := os.ReadFile("../countrypack/packs/republic-of-example/paye_monthly-v1.json")
	if err != nil {
		t.Fatalf("read paye definition: %v", err)
	}
	var paye map[string]any
	if err := json.Unmarshal(payeData, &paye); err != nil {
		t.Fatalf("decode paye definition: %v", err)
	}
	annualData, err := os.ReadFile("../countrypack/packs/republic-of-example/paye_annual-v1.json")
	if err != nil {
		t.Fatalf("read annual paye definition: %v", err)
	}
	var annual map[string]any
	if err := json.Unmarshal(annualData, &annual); err != nil {
		t.Fatalf("decode annual paye definition: %v", err)
	}
	var main map[string]any
	if err := json.Unmarshal(mainData, &main); err != nil {
		t.Fatalf("decode reference pack: %v", err)
	}
	var first map[string]any
	if err := json.Unmarshal(defData, &first); err != nil {
		t.Fatalf("decode reference definition: %v", err)
	}
	first["effectiveUntil"] = "2027-01-01"
	secondData, err := json.Marshal(first)
	if err != nil {
		t.Fatalf("encode second definition base: %v", err)
	}
	var second map[string]any
	if err := json.Unmarshal(secondData, &second); err != nil {
		t.Fatalf("decode second definition base: %v", err)
	}
	second["version"] = 2
	second["effectiveFrom"] = "2027-01-01"
	delete(second, "effectiveUntil")
	fields := second["fields"].([]any)
	fields = append(fields, map[string]any{"id": "box_06_extra", "type": "text", "required": false})
	second["fields"] = fields
	setReturnDefinitionFiles(t, main, []any{"republic-of-example/vat_monthly-v1.json", "republic-of-example/vat_monthly-v2.json"})
	files := fstest.MapFS{}
	f1fAddJSON(t, files, "packs/republic-of-example.json", main)
	f1fAddJSON(t, files, "packs/republic-of-example/income_annual-v1.json", income)
	f1fAddJSON(t, files, "packs/republic-of-example/paye_annual-v1.json", annual)
	f1fAddJSON(t, files, "packs/republic-of-example/paye_monthly-v1.json", paye)
	f1fAddJSON(t, files, "packs/republic-of-example/vat_monthly-v1.json", first)
	f1fAddJSON(t, files, "packs/republic-of-example/vat_monthly-v2.json", second)
	f1fAddJSON(t, files, "packs/republic-of-example/vat_quarterly-v1.json", quarterly)
	pack, err := countrypack.LoadWithFS(files, "packs/republic-of-example.json", f1fClock())
	if err != nil {
		t.Fatalf("load two-version pack: %v", err)
	}
	return pack
}

func setReturnDefinitionFiles(t *testing.T, pack map[string]any, files []any) {
	t.Helper()
	filingSection := pack["filing"].(map[string]any)
	for _, raw := range filingSection["returnTypes"].([]any) {
		rt := raw.(map[string]any)
		if rt["code"] == "vat_monthly" {
			rt["definitionFiles"] = files
			return
		}
	}
	t.Fatal("reference pack has no vat_monthly return type")
}

func f1fAddJSON(t *testing.T, files fstest.MapFS, name string, value any) {
	t.Helper()
	data, err := json.Marshal(value)
	if err != nil {
		t.Fatalf("encode %s: %v", name, err)
	}
	files[name] = &fstest.MapFile{Data: data}
}

func TestF1fMissingDefinitionIsRefusedAtDate(t *testing.T) {
	t.Parallel()
	handler := filing.NewHandler(f1fReferencePack(t), f1fClock())
	for _, target := range []string{
		filing.ReturnDefinitionsPath + "/vat_monthly?date=not-a-date",
		filing.ReturnDefinitionsPath + "/vat_monthly?date=2040-01-01",
		filing.ReturnDefinitionsPath + "/unknown?date=2026-12-01",
	} {
		rec := f1fRequest(t, handler, http.MethodGet, target)
		f1fAssertProblem(t, rec, http.StatusUnprocessableEntity, "/date", "definition_not_found")
		if !strings.Contains(rec.Body.String(), "definition_not_found") {
			t.Fatalf("refusal for %s does not name definition_not_found: %s", target, rec.Body.String())
		}
	}
}

func TestF1fDefinitionHandlerRejectsOtherMethodsAndPaths(t *testing.T) {
	t.Parallel()
	handler := filing.NewHandler(f1fReferencePack(t), f1fClock())
	post := f1fRequest(t, handler, http.MethodPost, filing.ReturnDefinitionsPath)
	f1fAssertProblem(t, post, http.StatusMethodNotAllowed, "", "")
	if post.Header().Get("Allow") != http.MethodGet {
		t.Fatalf("Allow = %q, want GET", post.Header().Get("Allow"))
	}
	missing := f1fRequest(t, handler, http.MethodGet, filing.ReturnDefinitionsPath+"/vat_monthly/extra")
	f1fAssertProblem(t, missing, http.StatusNotFound, "", "")
}

func TestF1fDefinitionHandlerExposesTwoDocumentedRoutes(t *testing.T) {
	t.Parallel()
	handler := filing.NewHandler(f1fReferencePack(t), f1fClock())
	routes := httproute.CatalogFrom(handler)
	if len(routes) != 2 {
		t.Fatalf("route catalog = %+v, want 2 routes", routes)
	}
	if routes[0].Method != http.MethodGet || routes[0].Path != filing.ReturnDefinitionsPath ||
		routes[1].Method != http.MethodGet || routes[1].Path != filing.ReturnDefinitionsPath+"/{return_type}" {
		t.Fatalf("route catalog = %+v", routes)
	}
	for _, route := range routes {
		if !route.Access.RequiresPrincipal || route.Access.Ownership != "none" || route.Access.Office != "none" {
			t.Fatalf("route access = %+v", route.Access)
		}
	}
}
