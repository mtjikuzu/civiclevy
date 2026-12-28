package credential

import (
	"context"
	"crypto/sha256"
	"fmt"
	"image"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/makiuchi-d/gozxing"
	"github.com/makiuchi-d/gozxing/qrcode"

	"github.com/mtjikuzu/civiclevy/internal/auth"
	"github.com/mtjikuzu/civiclevy/internal/clock"
	"github.com/mtjikuzu/civiclevy/internal/server"
	"github.com/mtjikuzu/civiclevy/internal/store/storetest"
)

func TestE9cVerificationQRMatchesVectorAndDecodes(t *testing.T) {
	t.Parallel()
	signer, _ := e9aSigner(t)
	const link = "https://registry.example/v/CLREG-0123456789ABCDEF"
	got, symbol, err := signer.VerificationQR("CLREG-0123456789ABCDEF")
	if err != nil || got != link || symbol.Bounds() != image.Rect(0, 0, 41, 41) {
		t.Fatalf("verification symbol for %q: %v", got, err)
	}
	// qrencode -v 4 -l M -8 -t ASCII -m 4 "$link", one byte per module, black = 1.
	var modules [41 * 41]byte
	for i := range modules {
		r, _, _, _ := symbol.At(i%41, i/41).RGBA()
		if r == 0 {
			modules[i] = 1
		}
	}
	if digest := fmt.Sprintf("%x", sha256.Sum256(modules[:])); digest != "cbb3820b4f4dcb99ba159c9ac368d5b6907bffe0db299c4334ae5c4b7ea09a05" {
		t.Fatalf("QR vector digest %s", digest)
	}
	bitmap, err := gozxing.NewBinaryBitmapFromImage(symbol)
	if err != nil {
		t.Fatal(err)
	}
	decoded, err := qrcode.NewQRCodeReader().Decode(bitmap, map[gozxing.DecodeHintType]any{gozxing.DecodeHintType_PURE_BARCODE: true})
	if err != nil || decoded.GetText() != link {
		t.Fatalf("decoded %v: %v", decoded, err)
	}
	if _, _, err := signer.VerificationQR("profile?tin=123"); err == nil {
		t.Fatal("accepted non-serial")
	}
}

func TestE9cTwoSignaturesVerifyOnlyOneIsCurrent(t *testing.T) {
	t.Parallel()
	st := storetest.NewRegistry(t)
	signer, _ := e9aSigner(t)
	const taxpayer = "taxpayer-link"
	seedTaxpayer(t, st, taxpayer)
	issue := func(key string) string {
		record, err := IssueSigned(t.Context(), st, e9aSignedIssueRequest(t, signer, key, taxpayer), testNow)
		if err != nil {
			t.Fatal(err)
		}
		link, _, err := signer.VerificationQR(record.Serial)
		if err != nil {
			t.Fatal(err)
		}
		return link
	}
	old := issue("first")
	if err := st.WithTx(t.Context(), func(ctx context.Context, tx pgx.Tx) error {
		_, err := InvalidateForTaxpayerTx(ctx, tx, taxpayer, "2026-06-18", testNow)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	current := issue("second")
	srv := server.New(clock.NewFixedClock(testNow), nil, nil, auth.NewSyntheticResolver(nil), server.WithVerification(signer.VerificationHandler(st, clock.NewFixedClock(testNow))))
	check := func(link string, valid, current bool) {
		t.Helper()
		w := httptest.NewRecorder()
		srv.ServeHTTP(w, httptest.NewRequestWithContext(t.Context(), http.MethodGet, link, nil))
		want := fmt.Sprintf("{\"signature_valid\":%t,\"current\":%t}\n", valid, current)
		if w.Code != http.StatusOK || w.Header().Get("Cache-Control") != "no-store" || w.Body.String() != want {
			t.Fatalf("verification got %d %s, want %s", w.Code, w.Body, want)
		}
	}
	check(old, true, false)
	check(current, true, true)
	// Stored state behind the two answers: two distinct serials, the first
	// invalid with its dated invalidation and the second valid.
	count := func(query string) int64 {
		t.Helper()
		var n int64
		if err := st.QueryRow(t.Context(), query, taxpayer).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	for query, want := range map[string]int64{
		`SELECT count(DISTINCT serial) FROM issued_credential WHERE taxpayer=$1`:                                                     2,
		`SELECT count(*) FROM issued_credential WHERE taxpayer=$1 AND status='invalid' AND invalidation_effective_date='2026-06-18'`: 1,
		`SELECT count(*) FROM issued_credential WHERE taxpayer=$1 AND status='valid' AND invalidated_at IS NULL`:                     1,
	} {
		if got := count(query); got != want {
			t.Errorf("%s = %d, want %d", query, got, want)
		}
	}
	if _, err := st.Exec(t.Context(), "UPDATE issued_credential SET credential = 'broken' WHERE status = 'valid'"); err != nil {
		t.Fatal(err)
	}
	check(current, false, true)
}

func TestE9cVerificationProblems(t *testing.T) {
	t.Parallel()
	st := storetest.NewRegistry(t)
	signer, _ := e9aSigner(t)
	srv := server.New(clock.NewFixedClock(testNow), nil, nil, auth.NewSyntheticResolver(nil), server.WithVerification(signer.VerificationHandler(st, clock.NewFixedClock(testNow))))
	for _, tc := range []struct {
		method, path string
		status       int
	}{
		{http.MethodPost, "/v/unknown", 405},
		{http.MethodGet, "/v/CLREG-0000000000000000", 404},
		{http.MethodGet, "/v/unknown/detail", 401},
	} {
		w := httptest.NewRecorder()
		srv.ServeHTTP(w, httptest.NewRequestWithContext(t.Context(), tc.method, tc.path, nil))
		if w.Code != tc.status || w.Header().Get("Content-Type") != "application/problem+json" {
			t.Errorf("%s: %d %s", tc.path, w.Code, w.Body)
		}
	}
	w := httptest.NewRecorder()
	srv.ServeHTTP(w, httptest.NewRequestWithContext(canceledContext(t), http.MethodGet, "/v/CLREG-0000000000000000", nil))
	if w.Code != 503 {
		t.Errorf("unavailable: %d", w.Code)
	}
}
