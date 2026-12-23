package e2e

import (
	"bytes"
	"image"
	"net/http"
	"net/url"
	"testing"
	"time"

	"github.com/makiuchi-d/gozxing"
	"github.com/makiuchi-d/gozxing/qrcode"

	"github.com/mtjikuzu/civiclevy/internal/countrypack"
)

const (
	j44RegistrationCompleted  = "io.civiclevy.registry.registration_completed"
	j44CertificateReplacement = "io.civiclevy.registry.certificate_replacement"
	j44MovedAddress           = "2 Moved Road"
)

func j44WaitFor(t *testing.T, what string, check func() (bool, error)) {
	t.Helper()
	for range 500 {
		ok, err := check()
		if err != nil {
			t.Fatalf("wait for %s: %v", what, err)
		}
		if ok {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for %s", what)
}

func j44EventID(t *testing.T, a *app, eventType, target string) string {
	t.Helper()
	var id string
	err := a.store.QueryRow(t.Context(),
		`SELECT event_id FROM domain_events_outbox
		 WHERE event_type = $1 AND data->>'target' = $2 ORDER BY id LIMIT 1`,
		eventType, target).Scan(&id)
	if err != nil {
		t.Fatalf("load %s event for %s: %v", eventType, target, err)
	}
	return id
}

func j44WaitCredentialDeliveries(t *testing.T, a *app, eventIDs ...string) {
	t.Helper()
	j44WaitFor(t, "credential deliveries acknowledged", func() (bool, error) {
		var count int64
		err := a.store.QueryRow(t.Context(),
			`SELECT count(*) FROM event_delivery
			 WHERE destination = 'credentials' AND state = 'acknowledged'
			   AND event_id = ANY($1)`, eventIDs).Scan(&count)
		return count == int64(len(eventIDs)), err
	})
}

func j44DownloadPDF(t *testing.T, a *app, step string) []byte {
	t.Helper()
	resp := journeyCall(t, a, step, http.MethodGet, "/api/v1/profile/certificate", testTokenApplicant1, "")
	journeyStatus(t, step, resp, http.StatusOK)
	requireJourneyTrue(t, step+" content type", resp.Header.Get("Content-Type") == "application/pdf")
	requireJourneyTrue(t, step+" cache policy", resp.Header.Get("Cache-Control") == "no-store")
	requireJourneyTrue(t, step+" PDF header", bytes.HasPrefix(resp.Body, []byte("%PDF-")))
	return resp.Body
}

func j44ScanCertificateQR(t *testing.T, pdf []byte) string {
	t.Helper()
	_, img, ok := bytes.Cut(pdf, []byte("/Subtype /Image"))
	_, pixels, stream := bytes.Cut(img, []byte("stream\n"))
	qr := image.NewGray(image.Rect(0, 0, 41, 41))
	if !ok || !stream || copy(qr.Pix, pixels) != len(qr.Pix) {
		t.Fatal("missing QR")
	}
	bitmap, err := gozxing.NewBinaryBitmapFromImage(qr)
	if err != nil {
		t.Fatalf("build QR bitmap: %v", err)
	}
	decoded, err := qrcode.NewQRCodeReader().Decode(bitmap, map[gozxing.DecodeHintType]any{
		gozxing.DecodeHintType_PURE_BARCODE: true,
	})
	if err != nil {
		t.Fatalf("decode QR: %v", err)
	}
	return decoded.GetText()
}

func j44VerifyLink(t *testing.T, a *app, link string) map[string]bool {
	t.Helper()
	parsed, err := url.Parse(link)
	if err != nil {
		t.Fatalf("parse verification link %q: %v", link, err)
	}
	resp := journeyCall(t, a, "verify scanned QR", http.MethodGet, parsed.Path, "", "")
	journeyStatus(t, "verify scanned QR", resp, http.StatusOK)
	var result map[string]bool
	journeyDecode(t, "verify scanned QR", resp, &result)
	return result
}

func j44MoveAddress(t *testing.T, a *app, fx approvedTaxpayer) string {
	t.Helper()
	profile := validIndividualProfile()
	profile["addresses"] = []any{map[string]any{
		"use": "physical", "first_line": j44MovedAddress, "locality": "Town",
		"region": "NORTH", "postal_code": "12345", "country": "HOME",
	}}
	body, err := draftBody("individual", "profile_amendment", profile)
	if err != nil {
		t.Fatalf("encode amendment draft: %v", err)
	}
	created := journeyCall(t, a, "create address amendment", http.MethodPost,
		"/api/v1/parties/drafts", testTokenApplicant1, body)
	journeyStatus(t, "create address amendment", created, http.StatusCreated)
	var draft draftResponse
	journeyDecode(t, "create address amendment", created, &draft)
	requireJourneyTrue(t, "amendment draft", draft.Purpose == "profile_amendment" &&
		draft.SubjectParty == fx.Party && draft.PriorPartyRevision == 1)

	submitted := journeyCall(t, a, "submit address amendment", http.MethodPost,
		"/api/v1/registrations/"+draft.Reference+"/submit", testTokenApplicant1,
		journeyBody(t, "submit address amendment", map[string]any{"revision": 1}))
	journeyStatus(t, "submit address amendment", submitted, http.StatusOK)
	var completed applicationResponse
	journeyDecode(t, "submit address amendment", submitted, &completed)
	requireJourneyTrue(t, "completed address amendment", completed.Reference == draft.Reference &&
		completed.State == "completed" && completed.Party == fx.Party &&
		completed.Taxpayer != nil && completed.Taxpayer.TIN == fx.TIN)
	return draft.Reference
}

func j44AssertReplacementCredentials(t *testing.T, a *app, taxpayer, oldSerial string) string {
	t.Helper()
	requireJourneyEqual(t, "registration credential rows", readJSONCount(t, a.store,
		`SELECT count(*) FROM issued_credential WHERE taxpayer = $1 AND kind = 'registration'`,
		taxpayer), int64(2))
	requireJourneyEqual(t, "valid registration credentials", readJSONCount(t, a.store,
		`SELECT count(*) FROM issued_credential
		 WHERE taxpayer = $1 AND kind = 'registration' AND status = 'valid'`, taxpayer), int64(1))
	requireJourneyEqual(t, "invalid registration credentials", readJSONCount(t, a.store,
		`SELECT count(*) FROM issued_credential
		 WHERE taxpayer = $1 AND kind = 'registration' AND status = 'invalid'
		   AND invalidated_at IS NOT NULL`, taxpayer), int64(1))
	requireJourneyEqual(t, "old credential invalidated", readJSONCount(t, a.store,
		`SELECT count(*) FROM issued_credential
		 WHERE taxpayer = $1 AND serial = $2 AND status = 'invalid'`, taxpayer, oldSerial), int64(1))
	newSerial := readJSONString(t, a.store,
		`SELECT serial FROM issued_credential
		 WHERE taxpayer = $1 AND kind = 'registration' AND status = 'valid'`, taxpayer)
	requireJourneyTrue(t, "replacement serial differs", newSerial != "" && newSerial != oldSerial)
	return newSerial
}

func j44AssertScannedQR(t *testing.T, a *app, pdf []byte, newSerial string) {
	t.Helper()
	pack, err := countrypack.Default(a.clock)
	if err != nil {
		t.Fatalf("load country pack: %v", err)
	}
	link := j44ScanCertificateQR(t, pdf)
	requireJourneyEqual(t, "QR verification link", link,
		pack.Credential.VerificationBaseURL()+newSerial)
	result := j44VerifyLink(t, a, link)
	requireJourneyTrue(t, "scanned QR signature valid and current", result["signature_valid"] &&
		result["current"] && !result["lapsed"])
}

// TestJ44CertificateReplacementJourneyThroughHTTP issues a registration
// certificate, changes the taxpayer's address through the production routes
// and dispatcher, and proves one valid replacement certificate, one invalidated
// earlier certificate, and a downloadable scanned QR that verifies as current.
func TestJ44CertificateReplacementJourneyThroughHTTP(t *testing.T) {
	t.Parallel()
	a := startAppWithEventDelivery(t, newTestDatabase(t, "cert-replacement").url, true)
	fx := registerAndApproveTaxpayer(t, a, registrationSetup{})
	taxpayer := fx.Application.Taxpayer.Reference
	initialEvent := j44EventID(t, a, j44RegistrationCompleted, fx.Reference)
	j44WaitCredentialDeliveries(t, a, initialEvent)

	oldSerial := readJSONString(t, a.store,
		`SELECT serial FROM issued_credential
		 WHERE taxpayer = $1 AND kind = 'registration' AND status = 'valid'`, taxpayer)
	oldPDF := j44DownloadPDF(t, a, "initial certificate download")
	oldLink := j44ScanCertificateQR(t, oldPDF)
	requireJourneyTrue(t, "initial QR verifies current", j44VerifyLink(t, a, oldLink)["current"])

	amendment := j44MoveAddress(t, a, fx)
	key := readJSONString(t, a.store,
		`SELECT request_key FROM outbound_request WHERE amendment = $1 AND kind = 'certificate_replacement'`,
		amendment)
	requireJourneyTrue(t, "certificate replacement request queued", key != "")
	amendmentEvent := j44EventID(t, a, j44RegistrationCompleted, amendment)
	replacementEvent := j44EventID(t, a, j44CertificateReplacement, key)
	j44WaitCredentialDeliveries(t, a, amendmentEvent, replacementEvent)

	newSerial := j44AssertReplacementCredentials(t, a, taxpayer, oldSerial)
	newPDF := j44DownloadPDF(t, a, "replacement certificate download")
	requireJourneyTrue(t, "replacement certificate prints new serial",
		bytes.Contains(newPDF, []byte("(Serial: "+newSerial+") Tj")))
	j44AssertScannedQR(t, a, newPDF, newSerial)
	requireJourneyTrue(t, "old QR no longer current",
		!j44VerifyLink(t, a, oldLink)["current"])
	requireJourneyEqual(t, "updated address", readJSONString(t, a.store,
		`SELECT COALESCE(profile->'addresses'->0->>'first_line', '')
		 FROM party_profile_version WHERE party = $1 ORDER BY revision DESC LIMIT 1`,
		fx.Party), j44MovedAddress)
	requireJourneyEqual(t, "pending credential deliveries", readJSONCount(t, a.store,
		`SELECT count(*) FROM event_delivery
		 WHERE destination = 'credentials' AND state <> 'acknowledged'`), int64(0))
}
