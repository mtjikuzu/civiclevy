package countrypack

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"
	"testing/fstest"
)

const (
	f1fVATFileOne       = "republic-of-example/vat_monthly-v1.json"
	f1fVATFileTwo       = "republic-of-example/vat_monthly-v2.json"
	f1fQuarterlyFileOne = "republic-of-example/vat_quarterly-v1.json"
	f1fIncomeFileOne    = "republic-of-example/income_annual-v1.json"
	f1fPayeAnnualFile   = "republic-of-example/paye_annual-v1.json"
	f1fPayeFileOne      = "republic-of-example/paye_monthly-v1.json"
	f1fVATType          = "vat_monthly"
)

func f1fDecodeObject(t *testing.T, data []byte) map[string]any {
	t.Helper()
	var out map[string]any
	if err := json.Unmarshal(data, &out); err != nil {
		t.Fatalf("decode object: %v", err)
	}
	return out
}

func f1fCloneObject(t *testing.T, value map[string]any) map[string]any {
	t.Helper()
	data, err := json.Marshal(value)
	if err != nil {
		t.Fatalf("encode object: %v", err)
	}
	return f1fDecodeObject(t, data)
}

func f1fEdition(t *testing.T) (map[string]any, map[string]map[string]any) {
	t.Helper()
	pack := f1fDecodeObject(t, validPackBytes(t))
	definitions := make(map[string]map[string]any, 5)
	for _, name := range []string{f1fVATFileOne, f1fQuarterlyFileOne, f1fIncomeFileOne,
		f1fPayeAnnualFile, f1fPayeFileOne} {
		data, err := packsFS.ReadFile("packs/" + name)
		if err != nil {
			t.Fatalf("read reference definition %s: %v", name, err)
		}
		definitions[name] = f1fDecodeObject(t, data)
	}
	return pack, definitions
}

func f1fSetDefinitionFiles(pack map[string]any, names ...string) {
	files := make([]any, 0, len(names))
	for _, name := range names {
		files = append(files, name)
	}
	set(filingReturnType(pack, f1fVATType), "definitionFiles", files)
}

func f1fLoadFiles(t *testing.T, pack map[string]any, definitions map[string]map[string]any) (*Pack, error) {
	t.Helper()
	files := fstest.MapFS{}
	packData, err := json.Marshal(pack)
	if err != nil {
		t.Fatalf("encode pack: %v", err)
	}
	files["packs/republic-of-example.json"] = &fstest.MapFile{Data: packData}
	for name, def := range definitions {
		data, err := json.Marshal(def)
		if err != nil {
			t.Fatalf("encode definition %s: %v", name, err)
		}
		files["packs/"+name] = &fstest.MapFile{Data: data}
	}
	return LoadWithFS(files, "packs/republic-of-example.json", testClock())
}

func f1fLoad(t *testing.T, mutate func(pack map[string]any, definitions map[string]map[string]any)) (*Pack, error) {
	t.Helper()
	pack, definitions := f1fEdition(t)
	if mutate != nil {
		mutate(pack, definitions)
	}
	return f1fLoadFiles(t, pack, definitions)
}

func f1fTwoVersions(t *testing.T, firstUntil, secondFrom string) (map[string]any, map[string]map[string]any) {
	t.Helper()
	pack, definitions := f1fEdition(t)
	first := definitions[f1fVATFileOne]
	if firstUntil == "" {
		delete(first, "effectiveUntil")
	} else {
		set(first, "effectiveUntil", firstUntil)
	}
	second := f1fCloneObject(t, first)
	set(second, "version", 2)
	set(second, "effectiveFrom", secondFrom)
	delete(second, "effectiveUntil")
	definitions[f1fVATFileTwo] = second
	f1fSetDefinitionFiles(pack, f1fVATFileOne, f1fVATFileTwo)
	return pack, definitions
}

