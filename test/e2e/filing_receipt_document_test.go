package e2e

import (
	"bytes"
	"image"
	"io"
	"net/http"
	"regexp"
	"strconv"
	"testing"

	"github.com/makiuchi-d/gozxing"
	"github.com/makiuchi-d/gozxing/qrcode"

	"github.com/mtjikuzu/civiclevy/internal/auth"
	"github.com/mtjikuzu/civiclevy/internal/filing"
)

var filingPDFImageHeader = regexp.MustCompile(
	`/Width (\d+) /Height (\d+) /ColorSpace /DeviceGray /BitsPerComponent 8 /Length (\d+)`)

func (a *app) filingAcceptCall(t *testing.T, step, path, token, accept string) httpResult {
	t.Helper()
	req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, a.baseURL+path, http.NoBody)
	if err != nil {
		t.Fatalf("%s: %v", step, err)
	}
	req.Header.Set("Accept", accept)
	if token != "" {
		req.Header.Set(auth.SyntheticPrincipalHeader, token)
	}
	resp, err := a.client.Do(req)
	if err != nil {
		t.Fatalf("%s: %v", step, err)
	}
	body, readErr := io.ReadAll(resp.Body)
	closeErr := resp.Body.Close()
	if readErr != nil || closeErr != nil {
		t.Fatalf("%s: read/close response: %v/%v", step, readErr, closeErr)
	}
	return httpResult{Status: resp.StatusCode, Header: resp.Header.Clone(), Body: body}
}

func filingPDFQR(t *testing.T, pdf []byte) string {
	t.Helper()
	marker := bytes.Index(pdf, []byte("/Subtype /Image"))
	if marker < 0 {
		t.Fatal("receipt PDF has no image XObject")
	}
	stream := bytes.Index(pdf[marker:], []byte("stream\n"))
	if stream < 0 {
		t.Fatal("receipt PDF image XObject has no stream")
	}
	match := filingPDFImageHeader.FindStringSubmatch(string(pdf[marker : marker+stream]))
	if match == nil {
		t.Fatalf("receipt PDF image header = %q", pdf[marker:marker+stream])
	}
	width, _ := strconv.Atoi(match[1])
	height, _ := strconv.Atoi(match[2])
	length, _ := strconv.Atoi(match[3])
	start := marker + stream + len("stream\n")
	if start+length > len(pdf) {
		t.Fatalf("receipt PDF image payload %d bytes overruns %d-byte file", length, len(pdf))
	}
	symbol := image.NewGray(image.Rect(0, 0, width, height))
	if len(symbol.Pix) != length {
		t.Fatalf("receipt PDF image %dx%d holds %d bytes, want %d", width, height, length, len(symbol.Pix))
	}
	copy(symbol.Pix, pdf[start:start+length])
	bitmap, err := gozxing.NewBinaryBitmapFromImage(symbol)
	if err != nil {
		t.Fatalf("read receipt PDF QR bitmap: %v", err)
	}
	result, err := qrcode.NewQRCodeReader().Decode(bitmap,
		map[gozxing.DecodeHintType]any{gozxing.DecodeHintType_PURE_BARCODE: true})
	if err != nil {
		t.Fatalf("decode receipt PDF QR: %v", err)
	}
	return result.GetText()
}

func filingAssertJ02ReceiptDocument(t *testing.T, a *app, path string,
	receipt filing.ReturnReceiptView, version filing.ReturnVersionView,
) {
	t.Helper()
	before := filingSnapshot(t, a)
	first := a.filingAcceptCall(t, "owner reads receipt PDF", path, testTokenApplicant1, "application/pdf")
	if first.Status != http.StatusOK ||
		first.Header.Get("Content-Type") != "application/pdf" ||
		first.Header.Get("Content-Disposition") != `attachment; filename="filing-receipt.pdf"` ||
		first.Header.Get("Cache-Control") != "no-store" ||
		first.Header.Get("Vary") != "Accept" {
		t.Fatalf("receipt PDF response = %d %v", first.Status, first.Header)
	}
	if !bytes.HasPrefix(first.Body, []byte("%PDF-1.7\n")) {
		t.Fatalf("receipt document is not a PDF: %q", first.Body[:min(len(first.Body), 16)])
	}
	link := "https://registry.example/api/v1/filing-receipts/" + receipt.Reference + "/verification"
	if got := filingPDFQR(t, first.Body); got != link {
		t.Fatalf("receipt PDF QR = %q, want %q", got, link)
	}
	for _, field := range []string{
		"Filing receipt", "Receipt reference: " + receipt.Reference,
		"Serial: " + receipt.Serial, "Digest: " + receipt.Digest,
		"Filed on: " + version.FiledOn,
	} {
		if !bytes.Contains(first.Body, []byte(field)) {
			t.Fatalf("receipt PDF missing %q", field)
		}
	}
	second := a.filingAcceptCall(t, "owner rereads receipt PDF", path, testTokenApplicant1, "application/pdf")
	if second.Status != http.StatusOK || !bytes.Equal(first.Body, second.Body) {
		t.Fatalf("second receipt PDF differs: status=%d equal=%v",
			second.Status, bytes.Equal(first.Body, second.Body))
	}
	if got := filingSnapshot(t, a); got != before {
		t.Fatalf("reading receipt PDFs changed state: before=%+v after=%+v", before, got)
	}
	other := a.filingAcceptCall(t, "other applicant reads receipt PDF", path, testTokenApplicant2, "application/pdf")
	journeyProblem(t, "other applicant reads receipt PDF", other, http.StatusNotFound)
	if got := filingSnapshot(t, a); got != before {
		t.Fatalf("refused receipt PDF changed state: before=%+v after=%+v", before, got)
	}
}
