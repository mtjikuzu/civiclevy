package credential

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/clock"
	"github.com/mtjikuzu/civiclevy/internal/store/storetest"
)

func TestPublicListOmitsRegisterAndFailsClosed(t *testing.T) {
	t.Parallel()
	st := storetest.NewRegistry(t)
	signer, pack := e9aSigner(t)
	const taxpayer = "synthetic-private"
	seedTaxpayer(t, st, taxpayer)
	index := int64(131072)
	req := e9aSignedIssueRequest(t, signer, "indexed", taxpayer)
	signed, err := signer.Sign(IssueInput{Kind: req.Kind, IssuanceKey: req.IssuanceKey, Taxpayer: taxpayer, TIN: taxpayer + "-tin", RegistrationReference: req.RegistrationReference, EffectiveDate: req.EffectiveDate, IssuedAt: testNow, StatusIndex: &index})
	if err != nil {
		t.Fatal(err)
	}
	req.Signed = signed
	if _, err := IssueSigned(t.Context(), st, req, testNow); err != nil {
		t.Fatal(err)
	}
	err = st.WithTx(t.Context(), func(ctx context.Context, tx pgx.Tx) error {
		inputs, err := SupersedeTx(ctx, tx, taxpayer, "", req.EffectiveDate, testNow)
		if err == nil && len(inputs) != 1 {
			t.Fatalf("replacement inputs %v", inputs)
		}
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	handler := signer.StatusHandler(st, clock.NewFixedClock(testNow))
	request := func(method string) *httptest.ResponseRecorder {
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, httptest.NewRequestWithContext(t.Context(), method, pack.Credential.StatusListURL, nil))
		return w
	}
	w := request(http.MethodGet)
	if w.Code != http.StatusOK || w.Header().Get("Content-Type") != "application/vc+jwt" || w.Header().Get("Cache-Control") != "no-store" {
		t.Fatalf("response %v", w)
	}
	payload, err := verifyCompactParts(strings.Split(w.Body.String(), "."), signer.PublicKey())
	if err != nil || bytes.Contains(payload, []byte(taxpayer)) || bytes.Contains(payload, []byte(signed.Serial)) {
		t.Fatalf("unsafe response %s %v", payload, err)
	}
	var list listDocument
	if err := json.Unmarshal(payload, &list); err != nil || list.Subject.StatusPurpose != revocation || !strings.HasPrefix(list.Subject.EncodedList, "u") {
		t.Fatalf("bad list %s", payload)
	}
	if request(http.MethodPost).Code != http.StatusMethodNotAllowed {
		t.Fatal("accepted write")
	}
	st.Close()
	if request(http.MethodGet).Code != http.StatusServiceUnavailable {
		t.Fatal("published unavailable status")
	}
}

func TestSignedNoticeHasDistinctTypeAndSerial(t *testing.T) {
	t.Parallel()
	signer, pack := e9aSigner(t)
	notice, err := signer.Sign(IssueInput{IssuanceKey: "notice", Kind: KindNotice, Taxpayer: "synthetic", TIN: "synthetic-tin", RegistrationReference: "closure", EffectiveDate: "2026-06-01", IssuedAt: testNow, Reason: "cessation"})
	if err != nil {
		t.Fatal(err)
	}
	doc, err := VerifyCredential(notice.Compact, signer.PublicKey())
	if err != nil || !strings.HasPrefix(notice.Serial, pack.Credential.NoticeSerialPrefix) || doc.Type[1] != pack.Credential.NoticeTypes[1] || doc.CredentialSubject.Reason != "cessation" {
		t.Fatalf("notice %v %v", doc, err)
	}
}
