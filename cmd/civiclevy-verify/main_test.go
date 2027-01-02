package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/mtjikuzu/civiclevy/internal/clock"
	"github.com/mtjikuzu/civiclevy/internal/credential"
	"github.com/mtjikuzu/civiclevy/internal/store"
	"github.com/mtjikuzu/civiclevy/internal/store/storetest"
	"github.com/mtjikuzu/civiclevy/internal/testpack"
)

// verifierFixture is a signed credential, its private bundle and the HTTPS
// issuer whose status list the verifier fetches with -live.
type verifierFixture struct {
	args   []string
	bundle []byte
	server *httptest.Server
	serve  func(http.Handler)
	store  *store.Store
}

// newVerifierFixture issues a credential pinned to the fixture issuer's status
// URL, or to statusURL when one is given.
func newVerifierFixture(t *testing.T, statusURL string) verifierFixture {
	t.Helper()
	st := storetest.New(t)
	now := time.Date(2026, 6, 18, 12, 0, 0, 0, time.UTC)
	c := clock.NewFixedClock(now)
	pack, err := testpack.Default(c)
	if err != nil {
		t.Fatal(err)
	}
	var current atomic.Pointer[http.Handler]
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		(*current.Load()).ServeHTTP(w, r)
	}))
	t.Cleanup(srv.Close)
	pack.Credential.StatusListURL = srv.URL + "/credentials/status"
	if statusURL != "" {
		pack.Credential.StatusListURL = statusURL
	}
	pin := pack.Credential
	signer, err := credential.NewSigner(pack)
	if err != nil {
		t.Fatal(err)
	}
	serve := func(h http.Handler) { current.Store(&h) }
	serve(signer.StatusHandler(st, c))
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
	return verifierFixture{
		args:   []string{"-key", pin.PublicKey, "-issuer", pin.Issuer, "-status-url", pin.StatusListURL, link},
		bundle: data, server: srv, serve: serve, store: st,
	}
}

func TestVerifierOfflineAndOnReconnect(t *testing.T) {
	t.Parallel()
	f := newVerifierFixture(t, "")
	check := func(args []string, client *http.Client, live, fail bool) {
		t.Helper()
		var out bytes.Buffer
		err := run(t.Context(), args, bytes.NewReader(f.bundle), &out, client)
		var got credential.ScanResult
		if (err != nil) != fail || json.Unmarshal(out.Bytes(), &got) != nil || !got.SignatureValid || got.LastKnown == nil || (got.Live != nil) != live || bytes.Contains(out.Bytes(), []byte("synthetic")) {
			t.Fatalf("result %s: %v", out.String(), err)
		}
	}
	check(f.args, nil, false, false)
	liveArgs := append([]string{"-live"}, f.args...)
	check(liveArgs, f.server.Client(), true, false)
	f.store.Close()
	check(liveArgs, f.server.Client(), false, true)
}

// A failed refresh still answers from the bundle's last known list and
// exits with an error, so a scanner can show both.
func TestVerifierKeepsTheLastKnownAnswerWhenTheIssuerCannotBeReached(t *testing.T) {
	t.Parallel()
	f := newVerifierFixture(t, "")
	noRedirects := *f.server.Client()
	noRedirects.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	for name, tc := range map[string]struct {
		handler http.HandlerFunc
		client  *http.Client
		want    string
	}{
		"server error": {handler: func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusInternalServerError) }, want: "issuer status unavailable"},
		"redirect":     {handler: func(w http.ResponseWriter, r *http.Request) { http.Redirect(w, r, "/elsewhere", http.StatusFound) }, want: "issuer status unavailable"},
		"empty list":   {handler: func(http.ResponseWriter, *http.Request) {}, want: "missing issuer status list"},
		"transport":    {client: &http.Client{Transport: failingTransport{}}, want: "network down"},
	} {
		f.serve(tc.handler)
		client := &noRedirects
		if tc.client != nil {
			client = tc.client
		}
		var out bytes.Buffer
		err := run(t.Context(), append([]string{"-live"}, f.args...), bytes.NewReader(f.bundle), &out, client)
		var got credential.ScanResult
		if err == nil || !strings.Contains(err.Error(), tc.want) || json.Unmarshal(out.Bytes(), &got) != nil ||
			!got.SignatureValid || got.LastKnown == nil || got.Live != nil {
			t.Errorf("%s: err=%v result=%s", name, err, out.String())
		}
	}
}

type failingTransport struct{}

func (failingTransport) RoundTrip(*http.Request) (*http.Response, error) {
	return nil, errors.New("network down")
}

func TestVerifierReportsAStatusURLItCannotRequest(t *testing.T) {
	t.Parallel()
	f := newVerifierFixture(t, "https://bad host/credentials/status")
	var out bytes.Buffer
	err := run(t.Context(), append([]string{"-live"}, f.args...), bytes.NewReader(f.bundle), &out, f.server.Client())
	var got credential.ScanResult
	if err == nil || !strings.Contains(err.Error(), "invalid character") || json.Unmarshal(out.Bytes(), &got) != nil ||
		!got.SignatureValid || got.Live != nil {
		t.Fatalf("err=%v result=%s", err, out.String())
	}
}

func TestVerifierRefusesALinkOutsideTheBundle(t *testing.T) {
	t.Parallel()
	f := newVerifierFixture(t, "")
	args := slices.Clone(f.args)
	args[len(args)-1] += "-unknown"
	var out bytes.Buffer
	if err := run(t.Context(), args, bytes.NewReader(f.bundle), &out, nil); err == nil {
		t.Fatalf("verified a link the bundle does not hold: %s", out.String())
	}
}

func TestExecuteReturnsTheExitCode(t *testing.T) {
	t.Parallel()
	f := newVerifierFixture(t, "")
	if got := execute(t.Context(), f.args, bytes.NewReader(f.bundle), io.Discard, nil); got != 0 {
		t.Fatalf("verified link exited %d", got)
	}
	if got := execute(t.Context(), f.args, strings.NewReader("bad"), io.Discard, nil); got != 1 {
		t.Fatalf("invalid bundle exited %d", got)
	}
}

func TestVerifierRejectsMissingPinsAndInvalidInput(t *testing.T) {
	t.Parallel()
	for _, args := range [][]string{nil, {"-unknown"}, {"-issuer", "test", "-key", "key", "-status-url", "https://example.org/credentials/status", "link"}} {
		if err := run(t.Context(), args, strings.NewReader("bad"), &bytes.Buffer{}, nil); err == nil {
			t.Fatal("accepted invalid input")
		}
	}
}
