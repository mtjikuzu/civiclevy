package filing_test

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/mtjikuzu/civiclevy/internal/api"
	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/domain"
	"github.com/mtjikuzu/civiclevy/internal/filing"
	"github.com/mtjikuzu/civiclevy/internal/filing/canon"
	"github.com/mtjikuzu/civiclevy/internal/store"
)

type f4iScenario struct {
	handler http.Handler
	store   *store.Store
	ref     string
}

func f4iShared(t *testing.T) (http.Handler, *store.Store) {
	t.Helper()
	handler, st := f1iHandler(t)
	insertFilingView(t, st, "typereg-paye", "000000001", "principal-owner", "A", "paye")
	return handler, st
}

func f4iScenarioIn(t *testing.T, handler http.Handler, st *store.Store,
	obligation, periodStart string,
) f4iScenario {
	t.Helper()
	return f4iScenarioForPeriod(t, handler, st, obligation, periodStart, "2027-01-01")
}

func f4iScenarioForPeriod(t *testing.T, handler http.Handler, st *store.Store,
	obligation, periodStart, opensOn string,
) f4iScenario {
	t.Helper()
	insertFilingObligation(t, st, f1eObligation{
		ref: obligation, registration: "typereg-paye", returnType: "paye_monthly",
		periodStart: periodStart, opensOn: opensOn,
		statutory: "2027-01-15", effective: "2027-01-15", state: "open",
	})
	opened := f1iOpenReturn(t, handler, obligation)
	return f4iScenario{handler: handler, store: st, ref: opened.Reference}
}

func f4iRow(tin, gross, withheld string) map[string]any {
	return map[string]any{
		"employee_tin": tin, "gross_remuneration": gross,
		"pension_deduction": "0.00", "paye_withheld": withheld,
	}
}

func f4iThreeRows(withheld string) []map[string]any {
	return []map[string]any{
		f4iRow("TIN-A", "50000.00", withheld),
		f4iRow("TIN-B", "50000.00", withheld),
		f4iRow("TIN-C", "50000.00", withheld),
	}
}

func f4iPayeBody(revision int, remuneration, declared string, rows []map[string]any) map[string]any {
	body := map[string]any{
		"revision": revision,
		"fields": map[string]string{
			"total_remuneration": remuneration, "total_paye_declared": declared,
		},
	}
	if rows != nil {
		body["schedules"] = map[string]any{"paye_emp_list": rows}
	}
	return body
}

func f4iSaveMap(t *testing.T, handler http.Handler, ref string, body map[string]any) *httptest.ResponseRecorder {
	t.Helper()
	raw, err := json.Marshal(body)
	if err != nil {
		t.Fatalf("encode draft body: %v", err)
	}
	return f1iRequest(t, handler, f1eOwner1(), http.MethodPut, f1iDraftPath(ref), string(raw))
}

func (s f4iScenario) save(t *testing.T, remuneration, declared string,
	rows []map[string]any,
) *httptest.ResponseRecorder {
	t.Helper()
	return f4iSaveMap(t, s.handler, s.ref, f4iPayeBody(1, remuneration, declared, rows))
}

func (s f4iScenario) validate(t *testing.T) filing.ReturnValidation {
	t.Helper()
	return f1jDecodeValidation(t, f1iRequest(t, s.handler, f1eOwner1(), http.MethodPost,
		f1jValidationPath(s.ref), "{}"))
}

func (s f4iScenario) submit(t *testing.T, key string) *httptest.ResponseRecorder {
	t.Helper()
	return f1lSubmit(t, s.handler, f1eOwner1(), s.ref, `{"acknowledged_warnings":[]}`, key)
}

