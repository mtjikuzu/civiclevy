package filing_test

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/mtjikuzu/civiclevy/internal/api"
	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/filing"
	"github.com/mtjikuzu/civiclevy/internal/store"
)

const f1jCleanDraft = `{"box_01_std_sales":"250000.00","box_02_output_vat":"25000.00",` +
	`"box_03_input_vat":"9000.00","box_04_import_vat":"1000.00","box_05_net_tax_due":"15000.00"}`

func f1jValidationPath(ref string) string {
	return "/api/v1/returns/" + ref + "/validation"
}

func f1jAssertIssue(t *testing.T, issues []api.FieldError, pointer, reason string) {
	t.Helper()
	for _, issue := range issues {
		if issue.Pointer == pointer && issue.Reason == reason && issue.Detail != "" {
			return
		}
	}
	t.Fatalf("issues = %+v, want %s %s with detail", issues, pointer, reason)
}

func f1jDecodeValidation(t *testing.T, body []byte) filing.ReturnValidation {
	t.Helper()
	var result filing.ReturnValidation
	if err := json.Unmarshal(body, &result); err != nil {
		t.Fatalf("decode validation: %v; body=%s", err, body)
	}
	return result
}

func TestF1jValidationReturnsEveryIssueWarningAndComputedValue(t *testing.T) {
	t.Parallel()
	handler, st := f1iHandler(t)
	f1iSeedRegistration(t, st, "typereg-1")
	f1iSeedObligation(t, st, "typereg-1", "ob-1", "2026-12-01", "2027-01-01", "open")
	opened := f1iOpenReturn(t, handler, "ob-1")

	draftBody := f1iSaveBody(1, map[string]string{
		"box_01_std_sales":   "250000.00",
		"box_03_input_vat":   "9000.00",
		"box_04_import_vat":  "1000.00",
		"box_05_net_tax_due": "14000.00",
	})
	f1iDecodeReturn(t, f1iRequest(t, handler, f1eOwner1(), http.MethodPut,
		f1iDraftPath(opened.Reference), draftBody), http.StatusOK)
	before := f1iSnapshot(t, st)

	rec := f1iRequest(t, handler, f1eOwner1(), http.MethodPost,
		f1jValidationPath(opened.Reference), "")
	if rec.Code != http.StatusOK {
		t.Fatalf("validation status = %d; body=%s", rec.Code, rec.Body.String())
	}
	result := f1jDecodeValidation(t, rec.Body.Bytes())
	if len(result.Issues) != 2 {
		t.Fatalf("issues = %+v, want two issues", result.Issues)
	}
	f1jAssertIssue(t, result.Issues, "/fields/box_02_output_vat", "required")
	f1jAssertIssue(t, result.Issues, "/fields/box_05_net_tax_due", "total_mismatch")
	if len(result.Warnings) != 0 {
		t.Fatalf("warnings = %+v, want none", result.Warnings)
	}
	if result.Computed["box_02_output_vat"] != "25000.00" ||
		result.Computed["box_05_net_tax_due"] != "15000.00" {
		t.Fatalf("computed = %+v, want money strings 25000.00 and 15000.00", result.Computed)
	}
	if got := f1iSnapshot(t, st); got != before {
		t.Fatalf("validation changed stored state: before=%s after=%s", before, got)
	}
	fresh := f1iDecodeReturn(t, f1iRequest(t, handler, f1eOwner1(), http.MethodGet,
		"/api/v1/returns/"+opened.Reference, ""), http.StatusOK)
	if fresh.Revision != 2 {
		t.Fatalf("draft revision = %d, want 2", fresh.Revision)
	}

	f1iDecodeReturn(t, f1iRequest(t, handler, f1eOwner1(), http.MethodPut,
		f1iDraftPath(opened.Reference),
		`{"revision":2,"fields":`+f1jCleanDraft+`}`), http.StatusOK)
	before = f1iSnapshot(t, st)
	clean := f1iRequest(t, handler, f1eOwner1(), http.MethodPost,
		f1jValidationPath(opened.Reference), "{}")
	if clean.Code != http.StatusOK {
		t.Fatalf("clean validation status = %d; body=%s", clean.Code, clean.Body.String())
	}
	cleanResult := f1jDecodeValidation(t, clean.Body.Bytes())
	if len(cleanResult.Issues) != 0 || len(cleanResult.Warnings) != 0 {
		t.Fatalf("clean validation = %+v, want no issues or warnings", cleanResult)
	}
	if cleanResult.Computed["box_02_output_vat"] != "25000.00" ||
		cleanResult.Computed["box_05_net_tax_due"] != "15000.00" {
		t.Fatalf("clean computed = %+v, want money strings", cleanResult.Computed)
	}
	if got := f1iSnapshot(t, st); got != before {
		t.Fatalf("clean validation changed stored state: before=%s after=%s", before, got)
	}

	f1iDecodeReturn(t, f1iRequest(t, handler, f1eOwner1(), http.MethodPut,
		f1iDraftPath(opened.Reference), f1iSaveBody(3, map[string]string{
			"box_01_std_sales": "100000.00", "box_02_output_vat": "10000.00",
			"box_03_input_vat": "9500.00", "box_05_net_tax_due": "500.00",
		})), http.StatusOK)
	before = f1iSnapshot(t, st)
	warn := f1iRequest(t, handler, f1eOwner1(), http.MethodPost,
		f1jValidationPath(opened.Reference), "")
	if warn.Code != http.StatusOK {
		t.Fatalf("warning validation status = %d; body=%s", warn.Code, warn.Body.String())
	}
	warnResult := f1jDecodeValidation(t, warn.Body.Bytes())
	if len(warnResult.Issues) != 0 || len(warnResult.Warnings) != 1 ||
		warnResult.Warnings[0].Code != "input_output_ratio_high" ||
		warnResult.Warnings[0].Pointer != "/fields/box_03_input_vat" {
		t.Fatalf("warning validation = %+v, want only input_output_ratio_high", warnResult)
	}
	if warnResult.Computed["box_05_net_tax_due"] != "500.00" {
		t.Fatalf("warning computed = %+v, want box_05 500.00 with optional box 4 read as zero",
			warnResult.Computed)
	}
	if got := f1iSnapshot(t, st); got != before {
		t.Fatalf("warning validation changed stored state: before=%s after=%s", before, got)
	}
}