func TestF1fReferencePackLoadsVATMonthlyDefinitionVersion1(t *testing.T) {
	t.Parallel()
	pack, err := LoadWithFS(packsFS, "packs/republic-of-example.json", testClock())
	if err != nil {
		t.Fatalf("load reference pack: %v", err)
	}
	defs := pack.ReturnDefinitions()
	if len(defs) != 5 {
		t.Fatalf("reference definitions = %d, want 5", len(defs))
	}
	var vat ReturnDefinition
	for _, def := range defs {
		if def.ReturnType == f1fVATType {
			vat = def
		}
	}
	if vat.ReturnType == "" {
		t.Fatal("reference pack has no vat_monthly definition")
	}
	assertReferenceDefinitionHeader(t, vat)
	assertReferenceDefinitionFields(t, vat)
	assertReferenceDefinitionLookups(t, pack)
}

func assertReferenceDefinitionHeader(t *testing.T, def ReturnDefinition) {
	t.Helper()
	if def.ReturnType != f1fVATType || def.Version != 1 || def.Edition != "Simple VAT 1" ||
		def.EffectiveFrom != "2026-01-01" || def.EffectiveUntil != "" {
		t.Fatalf("reference definition = %+v", def)
	}
	if def.TaxDueField != "box_05_net_tax_due" {
		t.Fatalf("tax due field = %q", def.TaxDueField)
	}
	wantChannels := []string{ReturnChannelAPI, ReturnChannelPortal, ReturnChannelUpload, ReturnChannelBulk, ReturnChannelCounter}
	if !slices.Equal(def.Channels, wantChannels) {
		t.Fatalf("channels = %v, want %v", def.Channels, wantChannels)
	}
}

func assertReferenceDefinitionFields(t *testing.T, def ReturnDefinition) {
	t.Helper()
	wantFields := []ReturnField{
		{ID: "box_01_std_sales", Type: FieldTypeMoney, Required: true},
		{ID: "box_02_output_vat", Type: FieldTypeMoney, Required: true},
		{ID: "box_03_input_vat", Type: FieldTypeMoney, Required: true},
		{ID: "box_04_import_vat", Type: FieldTypeMoney, Required: false},
		{ID: "box_05_net_tax_due", Type: FieldTypeMoney, Required: true},
	}
	if !slices.EqualFunc(def.Fields, wantFields, func(a, b ReturnField) bool {
		return a.ID == b.ID && a.Type == b.Type && a.Required == b.Required && len(a.Choices) == 0
	}) {
		t.Fatalf("reference fields = %+v, want %+v", def.Fields, wantFields)
	}
	for _, field := range wantFields {
		if got := string(def.NilTemplate[field.ID]); got != `"0.00"` {
			t.Fatalf("nil template %s = %s, want \"0.00\"", field.ID, got)
		}
	}
	table := def.RateTables["standard"]
	if len(table.Rows) != 1 || table.Rows[0].From != "2026-01-01" || table.Rows[0].Until != "" || table.Rows[0].Rate != "10" {
		t.Fatalf("standard rate table = %+v", table)
	}
}

func assertReferenceDefinitionLookups(t *testing.T, pack *Pack) {
	t.Helper()
	for _, tc := range []struct {
		day    string
		wantOK bool
	}{
		{day: "2026-12-01", wantOK: true},
		{day: "2027-01-01", wantOK: true},
		{day: "2025-12-31", wantOK: false},
		{day: "2036-01-01", wantOK: false},
		{day: "not-a-day", wantOK: false},
	} {
		got, ok := pack.ReturnDefinition(f1fVATType, tc.day)
		if ok != tc.wantOK || ok && got.Version != 1 {
			t.Fatalf("ReturnDefinition(vat_monthly, %s) = %+v, %v", tc.day, got, ok)
		}
	}
	if _, ok := pack.ReturnDefinition("unknown", "2026-12-01"); ok {
		t.Fatal("unknown return type found a definition")
	}
	if _, ok := (*Pack)(nil).ReturnDefinition(f1fVATType, "2026-12-01"); ok {
		t.Fatal("nil pack found a definition")
	}
	if defs := (*Pack)(nil).ReturnDefinitions(); defs != nil {
		t.Fatalf("nil pack definitions = %v", defs)
	}
}