func f4iSnapshot(t *testing.T, st *store.Store) string {
	t.Helper()
	var snapshot string
	if err := st.QueryRow(t.Context(),
		`SELECT
		   COALESCE((SELECT string_agg(to_jsonb(tr)::text, ',' ORDER BY tr.reference)
		             FROM tax_return tr), '') || '|' ||
		   COALESCE((SELECT string_agg(to_jsonb(rd)::text, ',' ORDER BY rd."return")
		             FROM return_draft rd), '') || '|' ||
		   COALESCE((SELECT string_agg(to_jsonb(v)::text, ',' ORDER BY v."return", v.version_no)
		             FROM return_version v), '') || '|' ||
		   COALESCE((SELECT string_agg(to_jsonb(h)::text, ',' ORDER BY h.id)
		             FROM return_version_history h), '') || '|' ||
		   COALESCE((SELECT string_agg(to_jsonb(sr)::text, ','
		               ORDER BY sr."return", sr.version_no, sr.schedule_code, sr.row_no)
		             FROM return_schedule_row sr), '') || '|' ||
		   COALESCE((SELECT string_agg(to_jsonb(o)::text, ',' ORDER BY o.reference)
		             FROM obligation o), '') || '|' ||
		   COALESCE((SELECT string_agg(to_jsonb(oh)::text, ',' ORDER BY oh.id)
		             FROM obligation_history oh), '') || '|' ||
		   COALESCE((SELECT string_agg(event_id || ':' || event_type, ',' ORDER BY event_id)
		             FROM outbox), '') || '|' ||
		   COALESCE((SELECT string_agg(to_jsonb(a)::text, ',' ORDER BY a."return", a.version_no)
		             FROM assessment a), '') || '|' ||
		   COALESCE((SELECT string_agg(to_jsonb(r)::text, ',' ORDER BY r.reference)
		             FROM filing_receipt r), '')`).Scan(&snapshot); err != nil {
		t.Fatalf("read F4i snapshot: %v", err)
	}
	return snapshot
}

func f4iAssertOnlyIssue(t *testing.T, result filing.ReturnValidation,
	pointer, reason string,
) {
	t.Helper()
	if len(result.Warnings) != 0 {
		t.Fatalf("warnings = %+v, want none", result.Warnings)
	}
	if len(result.Issues) != 1 {
		t.Fatalf("issues = %+v, want exactly one %s %s", result.Issues, pointer, reason)
	}
	issue := result.Issues[0]
	if issue.Pointer != pointer || issue.Reason != reason || issue.Detail == "" {
		t.Fatalf("issue = %+v, want %s %s with detail", issue, pointer, reason)
	}
}

func f4iAssertProblemIssue(t *testing.T, rec *httptest.ResponseRecorder,
	pointer, reason string,
) {
	t.Helper()
	if rec.Code != http.StatusUnprocessableEntity {
		t.Fatalf("status = %d, want 422; body=%s", rec.Code, rec.Body.String())
	}
	var problem api.Problem
	if err := json.Unmarshal(rec.Body.Bytes(), &problem); err != nil {
		t.Fatalf("decode problem: %v; body=%s", err, rec.Body.String())
	}
	if len(problem.Errors) != 1 || problem.Errors[0].Pointer != pointer ||
		problem.Errors[0].Reason != reason || problem.Errors[0].Detail == "" {
		t.Fatalf("problem errors = %+v, want one %s %s with detail",
			problem.Errors, pointer, reason)
	}
}

func f4iAssertUnchanged(t *testing.T, st *store.Store, before, action string) {
	t.Helper()
	if after := f4iSnapshot(t, st); after != before {
		t.Fatalf("%s changed stored state: before=%s after=%s", action, before, after)
	}
}

func TestF4iSchedules(t *testing.T) {
	handler, st := f4iShared(t)
	cases := []struct {
		name string
		run  func(t *testing.T, handler http.Handler, st *store.Store)
	}{
		{"sum mismatch against box", f4iCaseSumMismatch},
		{"duplicate row key on second row", f4iCaseDuplicateRowKey},
		{"missing required schedule", f4iCaseMissingSchedule},
		{"row rule names offending cell", f4iCaseRowRule},
		{"row limit refusal without writing", f4iCaseRowLimit},
		{"schedule shape refusals", f4iCaseScheduleShape},
		{"submitted rows keep order and digest", f4iCaseSubmittedOrder},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) { tc.run(t, handler, st) })
	}
}

