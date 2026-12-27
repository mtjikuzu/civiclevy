package e2e

import (
	"fmt"
	"net/http"
	"strings"
	"testing"

	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/filing"
)

const (
	filingJ30Pointer = "/fields/box_05_net_tax_due"
	filingJ30Line    = "/fields/box_05_net_tax_due: original 5000.00, corrected 6000.00, difference -1000.00"
)

func filingJ30Pack(pack *countrypack.Pack) {
	for i := range pack.Filing.Definitions {
		def := &pack.Filing.Definitions[i]
		if def.ReturnType != "vat_monthly" {
			continue
		}
		for j := range def.Validations {
			if def.Validations[j].Reason == "total_mismatch" {
				def.Validations[j].Tolerance = 100000
			}
		}
	}
}

func filingJ30Fields(net string) map[string]any {
	return map[string]any{
		"box_01_std_sales":   "150000.00",
		"box_02_output_vat":  "15000.00",
		"box_03_input_vat":   "9000.00",
		"box_04_import_vat":  "0.00",
		"box_05_net_tax_due": net,
	}
}

func filingJ30SaveDraft(t *testing.T, a *app, ref, net string) {
	t.Helper()
	saved := journeyDecodeResponse[filing.ReturnView](t, "owner saves F6 return draft",
		a.filingSubmitCall(t, "owner saves F6 return draft", http.MethodPut,
			"/api/v1/returns/"+ref+"/draft", testTokenApplicant1,
			journeyBody(t, "save F6 return draft", map[string]any{
				"revision": 1, "fields": filingJ30Fields(net),
			}), ""), http.StatusOK)
	if saved.Revision != 2 {
		t.Fatalf("saved F6 draft revision = %d, want 2", saved.Revision)
	}
}

func filingJ30VersionState(t *testing.T, a *app, ref string, version int) string {
	t.Helper()
	return readJSONString(t, a.filingStore,
		`SELECT state FROM filing.return_version WHERE "return" = $1 AND version_no = $2`,
		ref, version)
}

func filingJ30DispatchUntil(t *testing.T, a *app, what string, done func() bool) {
	t.Helper()
	for range 8 {
		a.dispatchPass(t)
		if done() {
			return
		}
	}
	t.Fatalf("timed out waiting for %s", what)
}

func filingJ30Snapshot(t *testing.T, a *app, ref string) string {
	t.Helper()
	noticeSequence := readJSONString(t, a.filingStore,
		`SELECT last_value::text || ':' || is_called::text FROM filing.filing_notice_number_seq`)
	return fmt.Sprintf("%+v|%s|%s", filingSnapshot(t, a),
		filingJ19DurableState(t, a, ref), noticeSequence)
}

func TestFilingJ30ArithmeticAutoCorrectionThroughHTTP(t *testing.T) {
	t.Parallel()
	a := startAppWithDelivery(t, newTestDatabase(t, "filingj30").url,
		filingJ30Pack, deliveryStepped, map[string]string{accountingFixtureDir: ""})
	fx := registerAndApproveTaxpayer(t, a, registrationSetup{})
	vat := activateVAT(t, a, fx, "", "")
	a.dispatchPass(t)
	clk := newFilingClock(t, a)
	clk.atLocal("2027-01-05", "09:00:00")
	clk.runDailyWork()
	obligation := filingOpenObligation(t, a, testTokenApplicant1, vat.Reference)
	opened := filingOpenReturn(t, a, testTokenApplicant1, obligation.Reference)
	ref := opened.Reference
	filingJ30SaveDraft(t, a, ref, "5000.00")
	submitted := journeyDecodeResponse[filing.ReturnVersionView](t, "owner files F6",
		a.filingSubmitCall(t, "owner files F6", http.MethodPost,
			"/api/v1/returns/"+ref+"/submission", testTokenApplicant1,
			`{"acknowledged_warnings":[]}`, "filing-j30-f6"), http.StatusCreated)
	if submitted.Version != 1 || submitted.State != filing.ReturnStateSubmitted ||
		string(submitted.Content.Fields["box_05_net_tax_due"]) != `"5000.00"` {
		t.Fatalf("submitted F6 version = %+v, want version 1 with the wrong total", submitted)
	}
	filingJ30AssertCorrectedVersions(t, a, ref, submitted)
	filingJ30AssertCorrectedAssessment(t, a, ref)
	filingJ30AssertCorrectionsRoute(t, a, ref)

	filingJ30DispatchUntil(t, a, "corrected version 2 posts", func() bool {
		return filingJ30VersionState(t, a, ref, 2) == filing.ReturnStatePosted
	})
	filingJ30DispatchUntil(t, a, "assessment and appendix notices delivered", func() bool {
		return readJSONCount(t, a.store,
			`SELECT count(*) FROM owner_notice WHERE family = 'filing_assessment_notice'`) == 1 &&
			readJSONCount(t, a.store,
				`SELECT count(*) FROM owner_notice WHERE family = 'filing_correction_appendix'`) == 1
	})
	filingJ30AssertNotices(t, a, ref, obligation)
	filingJ30AssertAccounting(t, a, ref)
	filingJ30AssertOutsideToleranceRefused(t, a, clk, vat.Reference)
}

