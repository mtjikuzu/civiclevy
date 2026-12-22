package registration

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/mtjikuzu/civiclevy/internal/auth"
)

const (
	emergencyIssuer = "large-supervisor-a"
	grantSuffix     = "/emergency-grants"
	grantPurpose    = "incident_review"
)

func emergencyBody() map[string]any {
	return map[string]any{"officer": "principal-maker-b", "action": "read", "purpose": grantPurpose, "justification": "urgent case review", "expires_at": fixedInstant.Add(time.Minute)}
}

func emergencyFixture(t *testing.T) (*testServer, Application, string) {
	t.Helper()
	s := newTestServer(t)
	app := approveIndividual(t, s)
	if _, err := s.store.Exec(t.Context(), "UPDATE party SET service_group='large' WHERE reference=$1", app.Party); err != nil {
		t.Fatal(err)
	}
	return s, app, dossierURL + app.Taxpayer.TIN
}

func issueReadGrant(t *testing.T, s *testServer, path string) string {
	t.Helper()
	body := mustJSON(t, emergencyBody())
	rec := s.request(t, emergencyIssuer, http.MethodPost, path+grantSuffix, body, "issue-grant")
	assertStatus(t, rec, http.StatusOK)
	var grant struct {
		Reference string `json:"reference"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &grant); err != nil || grant.Reference == "" {
		t.Fatalf("grant: %s", rec.Body)
	}
	return grant.Reference
}

func emergencyRequest(t *testing.T, s *testServer, token, path, grant, purpose, body string) *httptest.ResponseRecorder {
	t.Helper()
	method := http.MethodGet
	if body != "" {
		method = http.MethodPost
	}
	req := httptest.NewRequestWithContext(t.Context(), method, path, strings.NewReader(body))
	req.Header.Set(auth.SyntheticPrincipalHeader, token)
	req.Header.Set("Emergency-Grant", grant)
	req.Header.Set("Emergency-Purpose", purpose)
	rec := httptest.NewRecorder()
	s.handler.ServeHTTP(rec, req)
	return rec
}

func TestE14mJustifiedReadOutsideDistrictAndLargeSegmentAlertsAndDeniesWrite(t *testing.T) {
	t.Parallel()
	s, app, path := emergencyFixture(t)
	var alerts []string
	s.svc.sendNotice = func(channel, recipient, body string) bool {
		if channel != channelEmail || recipient != "security@example.test" {
			t.Fatal("wrong security recipient")
		}
		alerts = append(alerts, body)
		return true
	}
	grant := issueReadGrant(t, s, path)
	rec := emergencyRequest(t, s, tokenMakerB, path, grant, grantPurpose, "")
	assertStatus(t, rec, http.StatusOK)
	if strings.Contains(rec.Body.String(), "BANKREF12345") || rec.Header().Get("Cache-Control") != "no-store" {
		t.Fatal("unprotected response")
	}
	body := mustJSON(t, map[string]any{"kind": "individual", "purpose": "profile_amendment", "subject_party": app.Party, "profile": validIndividual()})
	assertStatus(t, emergencyRequest(t, s, tokenMakerB, "/api/v1/parties/drafts", grant, grantPurpose, body), http.StatusNotFound)
	assertStatus(t, s.request(t, tokenMakerB, http.MethodGet, path, "", ""), http.StatusNotFound)
	if len(alerts) != 2 || !strings.Contains(alerts[1], grant) {
		t.Fatalf("alerts: %v", alerts)
	}
	if scalarInt(t, s.store, "SELECT count(*) FROM audit_record WHERE action='protected_read' AND actor='principal-maker-b' AND purpose='incident_review' AND scope=$1", grant) != 1 {
		t.Fatal("missing grant use")
	}
	if scalarInt(t, s.store, "SELECT count(*) FROM emergency_grant WHERE reference=$1 AND justification='urgent case review' AND issuer='principal-large-supervisor-a'", grant) != 1 {
		t.Fatal("missing issuance evidence")
	}
}

func TestE14mExpiredGrantDeniedAndLoggedInSameSession(t *testing.T) {
	t.Parallel()
	s, _, path := emergencyFixture(t)
	c := useMutableClock(t, s)
	grant := issueReadGrant(t, s, path)
	read := func() *httptest.ResponseRecorder {
		return emergencyRequest(t, s, tokenMakerB, path, grant, grantPurpose, "")
	}
	assertStatus(t, read(), http.StatusOK)
	c.Set(fixedInstant.Add(time.Minute))
	assertStatus(t, read(), http.StatusNotFound)
	if scalarInt(t, s.store, "SELECT count(*) FROM audit_record WHERE action='refusal' AND actor='principal-maker-b' AND reason='emergency_grant_expired'") != 1 {
		t.Fatal("missing expiry refusal")
	}
}

func TestE14mIssueRequiresIndependentScopedSupervisorAndBoundedJustification(t *testing.T) {
	t.Parallel()
	s, _, path := emergencyFixture(t)
	for _, tc := range []struct {
		actor, key string
		value      any
		status     int
	}{
		{tokenMakerA, "action", "read", http.StatusForbidden},
		{tokenSupervisor, "action", "read", http.StatusNotFound},
		{emergencyIssuer, "officer", "principal-large-supervisor-a", http.StatusForbidden},
		{emergencyIssuer, "officer", " ", http.StatusUnprocessableEntity},
		{emergencyIssuer, "action", "write", http.StatusUnprocessableEntity},
		{emergencyIssuer, "purpose", " ", http.StatusUnprocessableEntity},
		{emergencyIssuer, "justification", " ", http.StatusUnprocessableEntity},
		{emergencyIssuer, "expires_at", fixedInstant, http.StatusUnprocessableEntity},
		{emergencyIssuer, "expires_at", fixedInstant.Add(2 * time.Hour), http.StatusUnprocessableEntity},
	} {
		body := emergencyBody()
		body[tc.key] = tc.value
		assertStatus(t, s.request(t, tc.actor, http.MethodPost, path+grantSuffix, mustJSON(t, body), ""), tc.status)
	}
	if scalarInt(t, s.store, "SELECT count(*) FROM emergency_grant") != 0 {
		t.Fatal("invalid grant issued")
	}
}

func TestE14mReplayAndGrantBinding(t *testing.T) {
	t.Parallel()
	s, _, path := emergencyFixture(t)
	grant := issueReadGrant(t, s, path)
	if issueReadGrant(t, s, path) != grant || scalarInt(t, s.store, "SELECT count(*) FROM audit_record WHERE action='emergency_grant_issued'") != 1 {
		t.Fatal("duplicate issue")
	}
	for _, tc := range []struct{ actor, ref, purpose string }{
		{tokenMakerA, grant, grantPurpose},
		{tokenMakerB, grant, ""},
		{tokenMakerB, grant, "other"},
		{tokenMakerB, "unknown", grantPurpose},
	} {
		assertStatus(t, emergencyRequest(t, s, tc.actor, path, tc.ref, tc.purpose, ""), http.StatusNotFound)
	}
	if _, err := s.store.Exec(t.Context(), "UPDATE emergency_grant SET officer='other'"); err == nil {
		t.Fatal("mutable grant")
	}
}

func TestE14mSecurityDeliveryFailurePreventsAccess(t *testing.T) {
	t.Parallel()
	s, _, path := emergencyFixture(t)
	grant := issueReadGrant(t, s, path)
	s.svc.sendNotice = func(_, _, _ string) bool { return false }
	assertStatus(t, emergencyRequest(t, s, tokenMakerB, path, grant, grantPurpose, ""), http.StatusInternalServerError)
	assertStatus(t, s.request(t, emergencyIssuer, http.MethodPost, path+grantSuffix, mustJSON(t, emergencyBody()), ""), http.StatusInternalServerError)
	if scalarInt(t, s.store, "SELECT count(*) FROM emergency_grant") != 1 {
		t.Fatal("grant committed without alert")
	}
}