func f4iCaseSumMismatch(t *testing.T, handler http.Handler, st *store.Store) {
	t.Helper()
	s := f4iScenarioIn(t, handler, st, "ob-sched-sum", "2026-12-01")
	saved := f1iDecodeReturn(t, s.save(t, "125000.00", "12500.00", f4iThreeRows("4000.00")),
		http.StatusOK)
	if len(saved.Schedules["paye_emp_list"]) != 3 ||
		string(saved.Schedules["paye_emp_list"][0]["employee_tin"]) != `"TIN-A"` ||
		string(saved.Schedules["paye_emp_list"][2]["employee_tin"]) != `"TIN-C"` {
		t.Fatalf("saved schedules = %+v, want three rows in order", saved.Schedules)
	}
	before := f4iSnapshot(t, st)
	result := s.validate(t)
	f4iAssertOnlyIssue(t, result, "/fields/total_paye_declared", "schedule_sum_mismatch")
	f1jAssertComputed(t, result.Computed, map[string]string{"total_paye_declared": "12500.00"})
	f4iAssertUnchanged(t, st, before, "validation")

	f4iAssertProblemIssue(t, s.submit(t, "f4i-sum"), "/fields/total_paye_declared",
		"schedule_sum_mismatch")
	f4iAssertUnchanged(t, st, before, "refused submission")
}

func f4iCaseDuplicateRowKey(t *testing.T, handler http.Handler, st *store.Store) {
	t.Helper()
	s := f4iScenarioIn(t, handler, st, "ob-sched-dup", "2026-11-01")
	rows := []map[string]any{
		f4iRow("TIN-A", "60000.00", "6000.00"),
		f4iRow("TIN-A", "60000.00", "6000.00"),
	}
	f1iDecodeReturn(t, s.save(t, "120000.00", "12000.00", rows), http.StatusOK)
	before := f4iSnapshot(t, st)
	pointer := "/schedules/paye_emp_list/rows/2/employee_tin"
	result := s.validate(t)
	f4iAssertOnlyIssue(t, result, pointer, "duplicate_row_key")
	f1jAssertComputed(t, result.Computed, map[string]string{"total_paye_declared": "12000.00"})
	f4iAssertUnchanged(t, st, before, "validation")

	f4iAssertProblemIssue(t, s.submit(t, "f4i-dup"), pointer, "duplicate_row_key")
	f4iAssertUnchanged(t, st, before, "refused submission")
}

func f4iCaseMissingSchedule(t *testing.T, handler http.Handler, st *store.Store) {
	t.Helper()
	s := f4iScenarioIn(t, handler, st, "ob-sched-missing", "2026-10-01")
	f1iDecodeReturn(t, s.save(t, "120000.00", "12000.00", nil), http.StatusOK)
	before := f4iSnapshot(t, st)
	result := s.validate(t)
	f4iAssertOnlyIssue(t, result, "/schedules/paye_emp_list", "required")
	f4iAssertUnchanged(t, st, before, "validation")
	f4iAssertProblemIssue(t, s.submit(t, "f4i-missing"), "/schedules/paye_emp_list", "required")
	f4iAssertUnchanged(t, st, before, "refused submission")
}

func f4iCaseRowRule(t *testing.T, handler http.Handler, st *store.Store) {
	t.Helper()
	s := f4iScenarioIn(t, handler, st, "ob-sched-row", "2026-09-01")
	rows := []map[string]any{
		f4iRow("TIN-A", "50.00", "100.00"),
		f4iRow("TIN-B", "11950.00", "11900.00"),
	}
	f1iDecodeReturn(t, s.save(t, "120000.00", "12000.00", rows), http.StatusOK)
	before := f4iSnapshot(t, st)
	pointer := "/schedules/paye_emp_list/rows/1/paye_withheld"
	result := s.validate(t)
	f4iAssertOnlyIssue(t, result, pointer, "row_arithmetic")
	f4iAssertUnchanged(t, st, before, "validation")
	f4iAssertProblemIssue(t, s.submit(t, "f4i-row"), pointer, "row_arithmetic")
	f4iAssertUnchanged(t, st, before, "refused submission")
}

