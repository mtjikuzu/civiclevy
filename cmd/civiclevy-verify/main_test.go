package main

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/mtjikuzu/civiclevy/internal/clock"
	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/credential"
	"github.com/mtjikuzu/civiclevy/internal/store/storetest"
)

func TestVerifierOfflineAndOnReconnect(t *testing.T) {
	t.Parallel()
	st := storetest.New(t)
	now := time.Date(2026, 6, 18, 12, 0, 0, 0, time.UTC)
	c := clock.NewFixedClock(now)
	pack, err := countrypack.Default(c)
	if err != nil {
		t.Fatal(err)
	}
	mux := http.NewServeMux()
	srv := httptest.NewTLSServer(mux)
	defer srv.Close()
	pack.Credential.StatusListURL = srv.URL + "/credentials/status"
	pin := pack.Credential
	signer, err := credential.NewSigner(pack)
	if err != nil {
		t.Fatal(err)
	}
	mux.Handle("/credentials/status", signer.StatusHandler(st, c))
	index := int64(0)
	signed, err := signer.Sign(credential.IssueInput{Kind: credential.KindRegistration, IssuanceKey: "offline", Taxpayer: "synthetic", TIN: "synthetic-tin", RegistrationReference: "synthetic-ref", EffectiveDate: "2026-06-18", IssuedAt: now, StatusIndex: &index})
	if err != nil {
		t.Fatal(err)
	}
	list, err := signer.StatusList(t.Context(), st, now)
	if err != nil {
		t.Fatal(err)
	}
	link := pin.VerificationBaseURL() + signed.Serial
	data, err := json.Marshal(credential.Bundle{Credentials: map[string]string{link: signed.Compact}, StatusList: list})
	if err != nil {
		t.Fatal(err)
	}
	args := []string{"-key", pin.PublicKey, "-issuer", pin.Issuer, "-status-url", pin.StatusListURL, link}
	check := func(client *http.Client, live, fail bool) {
		t.Helper()
		var out bytes.Buffer
		err := run(t.Context(), args, bytes.NewReader(data), &out, client)
		var got credential.ScanResult
		if (err != nil) != fail || json.Unmarshal(out.Bytes(), &got) != nil || !got.SignatureValid || got.LastKnown == nil || (got.Live != nil) != live || bytes.Contains(out.Bytes(), []byte("synthetic")) {
			t.Fatalf("result %s: %v", out.String(), err)
		}
	}
	check(nil, false, false)
	args = append([]string{"-live"}, args...)
	check(srv.Client(), true, false)
	st.Close()
	check(srv.Client(), false, true)
}

func TestVerifierRejectsMissingPinsAndInvalidInput(t *testing.T) {
	t.Parallel()
	for _, args := range [][]string{nil, {"-unknown"}, {"-issuer", "test", "-key", "key", "-status-url", "https://example.org/credentials/status", "link"}} {
		if err := run(t.Context(), args, strings.NewReader("bad"), &bytes.Buffer{}, nil); err == nil {
			t.Fatal("accepted invalid input")
		}
	}
}
