package registration

import (
	"net/http"
	"reflect"
	"testing"
)

func assertCustomsReadiness(t *testing.T, s *testServer, path, body, status string, warnings ...string) {
	t.Helper()
	rec := s.request(t, tokenOwner, http.MethodPost, path, body, "")
	assertStatus(t, rec, http.StatusOK)
	var result struct {
		Readiness struct {
			Status   string   `json:"status"`
			Warnings []string `json:"warnings"`
		} `json:"customs_readiness"`
	}
	if err := decodeJSONBody(t, rec, &result); err != nil {
		t.Fatal(err)
	}
	if status == "available" && warnings == nil {
		warnings = []string{}
	}
	if result.Readiness.Status != status || !reflect.DeepEqual(result.Readiness.Warnings, warnings) {
		t.Fatalf("customs readiness = %+v, want %s %v", result.Readiness, status, warnings)
	}
}

func TestE6fTwoAcceptedImportsWarnOnceBeforeVATRequest(t *testing.T) {
	t.Parallel()
	s := newTestServer(t)
	app := approveBusiness(t, s, "000000071", "Grace", "Golf", "500000.00", []any{})
	path := laterTaxTypesPath(app.Taxpayer.TIN)
	evaluate := path + "/evaluate"
	assertCustomsReadiness(t, s, evaluate, "{}", "available")
	execR7bSQL(t, s, `INSERT INTO synthetic_customs_declaration (taxpayer, declared_on, direction, status) VALUES
 ($1,'2026-12-12','import','rejected')`, app.TaxpayerRef)
	assertCustomsReadiness(t, s, evaluate, "{}", "available")
	execR7bSQL(t, s, `INSERT INTO synthetic_customs_declaration (taxpayer, declared_on, direction, status) VALUES
 ($1,'2026-12-12','import','cancelled'),($1,'2026-06-14','import','accepted'),($1,'2026-12-16','import','accepted')`, app.TaxpayerRef)
	assertCustomsReadiness(t, s, evaluate, "{}", "available")
	execR7bSQL(t, s, `INSERT INTO synthetic_customs_declaration (taxpayer, declared_on, direction, status) VALUES
 ($1,'2026-06-15','import','accepted')`, app.TaxpayerRef)
	assertCustomsReadiness(t, s, evaluate, "{}", "available", "missing_import_registration", "vat_review")
	execR7bSQL(t, s, `INSERT INTO synthetic_customs_declaration (taxpayer, declared_on, direction, status) VALUES
 ($1,'2026-12-15','import','accepted')`, app.TaxpayerRef)
	assertCustomsReadiness(t, s, evaluate, "{}", "available", "missing_import_registration", "vat_review")
	assertCustomsReadiness(t, s, path, `{"selections":[{"type":"vat","requested_start":"2026-12-15"}]}`, "available", "missing_import_registration", "vat_review")
	assertCustomsReadiness(t, s, evaluate, "{}", "available", "missing_import_registration")
}

func TestE6fCustomsDownIsUnavailable(t *testing.T) {
	t.Parallel()
	s := newTestServer(t)
	app := approveBusiness(t, s, "000000071", "Grace", "Golf", "500000.00", []any{})
	path := laterTaxTypesPath(app.Taxpayer.TIN)
	execR7bSQL(t, s, "UPDATE synthetic_customs_source SET available=false")
	assertCustomsReadiness(t, s, path+"/evaluate", "{}", "unavailable")
	assertCustomsReadiness(t, s, path, `{"selections":[{"type":"vat","requested_start":"2026-12-15"}]}`, "unavailable")
}

func TestE6fExportsOnlyPromptVATReviewAndPendingCustomsCoversImports(t *testing.T) {
	t.Parallel()
	s := newTestServer(t)
	app := approveBusiness(t, s, "000000071", "Grace", "Golf", "500000.00", []any{})
	path := laterTaxTypesPath(app.Taxpayer.TIN)
	execR7bSQL(t, s, `INSERT INTO synthetic_customs_declaration (taxpayer, declared_on, direction, status)
 VALUES ($1,'2026-12-10','export','accepted')`, app.TaxpayerRef)
	assertCustomsReadiness(t, s, path+"/evaluate", "{}", "available", "vat_review")
	other := approveBusiness(t, s, "000000072", "Helen", "Hotel", "500000.00", []any{
		map[string]any{"type": "customs_excise", "requested_start": "on_completion"},
	})
	otherPath := laterTaxTypesPath(other.Taxpayer.TIN) + "/evaluate"
	assertCustomsReadiness(t, s, otherPath, "{}", "available")
	execR7bSQL(t, s, `INSERT INTO synthetic_customs_declaration (taxpayer, declared_on, direction, status)
 VALUES ($1,'2026-12-10','import','accepted')`, other.TaxpayerRef)
	assertCustomsReadiness(t, s, otherPath, "{}", "available", "vat_review")
}