func TestF1fTwoVersionsMeetingOnOneJanuary(t *testing.T) {
	t.Parallel()
	pack, definitions := f1fTwoVersions(t, "2027-01-01", "2027-01-01")
	loaded, err := f1fLoadFiles(t, pack, definitions)
	if err != nil {
		t.Fatalf("load two meeting versions: %v", err)
	}
	december, ok := loaded.ReturnDefinition(f1fVATType, "2026-12-01")
	if !ok || december.Version != 1 || december.EffectiveUntil != "2027-01-01" {
		t.Fatalf("December definition = %+v, %v", december, ok)
	}
	january, ok := loaded.ReturnDefinition(f1fVATType, "2027-01-01")
	if !ok || january.Version != 2 || january.EffectiveFrom != "2027-01-01" {
		t.Fatalf("January definition = %+v, %v", january, ok)
	}
	if october, ok := loaded.ReturnDefinition(f1fVATType, "2027-10-01"); !ok || october.Version != 2 {
		t.Fatalf("October definition = %+v, %v", october, ok)
	}
}

func TestF1fStartupFailsOnOverlappingOrGappedVersions(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name       string
		firstUntil string
		secondFrom string
		want       string
	}{
		{name: "overlap", firstUntil: "2027-01-01", secondFrom: "2026-12-01", want: "overlap"},
		{name: "gap", firstUntil: "2027-01-01", secondFrom: "2027-02-01", want: "gap"},
		{name: "earlier version unbounded", firstUntil: "", secondFrom: "2027-01-01", want: "overlap"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			pack, definitions := f1fTwoVersions(t, tc.firstUntil, tc.secondFrom)
			_, err := f1fLoadFiles(t, pack, definitions)
			assertNamedFailure(t, err, "filing.returnTypes.vat_monthly.definitions", "")
			if !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("error %q does not mention %q", err, tc.want)
			}
		})
	}
	t.Run("duplicate version", func(t *testing.T) {
		t.Parallel()
		pack, definitions := f1fTwoVersions(t, "2027-01-01", "2027-01-01")
		set(definitions[f1fVATFileTwo], "version", 1)
		_, err := f1fLoadFiles(t, pack, definitions)
		assertNamedFailure(t, err, "filing.returnTypes.vat_monthly.definitions", "")
		if !strings.Contains(err.Error(), "duplicate") {
			t.Fatalf("error %q does not mention duplicate", err)
		}
	})
}

func TestF1fChecksumCoversDefinitionFiles(t *testing.T) {
	t.Parallel()
	base, err := f1fLoad(t, nil)
	if err != nil {
		t.Fatalf("load base pack: %v", err)
	}
	repeated, err := f1fLoad(t, nil)
	if err != nil || repeated.Checksum() != base.Checksum() {
		t.Fatalf("reloaded checksum = %v, %v; want %s", repeated, err, base.Checksum())
	}
	changed, err := f1fLoad(t, func(_ map[string]any, definitions map[string]map[string]any) {
		def := definitions[f1fVATFileOne]
		fields := arr(def, "fields")
		box := fields[3].(map[string]any)
		set(box, "required", true)
	})
	if err != nil {
		t.Fatalf("load changed pack: %v", err)
	}
	if changed.Checksum() == base.Checksum() {
		t.Fatalf("checksum %s did not change when a form field changed", base.Checksum())
	}
}

func f1fAllFieldTypesDefinition(t *testing.T) map[string]any {
	t.Helper()
	_, definitions := f1fEdition(t)
	def := definitions[f1fVATFileOne]
	set(def, "fields", []any{
		map[string]any{"id": "amount", "type": FieldTypeMoney, "required": true},
		map[string]any{"id": "count", "type": FieldTypeWholeNumber, "required": true},
		map[string]any{"id": "tax_rate", "type": FieldTypeRate, "required": true, "rateTable": "standard"},
		map[string]any{"id": "day", "type": FieldTypeDate, "required": false},
		map[string]any{"id": "note", "type": FieldTypeText, "required": false},
		map[string]any{"id": "status", "type": FieldTypeChoice, "required": true, "choices": []any{"a", "b"}},
		map[string]any{"id": "flag", "type": FieldTypeBoolean, "required": false},
	})
	set(def, "taxDueField", "amount")
	delete(def, "computations")
	delete(def, "validations")
	set(def, "nilTemplate", map[string]any{
		"amount": "0.00", "count": 0, "tax_rate": "0", "day": "2026-01-01",
		"note": "", "status": "a", "flag": false,
	})
	return def
}

