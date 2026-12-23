package registration

import (
	"encoding/json"
	"net/http"
	"slices"
	"testing"
	"time"

	"github.com/mtjikuzu/civiclevy/internal/credential"
)

const refundPath = "/refund-certificates"
const refundsAPI = "/api/v1/refunds/certificates/"
const refundDecision = `{"revision":1}`

func refundMission(t *testing.T) (*testServer, *mutableClock, string) {
	t.Helper()
	s := newTestServer(t)
	clk := useMutableClock(t, s)
	s.clock = clk
	clk.Set(time.Date(2026, 4, 1, 9, 0, 0, 0, time.UTC))
	p := e10aMissionProfile()
	p["accreditation_valid_from"] = "2026-04-01"
	p["exemption_scope"] = "vat_refund"
	e7bApproveOrganisation(t, s, p)
	return s, clk, "/api/v1/accreditations/" + exemptionView(t, s).Accreditation.Reference
}

func refundProposalPath(t *testing.T, s *testServer, path, previous string) string {
	t.Helper()
	body := mustJSON(t, map[string]any{"revision": 1, "valid_from": "2026-04-01", "valid_until": "2026-06-30", "signatories": []string{"Officer A", "Officer B"}, "previous_serial": previous})
	rec := s.request(t, tokenMakerCheckerA, http.MethodPost, path+refundPath, body, "")
	assertStatus(t, rec, http.StatusOK)
	var result struct{ Reference string }
	if err := json.Unmarshal(rec.Body.Bytes(), &result); err != nil {
		t.Fatal(err)
	}
	return path + refundPath + "/" + result.Reference + "/approve"
}

func issueRefund(t *testing.T, s *testServer, path, previous string) string {
	t.Helper()
	approve := refundProposalPath(t, s, path, previous)
	assertStatus(t, s.request(t, tokenMakerCheckerA, http.MethodPost, approve, refundDecision, ""), http.StatusForbidden)
	assertStatus(t, s.request(t, tokenCheckerB, http.MethodPost, approve, refundDecision, ""), http.StatusNotFound)
	rec := s.request(t, tokenCheckerA, http.MethodPost, approve, refundDecision, "")
	assertStatus(t, rec, http.StatusOK)
	var result struct{ Serial, Credential string }
	if err := json.Unmarshal(rec.Body.Bytes(), &result); err != nil || result.Serial == "" {
		t.Fatal(rec.Body.String())
	}
	signer, err := credential.NewSigner(s.svc.pack)
	if err != nil {
		t.Fatal(err)
	}
	doc, err := credential.VerifyCredential(result.Credential, signer.PublicKey())
	if err != nil || doc.ValidFrom != "2026-04-01T00:00:00Z" || doc.ValidUntil != "2026-06-30T23:59:59Z" {
		t.Fatalf("signed dates %+v %v", doc, err)
	}
	terms := doc.CredentialSubject.Refund
	policy, _ := s.svc.pack.FindAccreditation("mission")
	if terms == nil || terms.Ceiling != policy.RefundCeilings["quarterly"] || !slices.Equal(terms.Signatories, []string{"Officer A", "Officer B"}) || doc.ID != "urn:civiclevy:credential:"+result.Serial || doc.CredentialStatus == nil {
		t.Fatalf("signed refund terms %+v", terms)
	}
	return result.Serial
}

func assertRefund(t *testing.T, s *testServer, serial, want string) {
	t.Helper()
	rec := s.request(t, tokenService, http.MethodGet, refundsAPI+serial, "", "")
	assertStatus(t, rec, http.StatusOK)
	var result struct{ Serial, State string }
	if err := json.Unmarshal(rec.Body.Bytes(), &result); err != nil || result.Serial != serial || result.State != want {
		t.Fatalf("want %s %s, got %s", serial, want, rec.Body.String())
	}
}

func TestE10bRefundsSeesActiveThroughJuneAndExpiredJuly(t *testing.T) {
	t.Parallel()
	s, clk, path := refundMission(t)
	serial := issueRefund(t, s, path, "")
	clk.Set(time.Date(2026, 6, 30, 23, 59, 59, 0, time.UTC))
	assertRefund(t, s, serial, "active")
	clk.Set(time.Date(2026, 7, 1, 0, 0, 0, 0, time.UTC))
	assertRefund(t, s, serial, "expired")
	// Issue left one approved request and one valid credential carrying the
	// serial, ceiling dates and two signatories. Expiry is read from the dates, so
	// nothing in storage changed when the clock passed 30 June.
	requireRows(t, s, "approved request by the independent checker", 1, `SELECT count(*) FROM refund_certificate_request WHERE maker='principal-maker-checker-a' AND approved_by='principal-checker-a' AND valid_from='2026-04-01' AND valid_until='2026-06-30' AND cardinality(signatories)=2 AND previous_serial=''`)
	requireRows(t, s, "stored valid credential", 1, `SELECT count(*) FROM issued_credential WHERE kind='vat_refund' AND serial=$1 AND status='valid' AND valid_until='2026-06-30' AND invalidated_at IS NULL`, serial)
	requireRows(t, s, "proposal history", 1, `SELECT count(*) FROM history_record WHERE action='refund_certificate_proposed' AND actor='principal-maker-checker-a'`)
	requireRows(t, s, "approval history", 1, `SELECT count(*) FROM history_record WHERE action='refund_certificate_approved' AND actor='principal-checker-a'`)
	requireRows(t, s, "credential issue history", 1, `SELECT count(*) FROM history_record WHERE action='credential_issued' AND actor='principal-checker-a'`)
	requireRows(t, s, "refused approvals", 2, `SELECT count(*) FROM history_record WHERE action='refusal' AND ((actor='principal-maker-checker-a' AND reason='forbidden') OR (actor='principal-checker-b' AND reason='not_found'))`)
}

