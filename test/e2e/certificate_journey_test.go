package e2e

import (
	"bytes"
	"encoding/json"
	"image"
	"io"
	"net/http"
	"regexp"
	"strings"
	"testing"

	"github.com/makiuchi-d/gozxing"
	"github.com/makiuchi-d/gozxing/qrcode"

	"github.com/mtjikuzu/civiclevy/internal/auth"
	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/credential"
	"github.com/mtjikuzu/civiclevy/internal/testpack"
)

const j44CertificatePath = "/api/v1/profile/certificate"

var j44LinkPattern = regexp.MustCompile(`\((https://[^)]+)\) Tj`)

type j44Verification struct {
	SignatureValid bool `json:"signature_valid"`
	Lapsed         bool `json:"lapsed"`
	Current        bool `json:"current"`
}

type j44State struct {
	applications     int64
	taxpayers        int64
	credentials      int64
	validCredentials int64
	reprints         int64
}

type j44Journey struct {
	t           *testing.T
	a           *app
	pack        *countrypack.Pack
	fx          approvedTaxpayer
	taxpayerRef string
	serial      string
	link        string
	bundle      credential.Bundle
}

func TestJ44CertificateJourney(t *testing.T) {
	t.Parallel()
	a := startAppWithEventDelivery(t, newTestDatabase(t, "j44").url)
	pack, err := testpack.Default(a.clock)
	if err != nil {
		t.Fatalf("load pack: %v", err)
	}
	j := &j44Journey{t: t, a: a, pack: pack}
	registered := j44State{
		applications: 1, taxpayers: 1, credentials: 1, validCredentials: 1,
	}
	downloaded := registered
	downloaded.reprints = 1
	reprinted := downloaded
	reprinted.reprints = 2

	steps := []struct {
		name string
		act  func()
		want j44State
	}{
		{"approving the organisation issues one signed registration certificate", j.register, registered},
		{"the owner downloads the accessible PDF and scans its QR link", j.downloadOriginal, downloaded},
		{"the cached certificate bundle verifies the scanned link offline", j.verifyOffline, downloaded},
		{"public verification of the scanned serial reports a current signature", j.verifyOnline, downloaded},
		{"another applicant cannot download the certificate", j.refuseOtherApplicant, downloaded},
		{"the owner reprints the same signed certificate without a new serial", j.reprint, reprinted},
	}
	for _, step := range steps {
		t.Logf("%s", step.name)
		step.act()
		if got := j.snapshot(); got != step.want {
			t.Fatalf("%s: state = %+v, want %+v", step.name, got, step.want)
		}
	}
}

func (j *j44Journey) snapshot() j44State {
	t, a := j.t, j.a
	return j44State{
		applications:     journeyCount(t, a, `SELECT count(*) FROM party_application`),
		taxpayers:        journeyCount(t, a, `SELECT count(*) FROM taxpayer`),
		credentials:      journeyCount(t, a, `SELECT count(*) FROM issued_credential`),
		validCredentials: journeyCount(t, a, `SELECT count(*) FROM issued_credential WHERE status = 'valid'`),
		reprints:         journeyCount(t, a, `SELECT count(*) FROM history_record WHERE action = 'certificate_reprinted'`),
	}
}

func (j *j44Journey) register() {
	t, a := j.t, j.a
	j.fx = registerAndApproveTaxpayer(t, a, registrationSetup{Kind: "organisation"})
	j.taxpayerRef = journeyScalar(t, a, `SELECT reference FROM taxpayer WHERE tin = $1`, j.fx.TIN)
	journeyWait(t, "registration credential", func() (bool, error) {
		return journeyCount(t, a,
			`SELECT count(*) FROM issued_credential WHERE taxpayer = $1 AND kind = 'registration' AND status = 'valid'`,
			j.taxpayerRef) == 1, nil
	})
	j.serial = journeyScalar(t, a,
		`SELECT serial FROM issued_credential WHERE taxpayer = $1 AND kind = 'registration' AND status = 'valid'`,
		j.taxpayerRef)
}

func (j *j44Journey) downloadCertificate(token string) (string, string) {
	t, a := j.t, j.a
	resp := journeyStepRequest(t, a, "download certificate", http.MethodGet, j44CertificatePath, token, nil)
	journeyStatus(t, "download certificate", resp, http.StatusOK)
	if resp.Header.Get("Content-Type") != "application/pdf" || resp.Header.Get("Cache-Control") != "no-store" ||
		!strings.HasPrefix(resp.Header.Get("Content-Disposition"), "attachment") ||
		!strings.Contains(resp.Header.Get("Content-Disposition"), "registration-certificate.pdf") {
		t.Fatalf("certificate download headers = %v", resp.Header)
	}
	if !bytes.HasPrefix(resp.Body, []byte("%PDF-")) || !bytes.Contains(resp.Body, []byte("/StructTreeRoot")) ||
		!bytes.Contains(resp.Body, []byte("/Alt ")) {
		t.Fatalf("certificate body is not an accessible PDF")
	}
	match := j44LinkPattern.FindSubmatch(resp.Body)
	if match == nil {
		t.Fatalf("certificate PDF missing selectable verification link")
	}
	link := string(match[1])
	serial := strings.TrimPrefix(link, j.pack.Credential.VerificationBaseURL())
	if serial == link || serial == "" || !bytes.Contains(resp.Body, []byte("(Serial: "+serial+") Tj")) {
		t.Fatalf("certificate link %q does not match its printed serial", link)
	}
	if scanned := j44ScanQR(t, resp.Body); scanned != link {
		t.Fatalf("certificate QR %q does not match printed link %q", scanned, link)
	}
	return serial, link
}

