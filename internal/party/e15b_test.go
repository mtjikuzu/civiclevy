package party

import (
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"testing/fstest"
	"time"

	"github.com/mtjikuzu/civiclevy/internal/clock"
	"github.com/mtjikuzu/civiclevy/internal/external"
)

const (
	bindingURL  = "/api/v1/parties/account-binding"
	bindingBody = `{"tin":"synthetic-tin","eid_assertion":"resident"}`
)

func assistedBinding(t *testing.T) (*testServer, string) {
	t.Helper()
	s := newTestServer(t)
	seedApprovedParty(t, s, "assisted")
	_, err := s.store.Exec(t.Context(), `
 UPDATE party SET owner='';
 UPDATE party_application SET owner='',source='assisted',maker='officer';
 INSERT INTO taxpayer(reference,party,tin,registered_on,status,created_at)
 VALUES('tax','assisted','synthetic-tin','2026-01-01','active','2026-01-01');
 INSERT INTO identity_record(reference,kind,issuer,document_kind,number,birth_date,application,revision,lineage,party,office,state,pack_version,created_at,updated_at)
 VALUES('id','individual','HOME','card','000000001','1990-01-01','assisted-app',1,'assisted-app','assisted','A','active','EXAMPLE-1','2026-01-01','2026-01-01')`)
	if err != nil {
		t.Fatal(err)
	}
	claims := external.EIDClaims{Verified: true, Principal: "principal-owner", Subject: "subject", GivenNames: "Ada", FamilyName: "Lovelace", Gender: "female", BirthDate: "1990-01-01", Citizenship: "HOME", VitalStatus: "alive", DocumentKind: "card", IssuingCountry: "HOME", DocumentNumber: "000000001", EvidenceToken: "PROOF12345"}
	s.svc.SetEID(external.LocalEID{Files: fstest.MapFS{"resident.json": {Data: []byte(mustJSON(t, claims))}}})
	dir := t.TempDir()
	s.svc.SetBindingSMS(external.LocalSMS{Directory: dir})
	return s, dir
}

func TestE15bAssistedAccountRetriesAndAuditRollback(t *testing.T) {
	t.Parallel()
	s, dir := assistedBinding(t)
	post := func(body, key string, status int) {
		t.Helper()
		assertStatus(t, s.request(t, tokenOwner, http.MethodPost, bindingURL, body, key), status)
	}
	for range 2 {
		post(bindingBody, "send-code", 200)
	}
	files, err := os.ReadDir(dir)
	if err != nil || len(files) != 1 {
		t.Fatal(files, err)
	}
	data, err := os.ReadFile(filepath.Join(dir, files[0].Name()))
	if err != nil {
		t.Fatal(err)
	}
	var msg struct{ Code string }
	if json.Unmarshal(data, &msg) != nil || msg.Code == "" {
		t.Fatal("missing code")
	}
	body := strings.TrimSuffix(bindingBody, "}") + `,"code":"` + msg.Code + `"}`
	post(body, "send-code", 409)
	post(strings.Replace(body, msg.Code, "wrong", 1), "", 403)
	if _, err = s.store.Exec(t.Context(), "ALTER TABLE history_record ADD CONSTRAINT block_binding CHECK (action<>'account_bound')"); err != nil {
		t.Fatal(err)
	}
	post(body, "", 500)
	if scalarString(t, s.store, "SELECT owner FROM party") != "" {
		t.Fatal("bound without history")
	}
	if _, err = s.store.Exec(t.Context(), "ALTER TABLE history_record DROP CONSTRAINT block_binding"); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		post(body, "confirm-code", 200)
	}
	post(body, "", 403)
	if scalarInt(t, s.store, "SELECT count(*) FROM history_record WHERE action='account_bound'") != 1 {
		t.Fatal("unexpected binding history")
	}
	// Durable outcome: one binding event despite the retried confirmation, one audited code delivery despite
	// the retried request, and only the two real refusals (wrong code, replay after binding) audited; the
	// rolled-back confirmation left neither audit nor event behind.
	if scalarInt(t, s.store, "SELECT count(*) FROM domain_events_outbox WHERE subject='assisted' AND event_type='io.civiclevy.registry.account_bound'") != 1 {
		t.Fatal("expected one account_bound event")
	}
	if scalarInt(t, s.store, "SELECT count(*) FROM audit_record WHERE reason='binding_code_sent' AND outcome='success'") != 1 {
		t.Fatal("expected one audited code delivery")
	}
	if scalarInt(t, s.store, "SELECT count(*) FROM audit_record WHERE reason='binding_refused' AND outcome='failed'") != 2 {
		t.Fatal("expected two audited refusals")
	}
}

func TestE15bPackWindowAndRoleChecks(t *testing.T) {
	t.Parallel()
	s, _ := assistedBinding(t)
	s.svc.pack.AccountBinding.Maximum = 1
	s.svc.pack.AccountBinding.WindowMinutes = 2
	assertStatus(t, s.request(t, tokenOwner, http.MethodGet, bindingURL, "", ""), 405)
	assertStatus(t, s.request(t, "", http.MethodPost, bindingURL, bindingBody, ""), 401)
	assertStatus(t, s.request(t, tokenOwner, http.MethodPost, bindingURL, "{", ""), 400)
	for _, actor := range []string{tokenMakerA, tokenOther, tokenOwner} {
		assertStatus(t, s.request(t, actor, http.MethodPost, bindingURL, "{}", ""), 403)
	}
	assertStatus(t, s.request(t, tokenOwner, http.MethodPost, bindingURL, bindingBody, ""), 429)
	s.svc.clock = clock.NewFixedClock(fixedInstant.Add(2 * time.Minute))
	s.svc.SetBindingSMS(external.LocalSMS{})
	assertStatus(t, s.request(t, tokenOwner, http.MethodPost, bindingURL, bindingBody, ""), 403)
}
