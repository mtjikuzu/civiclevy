package migration

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"testing/fstest"
	"time"

	"github.com/mtjikuzu/civiclevy/internal/auth"
	"github.com/mtjikuzu/civiclevy/internal/external"
)

const bindingPath = "/api/v1/parties/account-binding"

func (e *testEnv) bind(t *testing.T, body string, status int) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, bindingPath, strings.NewReader(body))
	req.Header.Set(auth.SyntheticPrincipalHeader, tokenOwner)
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	e.handler.ServeHTTP(rec, req)
	assertStatus(t, rec, status)
	return rec
}

func TestE15bSixthFailedAttemptHasRetryTime(t *testing.T) {
	t.Parallel()
	e := newTestEnv(t)
	for range 5 {
		e.bind(t, "{}", 403)
	}
	rec := e.bind(t, "{}", 429)
	if rec.Header().Get("Retry-After") != fixedInstant.Add(time.Hour).Format(http.TimeFormat) {
		t.Fatal(rec.Header())
	}
	e.checkSQL(t, "SELECT count(*)=6 FROM audit_record WHERE target_kind='account_binding'")
	// Five audited refusals, then one audited limit refusal, all by the same actor, and nothing bound.
	e.checkSQL(t, "SELECT count(*)=5 FROM audit_record WHERE target_kind='account_binding' AND action='refusal' AND reason='binding_refused' AND actor='principal-owner'")
	e.checkSQL(t, "SELECT count(*)=1 FROM audit_record WHERE target_kind='account_binding' AND action='refusal' AND reason='binding_limited' AND actor='principal-owner'")
	e.checkSQL(t, "SELECT count(*)=0 FROM history_record WHERE action='account_bound'")
	e.checkSQL(t, "SELECT count(*)=0 FROM account_binding_challenge")
}

func importedIndividual(t *testing.T) (*testEnv, string, string) {
	t.Helper()
	e := newTestEnv(t)
	rows := e.inputs(t, 1)
	rows[0].Phone = strPtr("+12345678900")
	rows[0].BirthDate = strPtr("1990-01-01")
	e.postBatch(t, stageURL, tokenMakerA, jsonBatch(t, rows), 200)
	e.postBatch(t, importURL, tokenMakerA, commitBody, 200)
	e.checkSQL(t, "SELECT input::text NOT LIKE '%12345678900%' FROM migration_row")
	const record = `{"verified":true,"principal":"principal-owner","subject":"private-subject","given_names":"Test","family_name":"Person","birth_date":"1990-01-01","gender":"female","citizenship":"HOME","vital_status":"alive","document_kind":"card","issuing_country":"HOME","document_number":"000000001","evidence_token":"PROOF12345"}`
	e.svc.party.SetEID(external.LocalEID{Files: fstest.MapFS{"verified.json": {Data: []byte(record)}, "other.json": {Data: []byte(strings.Replace(record, "000000001", "000000002", 1))}}})
	dir := t.TempDir()
	e.svc.party.SetBindingSMS(external.LocalSMS{Directory: dir})
	return e, *rows[0].TIN, dir
}

func requestBindingCode(t *testing.T, e *testEnv, tin, dir string) string {
	t.Helper()
	body := `{"tin":"` + tin + `","eid_assertion":"verified"}`
	rec := e.bind(t, body, 200)
	files, err := os.ReadDir(dir)
	if err != nil || len(files) != 1 {
		t.Fatal(files, err)
	}
	data, err := os.ReadFile(filepath.Join(dir, files[0].Name()))
	if err != nil {
		t.Fatal(err)
	}
	var msg struct{ Phone, Code string }
	if json.Unmarshal(data, &msg) != nil || msg.Phone != "+12345678900" || msg.Code == "" || strings.Contains(rec.Body.String(), msg.Code) {
		t.Fatal("wrong delivery or disclosed code")
	}
	return strings.TrimSuffix(body, "}") + `,"code":"` + msg.Code + `"}`
}