func f4iCaseRowLimit(t *testing.T, _ http.Handler, st *store.Store) {
	t.Helper()
	handler := filing.NewReturnHandler(st, f4iPackWithScheduleLimit(t, 2),
		f1iClock(), f1oTestOptions()...)
	s := f4iScenarioIn(t, handler, st, "ob-sched-limit", "2026-08-01")
	before := f4iSnapshot(t, st)
	rec := s.save(t, "120000.00", "12000.00", f4iThreeRows("4000.00"))
	f4iAssertProblemIssue(t, rec, "/schedules/paye_emp_list", "schedule_row_limit")
	f4iAssertUnchanged(t, st, before, "row limit refusal")

	content := `{"fields":{"total_remuneration":"120000.00","total_paye_declared":"12000.00"},` +
		`"schedules":{"paye_emp_list":[` +
		`{"employee_tin":"TIN-A","gross_remuneration":"50000.00","pension_deduction":"0.00","paye_withheld":"4000.00"},` +
		`{"employee_tin":"TIN-B","gross_remuneration":"50000.00","pension_deduction":"0.00","paye_withheld":"4000.00"},` +
		`{"employee_tin":"TIN-C","gross_remuneration":"50000.00","pension_deduction":"0.00","paye_withheld":"4000.00"}]}}`
	if _, err := st.Exec(t.Context(),
		`UPDATE return_draft SET content = $2::jsonb WHERE "return" = $1`,
		s.ref, content); err != nil {
		t.Fatalf("store oversized draft: %v", err)
	}
	before = f4iSnapshot(t, st)
	f4iAssertOnlyIssue(t, s.validate(t), "/schedules/paye_emp_list", "schedule_row_limit")
	f4iAssertUnchanged(t, st, before, "oversized validation")
}

func f4iPackWithScheduleLimit(t *testing.T, limit int) *countrypack.Pack {
	t.Helper()
	base := f1iPack(t)
	copied := *base
	copied.Filing.Definitions = append([]countrypack.ReturnDefinition(nil), base.Filing.Definitions...)
	for i := range copied.Filing.Definitions {
		if copied.Filing.Definitions[i].ReturnType != "paye_monthly" {
			continue
		}
		def := copied.Filing.Definitions[i]
		def.Schedules = append([]countrypack.ReturnSchedule(nil), def.Schedules...)
		def.Schedules[0].MaxRows = limit
		copied.Filing.Definitions[i] = def
	}
	return &copied
}

func f4iCaseScheduleShape(t *testing.T, handler http.Handler, st *store.Store) {
	t.Helper()
	s := f4iScenarioIn(t, handler, st, "ob-sched-shape", "2026-07-01")
	before := f4iSnapshot(t, st)
	cases := []struct {
		name    string
		body    any
		pointer string
		reason  string
	}{
		{"unknown schedule", map[string]any{"paye_emp_list": []any{}, "other": []any{}},
			"/schedules/other", "unknown_field"},
		{"schedule not array", map[string]any{"paye_emp_list": "rows"},
			"/schedules/paye_emp_list", "wrong_type"},
		{"null schedule", map[string]any{"paye_emp_list": nil},
			"/schedules/paye_emp_list", "wrong_type"},
		{"row not object", map[string]any{"paye_emp_list": []any{"row"}},
			"/schedules/paye_emp_list/rows/1", "wrong_type"},
		{"unknown column", map[string]any{"paye_emp_list": []any{
			map[string]any{"employee_tin": "TIN-A", "salary": "1.00"},
		}}, "/schedules/paye_emp_list/rows/1/salary", "unknown_field"},
		{"excess precision", map[string]any{"paye_emp_list": []any{
			map[string]any{"employee_tin": "TIN-A", "paye_withheld": "10.005"},
		}}, "/schedules/paye_emp_list/rows/1/paye_withheld", "excess_precision"},
		{"wrong money type", map[string]any{"paye_emp_list": []any{
			map[string]any{"employee_tin": "TIN-A", "paye_withheld": 100},
		}}, "/schedules/paye_emp_list/rows/1/paye_withheld", "wrong_type"},
		{"null cell", map[string]any{"paye_emp_list": []any{
			map[string]any{"employee_tin": nil},
		}}, "/schedules/paye_emp_list/rows/1/employee_tin", "required"},
		{"schedules null", nil, "/schedules", "wrong_type"},
		{"schedules array", []any{}, "/schedules", "wrong_type"},
	}
	for _, tc := range cases {
		body := f4iPayeBody(1, "120000.00", "12000.00", nil)
		body["schedules"] = tc.body
		rec := f4iSaveMap(t, handler, s.ref, body)
		f4iAssertProblemIssue(t, rec, tc.pointer, tc.reason)
		f4iAssertUnchanged(t, st, before, tc.name)
	}
}