func f1fLoadAllTypes(t *testing.T, mutate func(def map[string]any)) (*Pack, error) {
	t.Helper()
	pack, definitions := f1fEdition(t)
	definitions[f1fVATFileOne] = f1fAllFieldTypesDefinition(t)
	if mutate != nil {
		mutate(definitions[f1fVATFileOne])
	}
	return f1fLoadFiles(t, pack, definitions)
}

func TestF1fAllFieldTypesAndNilTemplateValuesLoad(t *testing.T) {
	t.Parallel()
	pack, err := f1fLoadAllTypes(t, nil)
	if err != nil {
		t.Fatalf("load all field types: %v", err)
	}
	def, ok := pack.ReturnDefinition(f1fVATType, "2026-12-01")
	if !ok || len(def.Fields) != 7 || def.Fields[2].RateTable != "standard" {
		t.Fatalf("all-types definition = %+v, %v", def, ok)
	}
}

func TestF1fNilTemplateValueTypesRejectMalformedValues(t *testing.T) {
	t.Parallel()
	cases := []struct {
		field string
		value any
	}{
		{field: "amount", value: 10},
		{field: "count", value: "one"},
		{field: "tax_rate", value: "ten"},
		{field: "day", value: "2026-02-30"},
		{field: "note", value: 12},
		{field: "status", value: "missing"},
		{field: "flag", value: "yes"},
	}
	for _, tc := range cases {
		t.Run(tc.field, func(t *testing.T) {
			t.Parallel()
			_, err := f1fLoadAllTypes(t, func(def map[string]any) {
				set(obj(def, "nilTemplate"), tc.field, tc.value)
			})
			assertNamedFailure(t, err, "filing.returnTypes.vat_monthly.definitions", "")
			if !strings.Contains(err.Error(), "nil template") {
				t.Fatalf("error %q does not name nil template", err)
			}
		})
	}
	t.Run("missing required field", func(t *testing.T) {
		t.Parallel()
		_, err := f1fLoadAllTypes(t, func(def map[string]any) {
			delete(obj(def, "nilTemplate"), "amount")
		})
		assertNamedFailure(t, err, "filing.returnTypes.vat_monthly.definitions", "")
	})
	t.Run("unknown field", func(t *testing.T) {
		t.Parallel()
		_, err := f1fLoadAllTypes(t, func(def map[string]any) {
			set(obj(def, "nilTemplate"), "ghost", "x")
		})
		assertNamedFailure(t, err, "filing.returnTypes.vat_monthly.definitions", "")
	})
	t.Run("missing template", func(t *testing.T) {
		t.Parallel()
		_, err := f1fLoadAllTypes(t, func(def map[string]any) {
			delete(def, "nilTemplate")
		})
		assertNamedFailure(t, err, "filing.returnTypes.vat_monthly.definitions", "")
	})
}