func filingJ30AssertCorrectedVersions(t *testing.T, a *app, ref string,
	submitted filing.ReturnVersionView,
) {
	t.Helper()
	first := journeyDecodeResponse[filing.ReturnVersionView](t, "read replaced version 1",
		a.filingSubmitCall(t, "read replaced version 1", http.MethodGet,
			"/api/v1/returns/"+ref+"/versions/1", testTokenApplicant1, "", ""),
		http.StatusOK)
	if first.Kind != filing.ReturnKindOriginal || first.State != filing.ReturnStateReplaced ||
		first.Digest != submitted.Digest ||
		string(first.Content.Fields["box_05_net_tax_due"]) != `"5000.00"` {
		t.Fatalf("version 1 = %+v, want replaced with submitted content intact", first)
	}
	second := journeyDecodeResponse[filing.ReturnVersionView](t, "read corrected version 2",
		a.filingSubmitCall(t, "read corrected version 2", http.MethodGet,
			"/api/v1/returns/"+ref+"/versions/2", testTokenApplicant1, "", ""),
		http.StatusOK)
	if second.Kind != filing.ReturnKindAutoCorrection || second.PriorVersion != 1 ||
		second.State != filing.ReturnStateHandedOver ||
		string(second.Content.Fields["box_05_net_tax_due"]) != `"6000.00"` ||
		second.Digest == submitted.Digest || second.FiledOn != submitted.FiledOn ||
		!second.FiledAt.Equal(submitted.FiledAt) || second.Receipt != nil {
		t.Fatalf("version 2 = %+v, want auto_correction keeping the filing day", second)
	}
	if got := readJSONCount(t, a.filingStore,
		`SELECT count(*) FROM filing.correction_item WHERE "return" = $1 AND version_no = 2`,
		ref); got != 1 {
		t.Fatalf("correction items for version 2 = %d, want 1", got)
	}
}

func filingJ30AssertCorrectedAssessment(t *testing.T, a *app, ref string) {
	t.Helper()
	first := journeyDecodeResponse[filing.AssessmentView](t, "read corrected assessment",
		a.filingSubmitCall(t, "read corrected assessment", http.MethodGet,
			"/api/v1/returns/"+ref+"/versions/1/assessment", testTokenApplicant1, "", ""),
		http.StatusOK)
	if first.Outcome != filing.AssessmentOutcomeCorrected ||
		first.DeclaredTaxDue != "5000.00" || first.AssessedTaxDue != "6000.00" {
		t.Fatalf("version 1 assessment = %+v, want corrected to 6000.00", first)
	}
	second := journeyDecodeResponse[filing.AssessmentView](t, "read corrected version assessment",
		a.filingSubmitCall(t, "read corrected version assessment", http.MethodGet,
			"/api/v1/returns/"+ref+"/versions/2/assessment", testTokenApplicant1, "", ""),
		http.StatusOK)
	if second.Outcome != filing.AssessmentOutcomePassed ||
		second.DeclaredTaxDue != "6000.00" || second.AssessedTaxDue != "6000.00" ||
		second.DaysLate != 0 {
		t.Fatalf("version 2 assessment = %+v, want passed at 6000.00", second)
	}
}

func filingJ30AssertCorrectionsRoute(t *testing.T, a *app, ref string) {
	t.Helper()
	corrected := journeyDecodeResponse[[]filing.CorrectionItemView](t,
		"read corrected version corrections",
		a.filingSubmitCall(t, "read corrected version corrections", http.MethodGet,
			"/api/v1/returns/"+ref+"/versions/2/corrections", testTokenApplicant1, "", ""),
		http.StatusOK)
	want := filing.CorrectionItemView{
		Pointer: filingJ30Pointer, Original: "5000.00",
		Corrected: "6000.00", Difference: "-1000.00",
	}
	if len(corrected) != 1 || corrected[0] != want {
		t.Fatalf("version 2 corrections = %+v, want [%+v]", corrected, want)
	}
	emptyResp := a.filingSubmitCall(t, "read clean version corrections", http.MethodGet,
		"/api/v1/returns/"+ref+"/versions/1/corrections", testTokenApplicant1, "", "")
	empty := journeyDecodeResponse[[]filing.CorrectionItemView](t,
		"read clean version corrections", emptyResp, http.StatusOK)
	if len(empty) != 0 || snapshotBody(emptyResp) != "[]" {
		t.Fatalf("version 1 corrections = %+v body=%s, want empty list", empty, snapshotBody(emptyResp))
	}
}

