package registration

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/mtjikuzu/civiclevy/internal/auth"
	"github.com/mtjikuzu/civiclevy/internal/credential"
	"github.com/mtjikuzu/civiclevy/internal/outbound"
	"github.com/mtjikuzu/civiclevy/internal/outbox"
)

func cachedCertificate(t *testing.T, s *testServer) credential.Bundle {
	t.Helper()
	download := func(token string) *httptest.ResponseRecorder {
		req := httptest.NewRequestWithContext(t.Context(), http.MethodGet, certificatePath, nil)
		req.Header.Set(auth.SyntheticPrincipalHeader, token)
		req.Header.Set("Accept", "application/json")
		rec := httptest.NewRecorder()
		s.handler.ServeHTTP(rec, req)
		return rec
	}
	assertStatus(t, download(tokenOther), http.StatusNotFound)
	rec := download(tokenOwner)
	assertStatus(t, rec, http.StatusOK)
	if rec.Header().Get("Cache-Control") != "no-store" || rec.Header().Get("Content-Type") != "application/json" {
		t.Fatal(rec.Header())
	}
	var bundle credential.Bundle
	if err := json.Unmarshal(rec.Body.Bytes(), &bundle); err != nil {
		t.Fatal(err)
	}
	return bundle
}

func TestE9eOfflineScanVerifiesProofAndShowsStatusTimestamp(t *testing.T) {
	t.Parallel()
	s, _ := e9dIssued(t)
	pdf := e9dDownload(t, s)
	bundle := cachedCertificate(t, s)
	link := scanCertificateQR(t, pdf)
	got, err := bundle.Verify(link, s.pack.Credential, "")
	if err != nil || !got.SignatureValid || got.LastKnown == nil || got.LastKnown.Revoked || !got.LastKnown.AsOf.Equal(s.clock.Now()) || got.Live != nil {
		t.Fatalf("offline: %+v %v", got, err)
	}
}

func TestE9eReconnectedScanReportsLiveRevocationWithValidProof(t *testing.T) {
	t.Parallel()
	s, _ := e9dIssued(t)
	link := scanCertificateQR(t, e9dDownload(t, s))
	bundle := cachedCertificate(t, s)
	amendment := e2gCompanyAmendment(t, s, e2gCompanyProfile("6201", "02-28", "2 Printed Road"))
	assertStatus(t, s.request(t, tokenCheckerA, http.MethodPost, approvePath(amendment), reviewApproveBody(t, 1), "e9e-amend"), http.StatusOK)
	deliverCredential(t, s, outbox.ActionCertificateReplacement, outbound.RequestKey(amendment, outbound.KindCertificateReplacement))
	signer, err := credential.NewSigner(s.pack)
	if err != nil {
		t.Fatal(err)
	}
	rec := httptest.NewRecorder()
	signer.StatusHandler(s.store, s.clock).ServeHTTP(rec, httptest.NewRequestWithContext(t.Context(), http.MethodGet, s.pack.Credential.StatusListURL, nil))
	assertStatus(t, rec, http.StatusOK)
	got, err := bundle.Verify(link, s.pack.Credential, rec.Body.String())
	if err != nil || !got.SignatureValid || got.LastKnown == nil || got.LastKnown.Revoked || got.Live == nil || !got.Live.Revoked {
		t.Fatalf("reconnected: %+v %v", got, err)
	}
}
