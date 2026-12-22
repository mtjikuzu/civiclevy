package registration

import (
	"bytes"
	"encoding/json"
	"net/http"
	"slices"
	"testing"

	"github.com/mtjikuzu/civiclevy/internal/credential"
)

const refundPDFPath = "/api/v1/profile/refund-certificates/"

func TestE10gQuarterlyMissionPDFMatchesSignedAprilThroughJuneClaims(t *testing.T) {
	t.Parallel()
	s, _, path := refundMission(t)
	_, link := checkRefundPeriod(t, s, path, "", "quarterly", "50000.00")
	e9dCheckLink(t, s, link, true)
}

func TestE10gAnnualRenewalRevokedOnMay15ForRefundsAndScanners(t *testing.T) {
	t.Parallel()
	s, clk, path := refundMission(t)
	first := issueRefund(t, s, path, "")
	serial, link := checkRefundPeriod(t, s, path, first, "annual", "200000.00")
	assertRefund(t, s, serial, "active")
	e9dCheckLink(t, s, link, true)
	revokeMission(t, s, clk, path)
	assertRefund(t, s, serial, "revoked")
	e9dCheckLink(t, s, link, false)
	assertStatus(t, s.request(t, tokenOwner, http.MethodGet, refundPDFPath+serial, "", ""), http.StatusNotFound)
}

func checkRefundPeriod(t *testing.T, s *testServer, path, previous, period, ceiling string) (string, string) {
	t.Helper()
	names := []string{"Officer A", "Officer B"}
	body := mustJSON(t, map[string]any{"revision": 1, "valid_from": "2026-04-01", "valid_until": "2026-06-30", "signatories": names, "previous_serial": previous, "period": period})
	rec := s.request(t, tokenMakerCheckerA, http.MethodPost, path+refundPath, body, "")
	assertStatus(t, rec, http.StatusOK)
	var result struct{ Reference, Serial, Credential string }
	if err := json.Unmarshal(rec.Body.Bytes(), &result); err != nil {
		t.Fatal(err)
	}
	rec = s.request(t, tokenCheckerA, http.MethodPost, path+refundPath+"/"+result.Reference+"/approve", refundDecision, "")
	assertStatus(t, rec, http.StatusOK)
	if err := json.Unmarshal(rec.Body.Bytes(), &result); err != nil {
		t.Fatal(err)
	}
	signer, err := credential.NewSigner(s.pack)
	if err != nil {
		t.Fatal(err)
	}
	doc, err := credential.VerifyCredential(result.Credential, signer.PublicKey())
	if err != nil || doc.ValidFrom != "2026-04-01T00:00:00Z" || doc.ValidUntil != "2026-06-30T23:59:59Z" {
		t.Fatalf("dates %+v %v", doc, err)
	}
	terms := doc.CredentialSubject.Refund
	if terms == nil || terms.Period != period || terms.Ceiling != ceiling || !slices.Equal(terms.Signatories, names) {
		t.Fatalf("claims %+v", terms)
	}
	return result.Serial, refundPDFLink(t, s, result.Serial, period, ceiling)
}

func refundPDFLink(t *testing.T, s *testServer, serial, period, ceiling string) string {
	t.Helper()
	path := refundPDFPath + serial
	assertStatus(t, s.request(t, tokenOther, http.MethodGet, path, "", ""), http.StatusNotFound)
	rec := s.request(t, tokenOwner, http.MethodGet, path, "", "")
	assertStatus(t, rec, http.StatusOK)
	if rec.Header().Get("Cache-Control") != "no-store" || rec.Header().Get("Content-Type") != "application/pdf" {
		t.Fatal(rec.Header())
	}
	pdf := rec.Body.Bytes()
	for _, field := range []string{"/StructTreeRoot", "/Alt ", "VAT refund certificate", "2026-04-01", "2026-06-30", "Ceiling period: " + period, "Refund ceiling: " + ceiling, serial} {
		if !bytes.Contains(pdf, []byte(field)) {
			t.Fatalf("missing %q", field)
		}
	}
	link := scanCertificateQR(t, pdf)
	if link != e9dTextLink(t, pdf) || link != s.pack.Credential.VerificationBaseURL()+serial {
		t.Fatal(link)
	}
	return link
}