func f4iCaseSubmittedOrder(t *testing.T, handler http.Handler, st *store.Store) {
	t.Helper()
	first := f4iScenarioIn(t, handler, st, "ob-sched-order-a", "2026-06-01")
	second := f4iScenarioIn(t, handler, st, "ob-sched-order-b", "2026-05-01")
	rowsA := f4iThreeRows("4000.00")
	rowsB := []map[string]any{rowsA[2], rowsA[1], rowsA[0]}
	f1iDecodeReturn(t, first.save(t, "120000.00", "12000.00", rowsA), http.StatusOK)
	f1iDecodeReturn(t, second.save(t, "120000.00", "12000.00", rowsB), http.StatusOK)
	for _, s := range []f4iScenario{first, second} {
		clean := s.validate(t)
		if len(clean.Issues) != 0 || len(clean.Warnings) != 0 {
			t.Fatalf("validation = %+v, want clean", clean)
		}
	}
	viewA := f1lDecodeVersion(t, first.submit(t, "f4i-order-a"), http.StatusCreated)
	viewB := f1lDecodeVersion(t, second.submit(t, "f4i-order-b"), http.StatusCreated)
	f4iAssertVersionRows(t, viewA, []string{"TIN-A", "TIN-B", "TIN-C"})
	f4iAssertVersionRows(t, viewB, []string{"TIN-C", "TIN-B", "TIN-A"})
	if viewA.Digest == viewB.Digest {
		t.Fatalf("digest %s did not change when row order changed", viewA.Digest)
	}
	if viewA.Digest != f4iExpectedDigest(t, []string{"TIN-A", "TIN-B", "TIN-C"}) {
		t.Fatalf("digest A = %s, want canonical content digest", viewA.Digest)
	}
	if viewB.Digest != f4iExpectedDigest(t, []string{"TIN-C", "TIN-B", "TIN-A"}) {
		t.Fatalf("digest B = %s, want canonical reordered content digest", viewB.Digest)
	}
	f4iAssertStoredRows(t, st, first.ref, []string{"TIN-A", "TIN-B", "TIN-C"})
	f4iAssertVersionReadFromHTTP(t, handler, first.ref, viewA.Digest)
	f4iAssertScheduleRowDatabaseGuards(t, st, first.ref)
}

func f4iAssertVersionRows(t *testing.T, view filing.ReturnVersionView, wantTINs []string) {
	t.Helper()
	rows := view.Content.Schedules["paye_emp_list"]
	if len(rows) != len(wantTINs) {
		t.Fatalf("submitted schedule rows = %+v, want %d rows", rows, len(wantTINs))
	}
	for i, want := range wantTINs {
		if string(rows[i]["employee_tin"]) != `"`+want+`"` ||
			string(rows[i]["gross_remuneration"]) != `"50000.00"` ||
			string(rows[i]["paye_withheld"]) != `"4000.00"` {
			t.Fatalf("row %d = %+v, want %s with wire money values", i+1, rows[i], want)
		}
	}
}

