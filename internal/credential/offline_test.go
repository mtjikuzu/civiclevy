package credential

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/mtjikuzu/civiclevy/internal/store"
	"github.com/mtjikuzu/civiclevy/internal/store/storetest"
)

func TestBundleRejectsSubstitutionAndUntrustedProofs(t *testing.T) {
	t.Parallel()
	st := storetest.NewRegistry(t)
	signer, pack := e9aSigner(t)
	pin := pack.Credential
	b, link := exportTestBundle(t, st, signer)
	compact := b.Credentials[link]
	if _, err := b.Verify(link, pin, ""); err != nil {
		t.Fatal(err)
	}
	if _, err := b.Verify(link+"?", pin, ""); err == nil {
		t.Fatal("unknown link accepted")
	}
	b.Credentials[link+"x"] = compact
	if _, err := b.Verify(link+"x", pin, ""); err == nil {
		t.Fatal("serial substitution accepted")
	}
	for _, key := range []string{"bad", strings.Repeat("00", 32)} {
		wrong := pin
		wrong.PublicKey = key
		if got, err := b.Verify(link, wrong, ""); err == nil || got.SignatureValid {
			t.Fatal("wrong key accepted")
		}
	}
	got, err := b.Verify(link, pin, b.StatusList)
	if err != nil || got.Live == nil || got.Live.Revoked {
		t.Fatalf("valid list: %+v %v", got, err)
	}
	if got, err := b.Verify(link, pin, "bad"); err == nil || got.Live != nil || got.LastKnown == nil {
		t.Fatal("invalid live proof discarded cached result")
	}
	old, err := signer.StatusList(t.Context(), st, testNow.Add(-time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	for _, list := range []string{old, compact, "a.b.c", "bad"} {
		b.StatusList = list
		if got, err := b.Verify(link, pin, ""); err == nil || !got.SignatureValid || got.LastKnown != nil {
			t.Fatal("invalid status trusted")
		}
	}
}

func TestInvalidStatusBindingsAndEncodings(t *testing.T) {
	t.Parallel()
	signer, _ := e9aSigner(t)
	for _, entry := range []*StatusEntry{nil, signer.entry(-1)} {
		if _, err := newStatusReader(Document{CredentialStatus: entry}, signer.statusURL, signer.PublicKey()); err == nil {
			t.Fatal("invalid status binding")
		}
	}
	for _, encoded := range []string{"", "u!", "uYQ"} {
		if _, err := revocationBit(encoded, 1); err == nil {
			t.Fatal("invalid list encoding")
		}
	}
}

func exportTestBundle(t *testing.T, st *store.Store, signer *Signer) (Bundle, string) {
	t.Helper()
	const taxpayer = "offline-owner"
	seedTaxpayer(t, st, taxpayer)
	if _, _, err := signer.RegistrationBundle(t.Context(), st, taxpayer, testNow); err == nil {
		t.Fatal("export before issuance")
	}
	req := e9aSignedIssueRequest(t, signer, "offline", taxpayer)
	index := int64(19)
	req.Signed.Document.CredentialStatus = signer.entry(index)
	compact, err := signer.signDocument(req.Signed.Document)
	if err != nil {
		t.Fatal(err)
	}
	req.Signed.Compact = compact
	if _, err := IssueSigned(t.Context(), st, req, testNow); err != nil {
		t.Fatal(err)
	}
	serial, data, err := signer.RegistrationBundle(t.Context(), st, taxpayer, testNow)
	if err != nil {
		t.Fatal(err)
	}
	var b Bundle
	if err := json.Unmarshal(data, &b); err != nil {
		t.Fatal(err)
	}
	link := signer.verificationBase + serial
	return b, link
}
