package filing_test

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/mtjikuzu/civiclevy/internal/api"
	"github.com/mtjikuzu/civiclevy/internal/auth"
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

func f1jDecodeValidation(t *testing.T, rec *httptest.ResponseRecorder) filing.ReturnValidation {
	t.Helper()
	if rec.Code != http.StatusOK {
		t.Fatalf("validation status = %d; body=%s", rec.Code, rec.Body.String())
	}
	var result filing.ReturnValidation
	if err := json.Unmarshal(rec.Body.Bytes(), &result); err != nil {
		t.Fatalf("decode validation: %v; body=%s", err, rec.Body.String())
	}
	return result
}

func f1jAssertComputed(t *testing.T, computed map[string]any, want map[string]string) {
	t.Helper()
	for id, value := range want {
		if computed[id] != value {
			t.Fatalf("computed[%s] = %v, want %s; all=%+v", id, computed[id], value, computed)
		}
	}
}

type f1jScenario struct {
	handler http.Handler
	store   *store.Store
	ref     string
}

func f1jNewScenario(t *testing.T) f1jScenario {
	t.Helper()
	handler, st := f1iHandler(t)
	f1iSeedRegistration(t, st, "typereg-1")
	f1iSeedObligation(t, st, "typereg-1", "ob-1", "2026-12-01", "2027-01-01", "open")
	opened := f1iOpenReturn(t, handler, "ob-1")
	return f1jScenario{handler: handler, store: st, ref: opened.Reference}
}

func (s f1jScenario) save(t *testing.T, revision int, fields string) {
	t.Helper()
	f1iDecodeReturn(t, f1iRequest(t, s.handler, f1eOwner1(), http.MethodPut,
		f1iDraftPath(s.ref), `{"revision":`+jsonNumber(revision)+`,"fields":`+fields+`}`), http.StatusOK)
}

func (s f1jScenario) validate(t *testing.T, actor auth.Principal, body string) *httptest.ResponseRecorder {
	t.Helper()
	return f1iRequest(t, s.handler, actor, http.MethodPost, f1jValidationPath(s.ref), body)
}

func jsonNumber(value int) string {
	raw, _ := json.Marshal(value)
	return string(raw)
}

func TestF1jValidationReturnsBlockingIssuesAndComputedValuesWithoutWriting(t *testing.T) {
	t.Parallel()
	s := f1jNewScenario(t)
	s.save(t, 1, `{"box_01_std_sales":"250000.00","box_03_input_vat":"9000.00",`+
		`"box_04_import_vat":"1000.00","box_05_net_tax_due":"14000.00"}`)
	before := f1iSnapshot(t, s.store)

	result := f1jDecodeValidation(t, s.validate(t, f1eOwner1(), ""))
	if len(result.Issues) != 2 || len(result.Warnings) != 0 {
		t.Fatalf("validation = %+v, want two issues and no warnings", result)
	}
	f1jAssertIssue(t, result.Issues, "/fields/box_02_output_vat", "required")
	f1jAssertIssue(t, result.Issues, "/fields/box_05_net_tax_due", "total_mismatch")
	f1jAssertComputed(t, result.Computed, map[string]string{
		"box_02_output_vat": "25000.00", "box_05_net_tax_due": "15000.00",
	})
	if got := f1iSnapshot(t, s.store); got != before {
		t.Fatalf("validation changed stored state: before=%s after=%s", before, got)
	}
	fresh := f1iDecodeReturn(t, f1iRequest(t, s.handler, f1eOwner1(), http.MethodGet,
		"/api/v1/returns/"+s.ref, ""), http.StatusOK)
	if fresh.Revision != 2 {
		t.Fatalf("draft revision = %d, want 2", fresh.Revision)
	}
}

func TestF1jValidationReturnsCleanValuesAndTypedWarning(t *testing.T) {
	t.Parallel()
	s := f1jNewScenario(t)
	s.save(t, 1, f1jCleanDraft)
	before := f1iSnapshot(t, s.store)
	clean := f1jDecodeValidation(t, s.validate(t, f1eOwner1(), "{}"))
	if len(clean.Issues) != 0 || len(clean.Warnings) != 0 {
		t.Fatalf("clean validation = %+v, want no issues or warnings", clean)
	}
	f1jAssertComputed(t, clean.Computed, map[string]string{
		"box_02_output_vat": "25000.00", "box_05_net_tax_due": "15000.00",
	})
	if got := f1iSnapshot(t, s.store); got != before {
		t.Fatalf("clean validation changed stored state: before=%s after=%s", before, got)
	}

	s.save(t, 2, `{"box_01_std_sales":"100000.00","box_02_output_vat":"10000.00",`+
		`"box_03_input_vat":"9500.00","box_05_net_tax_due":"500.00"}`)
	before = f1iSnapshot(t, s.store)
	warn := f1jDecodeValidation(t, s.validate(t, f1eOwner1(), ""))
	if len(warn.Issues) != 0 || len(warn.Warnings) != 1 ||
		warn.Warnings[0].Code != "input_output_ratio_high" ||
		warn.Warnings[0].Pointer != "/fields/box_03_input_vat" {
		t.Fatalf("warning validation = %+v, want only input_output_ratio_high", warn)
	}
	f1jAssertComputed(t, warn.Computed, map[string]string{"box_05_net_tax_due": "500.00"})
	if got := f1iSnapshot(t, s.store); got != before {
		t.Fatalf("warning validation changed stored state: before=%s after=%s", before, got)
	}
}

