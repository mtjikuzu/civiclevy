package registration

import (
	"bytes"
	"fmt"
	"image"
	"net/http"
	"net/http/httptest"
	"regexp"
	"testing"

	"github.com/makiuchi-d/gozxing"
	"github.com/makiuchi-d/gozxing/qrcode"

	"github.com/mtjikuzu/civiclevy/internal/credential"
	"github.com/mtjikuzu/civiclevy/internal/outbound"
	"github.com/mtjikuzu/civiclevy/internal/outbox"
	"github.com/mtjikuzu/civiclevy/internal/server"
)

const certificatePath = "/api/v1/profile/certificate"

func e9dIssued(t *testing.T) (*testServer, Application) {
	t.Helper()
	s := newTestServer(t)
	app := e2gApproveCompany(t, s, e2gCompanyProfile("6201", "02-28", "1 Main St"))
	deliverCredential(t, s, ActionCompleted, app.Reference)
	return s, app
}

func e9dDownload(t *testing.T, s *testServer) []byte {
	t.Helper()
	rec := s.request(t, tokenOwner, http.MethodGet, certificatePath, "", "")
	assertStatus(t, rec, http.StatusOK)
	if rec.Header().Get("Content-Type") != "application/pdf" || rec.Header().Get("Cache-Control") != "no-store" || !bytes.HasPrefix(rec.Body.Bytes(), []byte("%PDF-")) || !bytes.HasPrefix([]byte(rec.Header().Get("Content-Disposition")), []byte("attachment")) {
		t.Fatalf("invalid download: %v", rec.Header())
	}
	return rec.Body.Bytes()
}

func e9dTextLink(t *testing.T, pdf []byte) string {
	t.Helper()
	match := regexp.MustCompile(`\((https://[^)]+)\) Tj`).FindSubmatch(pdf)
	if match == nil {
		t.Fatal("missing selectable verification URL")
	}
	return string(match[1])
}

func e9dCheckLink(t *testing.T, s *testServer, link string, current bool) {
	t.Helper()
	signer, err := credential.NewSigner(s.pack)
	if err != nil {
		t.Fatal(err)
	}
	srv := server.New(s.clock, nil, nil, testResolver(), server.WithVerification(signer.VerificationHandler(s.store, s.clock)))
	rec := httptest.NewRecorder()
	srv.ServeHTTP(rec, httptest.NewRequestWithContext(t.Context(), http.MethodGet, link, nil))
	assertStatus(t, rec, http.StatusOK)
	if rec.Body.String() != fmt.Sprintf("{\"signature_valid\":true,\"current\":%t}\n", current) {
		t.Fatal(rec.Body.String())
	}
}

func TestE9dReadableSerialAndScannedQRIdentifySameCredential(t *testing.T) {
	t.Parallel()
	s, app := e9dIssued(t)
	records, err := credential.ListSignedByTaxpayer(t.Context(), s.store, app.TaxpayerRef)
	if err != nil || len(records) != 1 {
		t.Fatalf("issued %d: %v", len(records), err)
	}
	serial := records[0].Serial
	pdf := e9dDownload(t, s)
	link := e9dTextLink(t, pdf)
	if link != s.pack.Credential.VerificationBaseURL()+serial || !bytes.Contains(pdf, []byte("(Serial: "+serial+") Tj")) {
		t.Fatal("serial mismatch")
	}
	if !bytes.Contains(pdf, []byte("/StructTreeRoot")) || !bytes.Contains(pdf, []byte("/Alt ")) || !bytes.Contains(pdf, []byte("/URI ("+link+")")) {
		t.Fatal("missing document structure or link")
	}
	if scanned := scanCertificateQR(t, pdf); scanned != link {
		t.Fatalf("QR %q does not match %q", scanned, link)
	}
	e9dCheckLink(t, s, link, true)
	// The one download was recorded against the owner and the stored credential
	// is the same single valid serial.
	requireRows(t, s, "stored valid credentials with that serial", 1, `SELECT count(*) FROM issued_credential WHERE taxpayer=$1 AND serial=$2 AND status='valid'`, app.TaxpayerRef, serial)
	requireRows(t, s, "issued credentials", 1, `SELECT count(*) FROM issued_credential WHERE taxpayer=$1`, app.TaxpayerRef)
	requireRows(t, s, "reprint history", 1, `SELECT count(*) FROM history_record WHERE target=$1 AND actor=$2 AND action='certificate_reprinted'`, serial, app.Owner)
}

func scanCertificateQR(t *testing.T, pdf []byte) string {
	t.Helper()
	// Decode the actual grayscale image stream from the downloaded document.
	_, img, ok := bytes.Cut(pdf, []byte("/Subtype /Image"))
	_, pixels, stream := bytes.Cut(img, []byte("stream\n"))
	qr := image.NewGray(image.Rect(0, 0, 41, 41))
	if !ok || !stream || copy(qr.Pix, pixels) != len(qr.Pix) {
		t.Fatal("missing QR")
	}
	bitmap, err := gozxing.NewBinaryBitmapFromImage(qr)
	if err != nil {
		t.Fatal(err)
	}
	decoded, err := qrcode.NewQRCodeReader().Decode(bitmap, map[gozxing.DecodeHintType]any{gozxing.DecodeHintType_PURE_BARCODE: true})
	if err != nil {
		t.Fatal(err)
	}
	return decoded.GetText()
}