func TestF1fInvalidDefinitionsFailStartupNamingTheForm(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name   string
		mutate func(pack map[string]any, definitions map[string]map[string]any)
		reason string
	}{
		{name: "duplicate field id", reason: "unique", mutate: func(_ map[string]any, defs map[string]map[string]any) {
			fields := arr(defs[f1fVATFileOne], "fields")
			set(fields[1].(map[string]any), "id", "box_01_std_sales")
		}},
		{name: "empty field id", reason: "unique", mutate: func(_ map[string]any, defs map[string]map[string]any) {
			fields := arr(defs[f1fVATFileOne], "fields")
			set(fields[0].(map[string]any), "id", "")
		}},
		{name: "no fields", reason: "missing fields", mutate: func(_ map[string]any, defs map[string]map[string]any) {
			set(defs[f1fVATFileOne], "fields", []any{})
		}},
		{name: "unknown field type", reason: "unknown field type", mutate: func(_ map[string]any, defs map[string]map[string]any) {
			fields := arr(defs[f1fVATFileOne], "fields")
			set(fields[0].(map[string]any), "type", "decimal")
		}},
		{name: "choice without choices", reason: "choice field requires choices", mutate: func(_ map[string]any, defs map[string]map[string]any) {
			fields := arr(defs[f1fVATFileOne], "fields")
			set(fields[0].(map[string]any), "type", FieldTypeChoice)
		}},
		{name: "choice with duplicate choices", reason: "unique", mutate: func(_ map[string]any, defs map[string]map[string]any) {
			fields := arr(defs[f1fVATFileOne], "fields")
			set(fields[0].(map[string]any), "type", FieldTypeChoice)
			set(fields[0].(map[string]any), "choices", []any{"a", "a"})
		}},
		{name: "money with choices", reason: "choices only apply", mutate: func(_ map[string]any, defs map[string]map[string]any) {
			fields := arr(defs[f1fVATFileOne], "fields")
			set(fields[0].(map[string]any), "choices", []any{"a"})
		}},
		{name: "missing tax due field", reason: "missing tax due field", mutate: func(_ map[string]any, defs map[string]map[string]any) {
			set(defs[f1fVATFileOne], "taxDueField", "box_99")
		}},
		{name: "tax due field not money", reason: "tax due field must be money", mutate: func(_ map[string]any, defs map[string]map[string]any) {
			fields := arr(defs[f1fVATFileOne], "fields")
			set(fields[4].(map[string]any), "type", FieldTypeText)
			set(defs[f1fVATFileOne], "nilTemplate", map[string]any{
				"box_01_std_sales": "0.00", "box_02_output_vat": "0.00", "box_03_input_vat": "0.00",
				"box_04_import_vat": "0.00", "box_05_net_tax_due": "",
			})
		}},
		{name: "missing referenced rate table", reason: "referenced rate table missing", mutate: func(_ map[string]any, defs map[string]map[string]any) {
			fields := arr(defs[f1fVATFileOne], "fields")
			set(fields[0].(map[string]any), "rateTable", "missing")
		}},
		{name: "empty rate table", reason: "rate table has no rows", mutate: func(_ map[string]any, defs map[string]map[string]any) {
			set(defs[f1fVATFileOne], "rateTables", map[string]any{"standard": map[string]any{"rows": []any{}}})
		}},
		{name: "invalid rate row date", reason: "invalid rate row dates", mutate: func(_ map[string]any, defs map[string]map[string]any) {
			rateTables := obj(defs[f1fVATFileOne], "rateTables")
			table := obj(rateTables, "standard")
			rows := arr(table, "rows")
			set(rows[0].(map[string]any), "until", "2025-01-01")
		}},
		{name: "invalid rate row rate", reason: "invalid rate", mutate: func(_ map[string]any, defs map[string]map[string]any) {
			rateTables := obj(defs[f1fVATFileOne], "rateTables")
			table := obj(rateTables, "standard")
			rows := arr(table, "rows")
			set(rows[0].(map[string]any), "rate", "ten")
		}},
		{name: "unknown channel", reason: "channel", mutate: func(_ map[string]any, defs map[string]map[string]any) {
			set(defs[f1fVATFileOne], "channels", []any{"api", "pigeon"})
		}},
		{name: "duplicate channel", reason: "channel", mutate: func(_ map[string]any, defs map[string]map[string]any) {
			set(defs[f1fVATFileOne], "channels", []any{"api", "api"})
		}},
		{name: "missing channels", reason: "missing channels", mutate: func(_ map[string]any, defs map[string]map[string]any) {
			set(defs[f1fVATFileOne], "channels", []any{})
		}},
		{name: "zero version", reason: "version", mutate: func(_ map[string]any, defs map[string]map[string]any) {
			set(defs[f1fVATFileOne], "version", 0)
		}},
		{name: "missing edition", reason: "missing edition", mutate: func(_ map[string]any, defs map[string]map[string]any) {
			set(defs[f1fVATFileOne], "edition", "")
		}},
		{name: "invalid effective from", reason: "effectiveFrom", mutate: func(_ map[string]any, defs map[string]map[string]any) {
			set(defs[f1fVATFileOne], "effectiveFrom", "2026-02-30")
		}},
		{name: "effective until before from", reason: "effectiveUntil", mutate: func(_ map[string]any, defs map[string]map[string]any) {
			set(defs[f1fVATFileOne], "effectiveUntil", "2026-01-01")
		}},
		{name: "return type mismatch", reason: "does not match", mutate: func(_ map[string]any, defs map[string]map[string]any) {
			set(defs[f1fVATFileOne], "returnType", "paye_monthly")
		}},
		{name: "missing definition file", reason: "missing definition file", mutate: func(pack map[string]any, _ map[string]map[string]any) {
			f1fSetDefinitionFiles(pack, "republic-of-example/absent.json")
		}},
		{name: "escaped definition path", reason: "definition file path", mutate: func(pack map[string]any, _ map[string]map[string]any) {
			f1fSetDefinitionFiles(pack, "../escape.json")
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			_, err := f1fLoad(t, tc.mutate)
			assertNamedFailure(t, err, "filing.returnTypes.vat_monthly", "")
			if !strings.Contains(err.Error(), tc.reason) {
				t.Fatalf("error %q does not contain %q", err, tc.reason)
			}
		})
	}
}