func TestE15bImportedIndividualBindsOnceWithVerifiedAssertionAndPhoneCode(t *testing.T) {
	t.Parallel()
	e, tin, dir := importedIndividual(t)
	confirm := requestBindingCode(t, e, tin, dir)
	e.bind(t, `{"tin":"`+tin+`","eid_assertion":"verified","code":"invalid"}`, 403)
	rec := e.bind(t, confirm, 200)
	if !strings.Contains(rec.Body.String(), `"bound":true`) {
		t.Fatal(rec.Body)
	}
	e.bind(t, confirm, 403)
	e.checkSQL(t, "SELECT owner='principal-owner' FROM party")
	e.checkSQL(t, "SELECT count(*)=1 FROM history_record WHERE action='account_bound'")
	e.checkSQL(t, "SELECT count(*)=0 FROM account_binding_challenge")
	// One binding event in the outbox, the code delivery and both refusals (wrong code, replay) audited.
	e.checkSQL(t, "SELECT count(*)=1 FROM domain_events_outbox WHERE event_type='io.civiclevy.registry.account_bound'")
	e.checkSQL(t, "SELECT count(*)=1 FROM audit_record WHERE target_kind='account_binding' AND reason='binding_code_sent' AND outcome='success'")
	e.checkSQL(t, "SELECT count(*)=2 FROM audit_record WHERE target_kind='account_binding' AND reason='binding_refused'")
}

func TestE15bTINAndBirthDateAloneReceiveSameRefusalAsMismatches(t *testing.T) {
	t.Parallel()
	e, tin, dir := importedIndividual(t)
	for _, body := range []string{`{"tin":"` + tin + `","birth_date":"1990-01-01"}`, `{"tin":"` + tin + `","eid_assertion":"other"}`, `{"tin":"unknown","eid_assertion":"verified"}`, `{}`} {
		rec := e.bind(t, body, 403)
		if !strings.Contains(rec.Body.String(), `"detail":"forbidden"`) {
			t.Fatal(rec.Body)
		}
	}
	if files, err := os.ReadDir(dir); err != nil || len(files) != 0 {
		t.Fatal(files, err)
	}
	e.checkSQL(t, "SELECT owner='' FROM party")
	e.checkSQL(t, "SELECT count(*)=4 FROM audit_record WHERE reason='binding_refused'")
}

func TestE15bConfirmationRechecksCurrentEligibility(t *testing.T) {
	t.Parallel()
	for label, change := range map[string]string{
		"expired":          `UPDATE account_binding_challenge SET expires_at='2026-12-15T12:00:00Z'`,
		"inactive":         `UPDATE taxpayer SET status='suspended'`,
		"missing contact":  `UPDATE party_profile_version SET profile=profile-'channels'`,
		"organisation":     `UPDATE party SET kind='organisation'`,
		"changed identity": `UPDATE identity_record SET birth_date='1991-01-01'`,
	} {
		t.Run(label, func(t *testing.T) {
			t.Parallel()
			e, tin, dir := importedIndividual(t)
			confirm := requestBindingCode(t, e, tin, dir)
			e.executeSQL(t, change)
			e.bind(t, confirm, 403)
			e.checkSQL(t, "SELECT owner='' FROM party")
		})
	}
}

func TestE15bMissingDeliveryAndUntrustedRequestsFailClosed(t *testing.T) {
	t.Parallel()
	e, tin, _ := importedIndividual(t)
	e.svc.party.SetBindingSMS(external.LocalSMS{})
	body := `{"tin":"` + tin + `","eid_assertion":"verified"}`
	e.bind(t, body, 403)
	e.postBatch(t, bindingPath, tokenMakerA, body, 403)
	e.postBatch(t, bindingPath, "", body, 401)
	e.bind(t, strings.TrimSuffix(body, "}")+`,"phone":"+12345678900"}`, 400)
	e.checkSQL(t, "SELECT count(*)=0 FROM account_binding_challenge")
}