func filingJ30AssertNotices(t *testing.T, a *app, ref string,
	obligation filing.ObligationView,
) {
	t.Helper()
	assessmentEvent := "filing-assessment-notice:" + ref + ":v2"
	var assessmentBody, assessmentNumber string
	if err := a.store.QueryRow(t.Context(),
		`SELECT COALESCE(body, ''), COALESCE(notice_number, '') FROM owner_notice
		 WHERE event_id = $1 AND family = 'filing_assessment_notice'`, assessmentEvent).
		Scan(&assessmentBody, &assessmentNumber); err != nil {
		t.Fatalf("read assessment notice: %v", err)
	}
	if assessmentNumber != "notice-000002" {
		t.Fatalf("assessment notice number = %q, want notice-000002", assessmentNumber)
	}
	for _, want := range []string{
		"notice-000002", obligation.PeriodStart, obligation.PeriodEnd,
		"version 2", "6000.00", obligation.EffectiveDueDate, "****st", "****78",
	} {
		if !strings.Contains(assessmentBody, want) {
			t.Errorf("assessment notice body %q does not contain %q", assessmentBody, want)
		}
	}

	appendixEvent := "filing-correction-appendix:" + ref + ":v2"
	var appendixBody, appendixNumber string
	if err := a.store.QueryRow(t.Context(),
		`SELECT COALESCE(body, ''), COALESCE(notice_number, '') FROM owner_notice
		 WHERE event_id = $1 AND family = 'filing_correction_appendix'`, appendixEvent).
		Scan(&appendixBody, &appendixNumber); err != nil {
		t.Fatalf("read correction appendix notice: %v", err)
	}
	if appendixNumber != "notice-000003" {
		t.Fatalf("correction appendix number = %q, want notice-000003", appendixNumber)
	}
	for _, want := range []string{
		"notice-000003", "notice-000002", obligation.PeriodStart, obligation.PeriodEnd,
		"version 2", filingJ30Line, "****st", "****78",
	} {
		if !strings.Contains(appendixBody, want) {
			t.Errorf("correction appendix body %q does not contain %q", appendixBody, want)
		}
	}
	for _, forbidden := range []string{"ada@example.test", "+12345678"} {
		if strings.Contains(assessmentBody, forbidden) || strings.Contains(appendixBody, forbidden) {
			t.Errorf("notice body exposes contact detail %q", forbidden)
		}
	}
	if got := readJSONCount(t, a.filingStore,
		`SELECT count(*) FROM filing.outbox WHERE event_type = $1`,
		filing.EventType(filing.ActionFilingCorrectionAppendix)); got != 1 {
		t.Fatalf("filing_correction_appendix events = %d, want 1", got)
	}
}

func filingJ30AssertAccounting(t *testing.T, a *app, ref string) {
	t.Helper()
	journal := readJSONString(t, a.accountingStore,
		`SELECT COALESCE(string_agg(kind || ':' || version_no::text || ':' || amount || ':' ||
		        currency, ',' ORDER BY id), '')
		 FROM accounting.journal WHERE return_reference = $1`, ref)
	if journal != "post:2:6000.00:example" {
		t.Fatalf("Accounting journal = %s, want one posting for 6000.00", journal)
	}
}

func filingJ30AssertOutsideToleranceRefused(t *testing.T, a *app, clk *filingClock,
	registration string,
) {
	t.Helper()
	clk.atLocal("2027-02-02", "09:00:00")
	clk.runDailyWork()
	obligation := filingOpenObligation(t, a, testTokenApplicant1, registration)
	opened := filingOpenReturn(t, a, testTokenApplicant1, obligation.Reference)
	filingJ30SaveDraft(t, a, opened.Reference, "4999.00")
	before := filingJ30Snapshot(t, a, opened.Reference)
	resp := a.filingSubmitCall(t, "owner files an out-of-tolerance total", http.MethodPost,
		"/api/v1/returns/"+opened.Reference+"/submission", testTokenApplicant1,
		`{"acknowledged_warnings":[]}`, "filing-j30-outside")
	journeyAssertIssue(t, "owner files an out-of-tolerance total", resp,
		filingJ30Pointer, "total_mismatch", "")
	if after := filingJ30Snapshot(t, a, opened.Reference); after != before {
		t.Fatalf("out-of-tolerance refusal changed state:\nbefore=%s\nafter=%s", before, after)
	}
}