func TestF1jValidationRefusalsLeaveDraftUnchanged(t *testing.T) {
	t.Parallel()
	handler, st := f1iHandler(t)
	f1iSeedRegistration(t, st, "typereg-1")
	f1iSeedObligation(t, st, "typereg-1", "ob-1", "2026-12-01", "2027-01-01", "open")
	opened := f1iOpenReturn(t, handler, "ob-1")
	f1iDecodeReturn(t, f1iRequest(t, handler, f1eOwner1(), http.MethodPut,
		f1iDraftPath(opened.Reference),
		`{"revision":1,"fields":`+f1jCleanDraft+`}`), http.StatusOK)
	path := f1jValidationPath(opened.Reference)
	before := f1iSnapshot(t, st)

	cases := []struct {
		name    string
		status  int
		request func() *httptest.ResponseRecorder
	}{
		{name: "other applicant", status: http.StatusNotFound, request: func() *httptest.ResponseRecorder {
			return f1iRequest(t, handler, f1eOwner2(), http.MethodPost, path, "")
		}},
		{name: "out of scope staff", status: http.StatusNotFound, request: func() *httptest.ResponseRecorder {
			return f1iRequest(t, handler, f1iCheckerB(), http.MethodPost, path, "")
		}},
		{name: "no principal", status: http.StatusUnauthorized, request: func() *httptest.ResponseRecorder {
			return f1iRequestNoPrincipal(t, handler, http.MethodPost, path, "")
		}},
		{name: "missing return", status: http.StatusNotFound, request: func() *httptest.ResponseRecorder {
			return f1iRequest(t, handler, f1eOwner1(), http.MethodPost, f1jValidationPath("return-missing"), "")
		}},
		{name: "malformed body", status: http.StatusBadRequest, request: func() *httptest.ResponseRecorder {
			return f1iRequest(t, handler, f1eOwner1(), http.MethodPost, path, "{")
		}},
		{name: "wrong method", status: http.StatusMethodNotAllowed, request: func() *httptest.ResponseRecorder {
			return f1iRequest(t, handler, f1eOwner1(), http.MethodGet, path, "")
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rec := tc.request()
			f1iAssertProblem(t, rec, tc.status, "", "")
			if got := f1iSnapshot(t, st); got != before {
				t.Fatalf("%s changed stored state: before=%s after=%s", tc.name, before, got)
			}
		})
	}
	staff := f1iRequest(t, handler, f1eCheckerA(), http.MethodPost, path, "")
	if staff.Code != http.StatusOK {
		t.Fatalf("in-scope staff validation = %d; body=%s", staff.Code, staff.Body.String())
	}
	if got := f1iSnapshot(t, st); got != before {
		t.Fatalf("staff validation changed stored state: before=%s after=%s", before, got)
	}
}