func TestE9dEarlierPDFLinkRevokedAfterReplacement(t *testing.T) {
	t.Parallel()
	s, app := e9dIssued(t)
	old := e9dTextLink(t, e9dDownload(t, s))
	amendment := e2gCompanyAmendment(t, s, e2gCompanyProfile("6201", "02-28", "2 Printed Road"))
	assertStatus(t, s.request(t, tokenCheckerA, http.MethodPost, approvePath(amendment), reviewApproveBody(t, 1), "e9d-amend"), http.StatusOK)
	deliverCredential(t, s, outbox.ActionCertificateReplacement, outbound.RequestKey(amendment, outbound.KindCertificateReplacement))
	e9dCheckLink(t, s, old, false)
	e9dCheckLink(t, s, e9dTextLink(t, e9dDownload(t, s)), true)
	// Storage agrees with the two link checks: the earlier serial is invalid and
	// exactly one replacement serial is valid, and each download was recorded.
	requireRows(t, s, "stored credentials", 2, `SELECT count(*) FROM issued_credential WHERE taxpayer=$1 AND kind='registration'`, app.TaxpayerRef)
	requireRows(t, s, "invalid earlier credentials", 1, `SELECT count(*) FROM issued_credential WHERE taxpayer=$1 AND status='invalid' AND invalidated_at IS NOT NULL`, app.TaxpayerRef)
	requireRows(t, s, "valid replacement credentials", 1, `SELECT count(*) FROM issued_credential WHERE taxpayer=$1 AND status='valid'`, app.TaxpayerRef)
	requireRows(t, s, "distinct serials", 2, `SELECT count(DISTINCT serial) FROM issued_credential WHERE taxpayer=$1`, app.TaxpayerRef)
	requireRows(t, s, "reprint history rows", 2, `SELECT count(*) FROM history_record WHERE action='certificate_reprinted' AND actor=$1`, app.Owner)
}

func TestE9dThreeOwnerReprintsKeepSerialAndRecordRequester(t *testing.T) {
	t.Parallel()
	s, app := e9dIssued(t)
	assertStatus(t, s.request(t, tokenOther, http.MethodGet, certificatePath, "", ""), http.StatusNotFound)
	first := e9dDownload(t, s)
	for range 2 {
		if !bytes.Equal(first, e9dDownload(t, s)) {
			t.Fatal("reprint changed")
		}
	}
	records, err := credential.ListSignedByTaxpayer(t.Context(), s.store, app.TaxpayerRef)
	if err != nil || len(records) != 1 {
		t.Fatalf("issued %d: %v", len(records), err)
	}
	if got := scalarInt(t, s.store, `SELECT count(*) FROM history_record WHERE target=$1 AND actor=$2 AND action='certificate_reprinted'`, records[0].Serial, app.Owner); got != 3 {
		t.Fatalf("reprints %d", got)
	}
	// No new serial was minted and the refused reader left no reprint row.
	requireRows(t, s, "issued credentials", 1, `SELECT count(*) FROM issued_credential WHERE taxpayer=$1`, app.TaxpayerRef)
	requireRows(t, s, "reprint rows in all", 3, `SELECT count(*) FROM history_record WHERE action='certificate_reprinted'`)
	requireRows(t, s, "reprint rows by the other principal", 0, `SELECT count(*) FROM history_record WHERE action='certificate_reprinted' AND actor='principal-other'`)
}

func TestE9dNoDownloadOrIssuanceAfterDeregistration(t *testing.T) {
	t.Parallel()
	fx := newE4cFixture(t, "000000984", "Rina", "Red")
	s := fx.s
	deliverCredential(t, s, ActionCompleted, fx.app.Reference)
	e9dDownload(t, s)
	req := e4cProposeDeregistration(t, fx, "CESS-E9D")
	_, err := s.svc.ApproveTaxpayerStatus(t.Context(), e4bChecker, "req-e9d", fx.app.Taxpayer.TIN, req.Reference, TypeStatusDecisionRequest{Revision: stringInt(1), Reason: stringPtr("independent closure")})
	if err != nil {
		t.Fatal(err)
	}
	assertStatus(t, s.request(t, tokenOwner, http.MethodGet, certificatePath, "", ""), http.StatusNotFound)
	assertStatusBits(t, s, fx.app.TaxpayerRef, true)
	// The refused download minted no serial and added no reprint row. The one
	// earlier reprint stays, and no credential is valid any more.
	requireRows(t, s, "valid credentials", 0, `SELECT count(*) FROM issued_credential WHERE taxpayer=$1 AND status='valid'`, fx.app.TaxpayerRef)
	requireRows(t, s, "reprint history rows", 1, `SELECT count(*) FROM history_record WHERE action='certificate_reprinted'`)
	requireRows(t, s, "stored credentials per serial", 0, `SELECT count(*) - count(DISTINCT serial) FROM issued_credential WHERE taxpayer=$1`, fx.app.TaxpayerRef)
}
