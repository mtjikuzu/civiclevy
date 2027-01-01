package e2e

import (
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/mtjikuzu/civiclevy/internal/filing"
)

func filingF1wDraftBody(t *testing.T, revision int) string {
	t.Helper()
	return journeyBody(t, "save clean return draft", map[string]any{
		"revision": revision,
		"fields": map[string]any{
			"box_01_std_sales":   "600000.00",
			"box_02_output_vat":  "60000.00",
			"box_03_input_vat":   "15000.00",
			"box_04_import_vat":  "2500.00",
			"box_05_net_tax_due": "42500.00",
		},
	})
}

func TestF1wAssessmentNoticeWaitsForAcknowledgementThroughHTTP(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "unavailable"), []byte("1"), 0o600); err != nil {
		t.Fatalf("write unavailable fixture: %v", err)
	}
	a := startAppWithDelivery(t, newTestDatabase(t, "filingf1wnotice").url, nil,
		deliveryStepped, map[string]string{accountingFixtureDir: dir})
	fx := registerAndApproveTaxpayer(t, a, registrationSetup{})
	vat := activateVAT(t, a, fx, "", "")
	a.dispatchPass(t)

	clk := newFilingClock(t, a)
	clk.atLocal("2027-01-05", "09:00:00")
	clk.runDailyWork()
	obligation := filingOpenObligation(t, a, testTokenApplicant1, vat.Reference)
	opened := filingOpenReturn(t, a, testTokenApplicant1, obligation.Reference)
	saved := journeyDecodeResponse[filing.ReturnView](t, "owner saves clean return",
		a.filingSubmitCall(t, "owner saves clean return", http.MethodPut,
			"/api/v1/returns/"+opened.Reference+"/draft", testTokenApplicant1,
			filingF1wDraftBody(t, 1), ""), http.StatusOK)
	if saved.Revision != 2 {
		t.Fatalf("saved draft revision = %d, want 2", saved.Revision)
	}
	submitted := a.filingSubmitCall(t, "owner submits return", http.MethodPost,
		"/api/v1/returns/"+opened.Reference+"/submission", testTokenApplicant1,
		`{"acknowledged_warnings":[]}`, "submit-f1w")
	journeyDecodeResponse[filing.ReturnVersionView](t, "owner submits return",
		submitted, http.StatusCreated)
	versionPath := "/api/v1/returns/" + opened.Reference + "/versions/1"
	handedOver := journeyDecodeResponse[filing.ReturnVersionView](t, "read handed over version",
		a.filingSubmitCall(t, "read handed over version", http.MethodGet,
			versionPath, testTokenApplicant1, "", ""), http.StatusOK)
	if handedOver.State != filing.ReturnStateHandedOver {
		t.Fatalf("version state before acknowledgement = %s, want handed_over", handedOver.State)
	}

	a.dispatchWhileAccountingUnavailable(t)
	clk.atLocal("2027-01-05", "10:00:00")
	a.dispatchWhileAccountingUnavailable(t)
	filingF1wAssertNoNotice(t, a, opened.Reference)
	stillHandedOver := journeyDecodeResponse[filing.ReturnVersionView](t, "read version after an hour",
		a.filingSubmitCall(t, "read version after an hour", http.MethodGet,
			versionPath, testTokenApplicant1, "", ""), http.StatusOK)
	if stillHandedOver.State != filing.ReturnStateHandedOver {
		t.Fatalf("version state while Accounting unavailable = %s, want handed_over",
			stillHandedOver.State)
	}

	if err := os.Remove(filepath.Join(dir, "unavailable")); err != nil {
		t.Fatalf("remove unavailable fixture: %v", err)
	}
	clk.atLocal("2027-01-05", "10:02:00")
	a.dispatchPass(t)
	a.dispatchPass(t)
	a.dispatchPass(t)
	posted := journeyDecodeResponse[filing.ReturnVersionView](t, "read posted version",
		a.filingSubmitCall(t, "read posted version", http.MethodGet,
			versionPath, testTokenApplicant1, "", ""), http.StatusOK)
	if posted.State != filing.ReturnStatePosted {
		t.Fatalf("version state after acknowledgement = %s, want posted", posted.State)
	}
	filingF1wAssertNoticeOnce(t, a, opened.Reference, obligation)

	eventID := "filing-assessment-notice:" + opened.Reference + ":v1"
	if _, err := a.filingStore.Exec(t.Context(), `
		UPDATE filing.event_delivery
		SET state = 'pending', next_attempt_at = $3, acknowledged_at = NULL,
		    lease_owner = '', lease_token = '', lease_expires_at = NULL,
		    last_error = '', updated_at = $3
		WHERE destination = 'owner_notices' AND event_id = $1 AND state = $2`,
		eventID, "acknowledged", a.clock.Now().UTC()); err != nil {
		t.Fatalf("reset assessment notice delivery for redelivery: %v", err)
	}
	a.dispatchPass(t)
	if got := readJSONCount(t, a.store,
		`SELECT count(*) FROM owner_notice WHERE event_id = $1 AND family = 'filing_assessment_notice'`,
		eventID); got != 1 {
		t.Fatalf("assessment notices after redelivery = %d, want 1", got)
	}
}