func TestF1jValidationRefusesBootstrappingViewAndMissingRateRule(t *testing.T) {
	t.Parallel()
	handler, st := f1iHandler(t)
	f1iSeedRegistration(t, st, "typereg-1")
	f1iSeedObligation(t, st, "typereg-1", "ob-1", "2026-12-01", "2027-01-01", "open")
	opened := f1iOpenReturn(t, handler, "ob-1")
	f1iDecodeReturn(t, f1iRequest(t, handler, f1eOwner1(), http.MethodPut,
		f1iDraftPath(opened.Reference),
		`{"revision":1,"fields":`+f1jCleanDraft+`}`), http.StatusOK)
	if _, err := st.Exec(t.Context(),
		`UPDATE registration_view SET view_state = $2 WHERE registration_reference = $1`,
		"typereg-1", filing.ViewBootstrapping); err != nil {
		t.Fatalf("mark view bootstrapping: %v", err)
	}
	before := f1iSnapshot(t, st)
	stale := f1iRequest(t, handler, f1eOwner1(), http.MethodPost,
		f1jValidationPath(opened.Reference), "")
	f1iAssertProblem(t, stale, http.StatusConflict, "/registration_reference", "registration_view_not_ready")
	if got := f1iSnapshot(t, st); got != before {
		t.Fatalf("refused validation changed stored state: before=%s after=%s", before, got)
	}

	missingRate := f1jPackWithoutRateRow(t)
	otherHandler, otherStore := f1iHandlerWithPack(t, missingRate)
	f1iSeedRegistration(t, otherStore, "typereg-rate")
	f1iSeedObligation(t, otherStore, "typereg-rate", "ob-rate", "2026-12-01", "2027-01-01", "open")
	other := f1iOpenReturn(t, otherHandler, "ob-rate")
	f1iDecodeReturn(t, f1iRequest(t, otherHandler, f1eOwner1(), http.MethodPut,
		f1iDraftPath(other.Reference),
		`{"revision":1,"fields":`+f1jCleanDraft+`}`), http.StatusOK)
	before = f1iSnapshot(t, otherStore)
	rule := f1iRequest(t, otherHandler, f1eOwner1(), http.MethodPost,
		f1jValidationPath(other.Reference), "")
	f1iAssertProblem(t, rule, http.StatusConflict, "/fields/box_02_output_vat", "rule_missing")
	if got := f1iSnapshot(t, otherStore); got != before {
		t.Fatalf("rule_missing validation changed stored state: before=%s after=%s", before, got)
	}
}

func f1jPackWithoutRateRow(t *testing.T) *countrypack.Pack {
	t.Helper()
	base := f1iPack(t)
	copied := *base
	copied.Filing.Definitions = append([]countrypack.ReturnDefinition(nil), base.Filing.Definitions...)
	for i := range copied.Filing.Definitions {
		def := copied.Filing.Definitions[i]
		if def.ReturnType != "vat_monthly" {
			continue
		}
		def.RateTables = map[string]countrypack.RateTable{
			"standard": {Rows: []countrypack.RateRow{{From: "2027-01-01", Rate: "10"}}},
		}
		copied.Filing.Definitions[i] = def
	}
	return &copied
}

func f1iHandlerWithPack(t *testing.T, pack *countrypack.Pack) (http.Handler, *store.Store) {
	t.Helper()
	st := openFilingTestStore(t)
	return filing.NewReturnHandler(st, pack, f1iClock()), st
}