func f4iExpectedDigest(t *testing.T, tins []string) string {
	t.Helper()
	rowMoney := func(minor int64) domain.Money { return f1lMustMoney(t, minor) }
	rows := make([]any, 0, len(tins))
	for _, tin := range tins {
		rows = append(rows, map[string]any{
			"employee_tin": tin, "gross_remuneration": rowMoney(5000000),
			"pension_deduction": rowMoney(0), "paye_withheld": rowMoney(400000),
		})
	}
	digest, err := canon.Digest(map[string]any{
		"fields": map[string]any{
			"total_remuneration":  f1lMustMoney(t, 12000000),
			"total_paye_declared": f1lMustMoney(t, 1200000),
		},
		"nil":       false,
		"schedules": map[string]any{"paye_emp_list": rows},
	})
	if err != nil {
		t.Fatalf("digest expected content: %v", err)
	}
	return digest
}

func f4iAssertStoredRows(t *testing.T, st *store.Store, ref string, wantTINs []string) {
	t.Helper()
	rows, err := st.Query(t.Context(),
		`SELECT row_no, row_key, content->>'employee_tin', content->>'paye_withheld'
		 FROM return_schedule_row WHERE "return" = $1 AND version_no = 1
		 ORDER BY schedule_code, row_no`, ref)
	if err != nil {
		t.Fatalf("query schedule rows: %v", err)
	}
	defer rows.Close()
	count := 0
	for rows.Next() {
		var rowNo int
		var rowKey, tin, withheld string
		if err := rows.Scan(&rowNo, &rowKey, &tin, &withheld); err != nil {
			t.Fatalf("scan schedule row: %v", err)
		}
		if count >= len(wantTINs) || rowNo != count+1 || rowKey != wantTINs[count] ||
			tin != wantTINs[count] || withheld != "400000" {
			t.Fatalf("stored row %d = key %s tin %s withheld %s, want %s at row %d",
				count+1, rowKey, tin, withheld, wantTINs[count], count+1)
		}
		count++
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("iterate schedule rows: %v", err)
	}
	if count != len(wantTINs) {
		t.Fatalf("stored schedule rows = %d, want %d", count, len(wantTINs))
	}
}

func f4iAssertVersionReadFromHTTP(t *testing.T, handler http.Handler, ref, wantDigest string) {
	t.Helper()
	rec := f1iRequest(t, handler, f1eOwner1(), http.MethodGet,
		f1lVersionPath(ref, 1), "")
	view := f1lDecodeVersion(t, rec, http.StatusOK)
	if view.Digest != wantDigest {
		t.Fatalf("read version digest = %s, want %s", view.Digest, wantDigest)
	}
	f4iAssertVersionRows(t, view, []string{"TIN-A", "TIN-B", "TIN-C"})
	versions := f1lDecodeVersions(t, f1iRequest(t, handler, f1eOwner1(), http.MethodGet,
		f1lVersionsPath(ref), ""))
	if len(versions) != 1 || versions[0].Digest != wantDigest {
		t.Fatalf("listed versions = %+v, want one version with digest %s", versions, wantDigest)
	}
	f4iAssertVersionRows(t, versions[0], []string{"TIN-A", "TIN-B", "TIN-C"})
}

func f4iAssertScheduleRowDatabaseGuards(t *testing.T, st *store.Store, ref string) {
	t.Helper()
	before := f4iSnapshot(t, st)
	if _, err := st.Exec(t.Context(),
		`INSERT INTO return_schedule_row ("return", version_no, schedule_code, row_no, row_key, content)
		 VALUES ($1, 1, 'paye_emp_list', 1, 'TIN-X', '{}'::jsonb)`, ref); err == nil {
		t.Fatal("direct duplicate schedule row insert succeeded")
	}
	if _, err := st.Exec(t.Context(),
		`UPDATE return_schedule_row SET row_key = 'changed' WHERE "return" = $1`, ref); err == nil {
		t.Fatal("direct schedule row update succeeded")
	}
	if _, err := st.Exec(t.Context(),
		`DELETE FROM return_schedule_row WHERE "return" = $1`, ref); err == nil {
		t.Fatal("direct schedule row delete succeeded")
	}
	f4iAssertUnchanged(t, st, before, "schedule row guard refusals")
}