func TestF1fMalformedDefinitionFileFailsStartup(t *testing.T) {
	t.Parallel()
	for _, raw := range []string{"{", `{"returnType":"vat_monthly"} {"extra":true}`} {
		pack, _ := f1fEdition(t)
		files := fstest.MapFS{}
		packData, err := json.Marshal(pack)
		if err != nil {
			t.Fatalf("encode pack: %v", err)
		}
		files["packs/republic-of-example.json"] = &fstest.MapFile{Data: packData}
		incomeData, readErr := packsFS.ReadFile("packs/" + f1fIncomeFileOne)
		if readErr != nil {
			t.Fatalf("read income definition: %v", readErr)
		}
		files["packs/"+f1fIncomeFileOne] = &fstest.MapFile{Data: incomeData}
		quarterlyData, readErr := packsFS.ReadFile("packs/" + f1fQuarterlyFileOne)
		if readErr != nil {
			t.Fatalf("read quarterly definition: %v", readErr)
		}
		files["packs/"+f1fQuarterlyFileOne] = &fstest.MapFile{Data: quarterlyData}
		payeData, readErr := packsFS.ReadFile("packs/" + f1fPayeFileOne)
		if readErr != nil {
			t.Fatalf("read paye definition: %v", readErr)
		}
		files["packs/"+f1fPayeFileOne] = &fstest.MapFile{Data: payeData}
		annualData, readErr := packsFS.ReadFile("packs/" + f1fPayeAnnualFile)
		if readErr != nil {
			t.Fatalf("read annual paye definition: %v", readErr)
		}
		files["packs/"+f1fPayeAnnualFile] = &fstest.MapFile{Data: annualData}
		files["packs/"+f1fVATFileOne] = &fstest.MapFile{Data: []byte(raw)}
		_, err = LoadWithFS(files, "packs/republic-of-example.json", testClock())
		assertNamedFailure(t, err, "filing.returnTypes.vat_monthly", "")
	}
}

func TestF1fLoadWithFSRejectsMissingFilesystemAndFile(t *testing.T) {
	t.Parallel()
	if _, err := LoadWithFS(nil, "packs/republic-of-example.json", testClock()); err == nil {
		t.Fatal("LoadWithFS(nil) = nil error, want missing filesystem")
	}
	if _, err := LoadWithFS(fstest.MapFS{}, "packs/republic-of-example.json", testClock()); err == nil {
		t.Fatal("LoadWithFS(empty) = nil error, want missing pack file")
	}
	pack, definitions := f1fEdition(t)
	set(definitions[f1fVATFileOne], "unexpected", true)
	if _, err := f1fLoadFiles(t, pack, definitions); err == nil {
		t.Fatal("unknown definition field = nil error, want decode error")
	}
}