func TestF1jValidationRefusalsLeaveDraftUnchanged(t *testing.T) {
	t.Parallel()
	s := f1jNewScenario(t)
	s.save(t, 1, f1jCleanDraft)
	before := f1iSnapshot(t, s.store)
	cases := []struct {
		name   string
		status int
		call   func() *httptest.ResponseRecorder
	}{
		{"other applicant", http.StatusNotFound, func() *httptest.ResponseRecorder {
			return s.validate(t, f1eOwner2(), "")
		}},
		{"out of scope staff", http.StatusNotFound, func() *httptest.ResponseRecorder {
			return s.validate(t, f1iCheckerB(), "")
		}},
		{"no principal", http.StatusUnauthorized, func() *httptest.ResponseRecorder {
			return f1iRequestNoPrincipal(t, s.handler, http.MethodPost, f1jValidationPath(s.ref), "")
		}},
		{"missing return", http.StatusNotFound, func() *httptest.ResponseRecorder {
			return f1iRequest(t, s.handler, f1eOwner1(), http.MethodPost,
				f1jValidationPath("return-missing"), "")
		}},
		{"malformed body", http.StatusBadRequest, func() *httptest.ResponseRecorder {
			return s.validate(t, f1eOwner1(), "{")
		}},
		{"wrong method", http.StatusMethodNotAllowed, func() *httptest.ResponseRecorder {
			return f1iRequest(t, s.handler, f1eOwner1(), http.MethodGet, f1jValidationPath(s.ref), "")
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			f1iAssertProblem(t, tc.call(), tc.status, "", "")
			if got := f1iSnapshot(t, s.store); got != before {
				t.Fatalf("%s changed stored state: before=%s after=%s", tc.name, before, got)
			}
		})
	}
	staff := s.validate(t, f1eCheckerA(), "")
	if staff.Code != http.StatusOK {
		t.Fatalf("in-scope staff validation = %d; body=%s", staff.Code, staff.Body.String())
	}
	if got := f1iSnapshot(t, s.store); got != before {
		t.Fatalf("staff validation changed stored state: before=%s after=%s", before, got)
	}
}

func TestF1jValidationRefusesBootstrappingViewAndMissingRateRule(t *testing.T) {
	t.Parallel()
	s := f1jNewScenario(t)
	s.save(t, 1, f1jCleanDraft)
	if _, err := s.store.Exec(t.Context(),
		`UPDATE registration_view SET view_state = $2 WHERE registration_reference = $1`,
		"typereg-1", filing.ViewBootstrapping); err != nil {
		t.Fatalf("mark view bootstrapping: %v", err)
	}
	before := f1iSnapshot(t, s.store)
	f1iAssertProblem(t, s.validate(t, f1eOwner1(), ""), http.StatusConflict,
		"/registration_reference", "registration_view_not_ready")
	if got := f1iSnapshot(t, s.store); got != before {
		t.Fatalf("refused validation changed stored state: before=%s after=%s", before, got)
	}

	otherHandler, otherStore := f1iHandlerWithPack(t, f1jPackWithoutRateRow(t))
	f1iSeedRegistration(t, otherStore, "typereg-rate")
	f1iSeedObligation(t, otherStore, "typereg-rate", "ob-rate", "2026-12-01", "2027-01-01", "open")
	other := f1jScenario{handler: otherHandler, store: otherStore,
		ref: f1iOpenReturn(t, otherHandler, "ob-rate").Reference}
	other.save(t, 1, f1jCleanDraft)
	before = f1iSnapshot(t, otherStore)
	f1iAssertProblem(t, other.validate(t, f1eOwner1(), ""), http.StatusConflict,
		"/fields/box_02_output_vat", "rule_missing")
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
	return filing.NewReturnHandler(st, pack, f1iClock(), f1oTestOptions()...), st
}