func filingF1wAssertNoNotice(t *testing.T, a *app, returnRef string) {
	t.Helper()
	if got := readJSONCount(t, a.filingStore,
		`SELECT count(*) FROM filing.outbox WHERE event_type = $1`,
		filing.EventType(filing.ActionFilingAssessmentNotice)); got != 0 {
		t.Fatalf("assessment notice events before acknowledgement = %d, want 0", got)
	}
	if got := readJSONCount(t, a.store,
		`SELECT count(*) FROM owner_notice WHERE family = 'filing_assessment_notice'`); got != 0 {
		t.Fatalf("assessment notices before acknowledgement = %d, want 0", got)
	}
	if got := readJSONString(t, a.filingStore,
		`SELECT last_value::text || ':' || is_called::text FROM filing.filing_notice_number_seq`); got != "1:true" {
		t.Fatalf("notice number sequence before acknowledgement = %s, want 1:true", got)
	}
	var state string
	if err := a.filingStore.QueryRow(t.Context(),
		`SELECT state FROM filing.return_version WHERE "return" = $1 AND version_no = 1`,
		returnRef).Scan(&state); err != nil {
		t.Fatalf("read return version state: %v", err)
	}
	if state != filing.ReturnStateHandedOver {
		t.Fatalf("stored version state before acknowledgement = %s, want handed_over", state)
	}
}

func filingF1wAssertNoticeOnce(t *testing.T, a *app, returnRef string,
	obligation filing.ObligationView,
) {
	t.Helper()
	eventID := "filing-assessment-notice:" + returnRef + ":v1"
	if got := readJSONCount(t, a.filingStore,
		`SELECT count(*) FROM filing.outbox WHERE event_type = $1`,
		filing.EventType(filing.ActionFilingAssessmentNotice)); got != 1 {
		t.Fatalf("assessment notice events after acknowledgement = %d, want 1", got)
	}
	if got := readJSONCount(t, a.filingStore,
		`SELECT count(*) FROM filing.outbox WHERE event_type = $1`,
		filing.EventType(filing.ActionLiabilityPosted)); got != 1 {
		t.Fatalf("liability_posted events = %d, want 1", got)
	}
	var channel, recipient, body, noticeNumber string
	var templateVersion int
	if err := a.store.QueryRow(t.Context(),
		`SELECT COALESCE(channel,''), COALESCE(recipient,''), COALESCE(body,''),
		        COALESCE(notice_number,''), COALESCE(template_version,0)
		 FROM owner_notice WHERE event_id = $1 AND family = 'filing_assessment_notice'`,
		eventID).Scan(&channel, &recipient, &body, &noticeNumber, &templateVersion); err != nil {
		t.Fatalf("read assessment notice: %v", err)
	}
	if channel != "email" || recipient != "ada@example.test" ||
		noticeNumber != "notice-000002" || templateVersion != 1 {
		t.Fatalf("assessment notice = %s/%s number=%s version=%d",
			channel, recipient, noticeNumber, templateVersion)
	}
	for _, want := range []string{
		"notice-000002", obligation.PeriodStart, obligation.PeriodEnd, "version 1",
		"42500.00", obligation.EffectiveDueDate, "****st", "****78",
	} {
		if !strings.Contains(body, want) {
			t.Errorf("assessment notice body %q does not contain %q", body, want)
		}
	}
	for _, forbidden := range []string{"ada@example.test", "+12345678"} {
		if strings.Contains(body, forbidden) {
			t.Errorf("assessment notice body %q exposes %q", body, forbidden)
		}
	}
	if got := readJSONCount(t, a.store,
		`SELECT count(*) FROM owner_notice WHERE event_id = $1 AND family = 'filing_assessment_notice'`,
		eventID); got != 1 {
		t.Fatalf("assessment notices after acknowledgement = %d, want 1", got)
	}
	if got := readJSONString(t, a.filingStore,
		`SELECT last_value::text || ':' || is_called::text FROM filing.filing_notice_number_seq`); got != "2:true" {
		t.Fatalf("notice number sequence after acknowledgement = %s, want 2:true", got)
	}
}