func (j *j44Journey) downloadOriginal() {
	t, a := j.t, j.a
	serial, link := j.downloadCertificate(testTokenApplicant1)
	if serial != j.serial || serial != j.currentSerial(a) {
		t.Fatalf("downloaded serial = %q, want %q", serial, j.serial)
	}
	if got := j44ReprintHistory(t, a, serial); got != 1 {
		t.Fatalf("original download history = %d, want 1", got)
	}
	j.link = link
}

func (j *j44Journey) currentSerial(a *app) string {
	return journeyScalar(j.t, a,
		`SELECT serial FROM issued_credential WHERE taxpayer = $1 AND kind = 'registration' AND status = 'valid'`,
		j.taxpayerRef)
}

func j44ReprintHistory(t *testing.T, a *app, serial string) int64 {
	t.Helper()
	return journeyCount(t, a,
		`SELECT count(*) FROM history_record
		 WHERE action = 'certificate_reprinted' AND actor = 'principal-applicant-1' AND target = $1`, serial)
}

func (j *j44Journey) bundleDownload(token string) credential.Bundle {
	t, a := j.t, j.a
	req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, a.baseURL+j44CertificatePath, nil)
	if err != nil {
		t.Fatalf("build bundle request: %v", err)
	}
	req.Header.Set(auth.SyntheticPrincipalHeader, token)
	req.Header.Set("Accept", "application/json")
	resp, err := a.client.Do(req)
	if err != nil {
		t.Fatalf("download bundle: %v", err)
	}
	defer func() { _ = resp.Body.Close() }()
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatalf("read bundle: %v", err)
	}
	if resp.StatusCode != http.StatusOK || resp.Header.Get("Content-Type") != "application/json" ||
		resp.Header.Get("Cache-Control") != "no-store" ||
		!strings.Contains(resp.Header.Get("Content-Disposition"), "registration-bundle.json") {
		t.Fatalf("bundle response status=%d headers=%v body=%s", resp.StatusCode, resp.Header, body)
	}
	var bundle credential.Bundle
	if err := json.Unmarshal(body, &bundle); err != nil {
		t.Fatalf("decode bundle: %v", err)
	}
	return bundle
}

func (j *j44Journey) verifyOffline() {
	t := j.t
	j.bundle = j.bundleDownload(testTokenApplicant1)
	got, err := j.bundle.Verify(j.link, j.pack.Credential, "")
	if err != nil || !got.SignatureValid || got.LastKnown == nil || got.LastKnown.Revoked ||
		!got.LastKnown.AsOf.Equal(testInstant) || got.Live != nil {
		t.Fatalf("offline verification = %+v err=%v, want valid unrevoked snapshot at %s", got, err, testInstant)
	}
}

func (j *j44Journey) verifyOnline() {
	t := j.t
	check := j.verifySerial(j.serial)
	if !check.SignatureValid || !check.Current || check.Lapsed {
		t.Fatalf("public verification of %s = %+v, want current valid", j.serial, check)
	}
}

func (j *j44Journey) verifySerial(serial string) j44Verification {
	t, a := j.t, j.a
	resp := journeyStepRequest(t, a, "public credential verification", http.MethodGet, "/v/"+serial, "", nil)
	return journeyDecodeResponse[j44Verification](t, "public credential verification", resp, http.StatusOK)
}

func (j *j44Journey) refuseOtherApplicant() {
	t, a := j.t, j.a
	resp := journeyStepRequest(t, a, "another applicant downloads certificate", http.MethodGet, j44CertificatePath, testTokenApplicant2, nil)
	journeyProblemResponse(t, "another applicant downloads certificate", resp, http.StatusNotFound)
}

func (j *j44Journey) reprint() {
	t, a := j.t, j.a
	serial, link := j.downloadCertificate(testTokenApplicant1)
	if serial != j.serial || link != j.link {
		t.Fatalf("reprint serial=%q link=%q, want unchanged %q", serial, link, j.serial)
	}
	if got := j44ReprintHistory(t, a, serial); got != 2 {
		t.Fatalf("reprint history = %d, want 2", got)
	}
	if got := j.currentSerial(a); got != j.serial {
		t.Fatalf("current serial after reprint = %q, want %q", got, j.serial)
	}
}

func j44ScanQR(t *testing.T, pdf []byte) string {
	t.Helper()
	_, img, ok := bytes.Cut(pdf, []byte("/Subtype /Image"))
	_, pixels, stream := bytes.Cut(img, []byte("stream\n"))
	qr := image.NewGray(image.Rect(0, 0, 41, 41))
	if !ok || !stream || copy(qr.Pix, pixels) != len(qr.Pix) {
		t.Fatal("missing QR image in certificate")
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