func TestE10bRevocationImmediatelyInvalidatesRenewalAndKeepsPredecessorInvalid(t *testing.T) {
	t.Parallel()
	s, clk, path := refundMission(t)
	first := issueRefund(t, s, path, "")
	second := issueRefund(t, s, path, first)
	assertRefund(t, s, first, "revoked")
	assertRefund(t, s, second, "active")
	revokeMission(t, s, clk, path)
	assertRefund(t, s, second, "revoked")
	assertRefund(t, s, first, "revoked")
	// Two serials were issued and both are now invalid in storage. Renewal
	// revoked the first, and loss of accreditation revoked the second.
	requireRows(t, s, "stored credentials", 2, `SELECT count(*) FROM issued_credential WHERE kind='vat_refund'`)
	requireRows(t, s, "invalid credentials", 2, `SELECT count(*) FROM issued_credential WHERE kind='vat_refund' AND status='invalid' AND invalidated_at IS NOT NULL`)
	requireRows(t, s, "renewal link", 1, `SELECT count(*) FROM refund_certificate_request WHERE previous_serial=$1`, first)
	requireRows(t, s, "revocation history", 2, `SELECT count(*) FROM history_record WHERE action='credential_revoked' AND actor='principal-checker-a'`)
	requireRows(t, s, "accreditation revocation history", 1, `SELECT count(*) FROM history_record WHERE action='accreditation_status_approved' AND reason='Accreditation lost' AND previous_state='active' AND next_state='revoked'`)
	requireRows(t, s, "refund status indexes", 2, `SELECT count(DISTINCT status_index) FROM issued_credential WHERE kind='vat_refund'`)
}

func revokeMission(t *testing.T, s *testServer, clk *mutableClock, path string) {
	t.Helper()
	clk.Set(time.Date(2026, 5, 15, 9, 0, 0, 0, time.UTC))
	rec := s.request(t, tokenMakerCheckerA, http.MethodPost, path+statusRequestsPath, `{"revision":1,"state":"revoked","reason":"Accreditation lost","effective_date":"2026-05-15"}`, "")
	assertStatus(t, rec, http.StatusOK)
	var change accreditationChange
	if err := json.Unmarshal(rec.Body.Bytes(), &change); err != nil {
		t.Fatal(err)
	}
	assertStatus(t, s.request(t, tokenCheckerA, http.MethodPost, path+statusRequestsPath+"/"+change.Reference+"/approve", refundDecision, ""), http.StatusOK)
}

func TestE10bRefusesInvalidTermsAndConcurrentReplacement(t *testing.T) {
	t.Parallel()
	s, _, path := refundMission(t)
	for _, body := range []string{
		`{"revision":1,"period":"monthly","valid_from":"2026-04-01","valid_until":"2026-06-30","signatories":["Officer A"]}`,
		`{"revision":1,"valid_from":"2026-03-01","valid_until":"2026-08-01","signatories":["Officer A"]}`,
		`{"revision":1,"valid_from":"2026-04-01","valid_until":"2026-06-30","signatories":["Officer A"," officer a "]}`,
		refundDecision,
	} {
		assertStatus(t, s.request(t, tokenMakerCheckerA, http.MethodPost, path+refundPath, body, ""), http.StatusUnprocessableEntity)
	}
	pending := refundProposalPath(t, s, path, "")
	for body, status := range map[string]int{`{}`: http.StatusUnprocessableEntity, `{"revision":2}`: http.StatusConflict} {
		assertStatus(t, s.request(t, tokenCheckerA, http.MethodPost, pending, body, ""), status)
	}
	serial := issueRefund(t, s, path, "")
	assertStatus(t, s.request(t, tokenCheckerA, http.MethodPost, pending, refundDecision, ""), http.StatusConflict)
	assertStatus(t, s.request(t, tokenCheckerA, http.MethodPost, path+refundPath+"/unknown/approve", refundDecision, ""), http.StatusNotFound)
	assertStatus(t, s.request(t, tokenOwner, http.MethodGet, refundsAPI+serial, "", ""), http.StatusForbidden)
	assertStatus(t, s.request(t, tokenService, http.MethodGet, refundsAPI+"unknown", "", ""), http.StatusNotFound)
	assertRefund(t, s, serial, "active")
	// Refused proposals stored nothing. The pending request never became a
	// credential, and the one serial stays the only valid credential.
	requireRows(t, s, "stored requests", 2, `SELECT count(*) FROM refund_certificate_request`)
	requireRows(t, s, "approved requests", 1, `SELECT count(*) FROM refund_certificate_request WHERE credential IS NOT NULL`)
	requireRows(t, s, "unapproved pending request", 1, `SELECT count(*) FROM refund_certificate_request WHERE credential IS NULL AND approved_by IS NULL`)
	requireRows(t, s, "valid credentials", 1, `SELECT count(*) FROM issued_credential WHERE kind='vat_refund' AND status='valid' AND serial=$1`, serial)
	requireRows(t, s, "approval history", 1, `SELECT count(*) FROM history_record WHERE action='refund_certificate_approved'`)
}
