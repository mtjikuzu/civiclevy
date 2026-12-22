package registration

import (
	"bytes"
	"compress/gzip"
	"crypto/ed25519"
	"encoding/base64"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/mtjikuzu/civiclevy/internal/credential"
	"github.com/mtjikuzu/civiclevy/internal/outbound"
	"github.com/mtjikuzu/civiclevy/internal/outbox"
)

func deliverCredential(t *testing.T, s *testServer, action, target string) {
	t.Helper()
	signer, err := credential.NewSigner(s.pack)
	if err != nil {
		t.Fatal(err)
	}
	consumer := NewCredentialConsumer(s.store, s.clock, signer)
	event := e9aEvent(t, s, action, target)
	for range 2 {
		if err := consumer.Receive(t.Context(), outbox.DestinationCredentials, event); err != nil {
			t.Fatal(err)
		}
	}
}

func TestE9bPrintedFieldReplaySupersedesOneSerial(t *testing.T) {
	t.Parallel()
	s := newTestServer(t)
	app := e2gApproveCompany(t, s, e2gCompanyProfile("6201", "02-28", "1 Main St"))
	deliverCredential(t, s, ActionCompleted, app.Reference)
	amendment := e2gCompanyAmendment(t, s, e2gCompanyProfile("6201", "02-28", "2 Printed Road"))
	assertStatus(t, s.request(t, tokenCheckerA, http.MethodPost, approvePath(amendment), reviewApproveBody(t, 1), "e9b-amend"), http.StatusOK)
	deliverCredential(t, s, outbox.ActionCertificateReplacement, outbound.RequestKey(amendment, outbound.KindCertificateReplacement))
	assertReplacement(t, s, app.TaxpayerRef)
}

func assertReplacement(t *testing.T, s *testServer, taxpayer string) {
	t.Helper()
	assertStatusBits(t, s, taxpayer, true, false)
	if got := scalarInt(t, s.store, `SELECT count(*) FROM issued_credential WHERE taxpayer=$1 AND status='valid'`, taxpayer); got != 1 {
		t.Fatalf("current = %d", got)
	}
	if got := scalarInt(t, s.store, `SELECT count(*) FROM issued_credential WHERE taxpayer=$1 AND status='invalid'`, taxpayer); got != 1 {
		t.Fatalf("revoked = %d", got)
	}
}

func TestE9bDeregistrationRevokesBeforeDeliveryAndSignsNotice(t *testing.T) {
	t.Parallel()
	fx := newE4cFixture(t, "000000984", "Rina", "Red")
	s := fx.s
	deliverCredential(t, s, ActionCompleted, fx.app.Reference)
	deliverCredential(t, s, ActionTypeRegistrationActivated, fx.vat.Reference)
	req := e4cProposeDeregistration(t, fx, "CESS-E9B")
	_, err := s.svc.ApproveTaxpayerStatus(t.Context(), e4bChecker, "req-e9b", fx.app.Taxpayer.TIN, req.Reference, TypeStatusDecisionRequest{Revision: stringInt(1), Reason: stringPtr("independent closure")})
	if err != nil {
		t.Fatal(err)
	}
	e4dAssertCredentialsInvalidated(t, fx)
	assertStatusBits(t, s, fx.app.TaxpayerRef, true, true)
	deliverCredential(t, s, outbox.ActionDeregistrationNotice, req.Reference)
	docs := assertStatusBits(t, s, fx.app.TaxpayerRef, true, true, false)
	notice := docs[2]
	if !strings.Contains(notice.ID, s.pack.Credential.NoticeSerialPrefix+"-") || notice.CredentialSubject.RegistrationReference != req.Reference || notice.CredentialSubject.Reason != e9aEvent(t, s, outbox.ActionDeregistrationNotice, req.Reference).Data.Reason {
		t.Fatalf("wrong notice %+v", notice)
	}
}

func TestE9bTransferReplacement(t *testing.T) {
	t.Parallel()
	fx, transfer := e5cFixture(t)
	deliverCredential(t, fx.s, ActionCompleted, fx.app.Reference)
	assertStatus(t, fx.s.request(t, tokenSupervisorB, http.MethodPost, e5cAcceptPath(transfer.Reference), "", "req-e9b-transfer"), http.StatusOK)
	requests, err := outbound.ListByKind(t.Context(), fx.s.store, outbound.KindCertificateReplacement)
	if err != nil || len(requests) != 1 {
		t.Fatalf("requests %v %v", requests, err)
	}
	deliverCredential(t, fx.s, outbox.ActionCertificateReplacement, requests[0].Key)
	assertReplacement(t, fx.s, fx.taxpayer)
	pdf := e9dDownload(t, fx.s)
	if !bytes.Contains(pdf, []byte("9 South Road, Town, SOUTH, 54321, HOME")) {
		t.Fatal("replacement PDF is missing the verified physical address")
	}
	e9dCheckLink(t, fx.s, e9dTextLink(t, pdf), true)
}

func TestE9bReactivationReplacement(t *testing.T) {
	t.Parallel()
	fx := newE3dFixtureAt(t, time.Date(2026, 7, 1, 12, 0, 0, 0, time.UTC), "000000985", "Sara", "Sand")
	deliverCredential(t, fx.s, ActionTypeRegistrationActivated, fx.vat.Reference)
	e3dSuspendTarget(t, fx)
	req := e3dProposeReactivation(t, fx, tokenMakerA, "2026-07-01")
	path := typeStatusDecisionPath(fx.app.Taxpayer.TIN, fx.vat.Reference, req.Reference, "approve")
	assertStatus(t, fx.s.request(t, tokenCheckerA, http.MethodPost, path, actionBody(t, 1, "verified"), ""), http.StatusOK)
	deliverCredential(t, fx.s, outbox.ActionCertificateReplacement, fx.vat.Reference)
	assertReplacement(t, fx.s, fx.app.TaxpayerRef)
}

func assertStatusBits(t *testing.T, s *testServer, taxpayer string, want ...bool) map[int]credential.Document {
	t.Helper()
	signer, err := credential.NewSigner(s.pack)
	if err != nil {
		t.Fatal(err)
	}
	bits := statusSnapshot(t, s, signer)
	records, err := credential.ListSignedByTaxpayer(t.Context(), s.store, taxpayer)
	if err != nil || len(records) != len(want) {
		t.Fatalf("signed count %d, %v", len(records), err)
	}
	docs := map[int]credential.Document{}
	for _, record := range records {
		doc, err := credential.VerifyCredential(record.Credential, signer.PublicKey())
		if err != nil || doc.CredentialStatus == nil || !strings.HasSuffix(doc.ID, record.Serial) {
			t.Fatalf("invalid signed record %v %v", doc, err)
		}
		entry := doc.CredentialStatus
		if entry.StatusListCredential != s.pack.Credential.StatusListURL || entry.StatusPurpose != "revocation" || entry.Type != "BitstringStatusListEntry" {
			t.Fatalf("bad entry %+v", entry)
		}
		i, err := strconv.Atoi(entry.StatusListIndex)
		if err != nil || i < 0 || i >= len(want) || docs[i].ID != "" {
			t.Fatalf("bad index %v", entry)
		}
		docs[i] = doc
		if revoked := bits[i/8]&(128>>(i%8)) != 0; revoked != want[i] {
			t.Fatalf("index %d revoked=%v", i, revoked)
		}
	}
	return docs
}

func statusSnapshot(t *testing.T, s *testServer, signer *credential.Signer) []byte {
	t.Helper()
	response := httptest.NewRecorder()
	signer.StatusHandler(s.store, s.clock).ServeHTTP(response, httptest.NewRequestWithContext(t.Context(), http.MethodGet, s.pack.Credential.StatusListURL, nil))
	assertStatus(t, response, http.StatusOK)
	parts := strings.Split(response.Body.String(), ".")
	if len(parts) != 3 {
		t.Fatal("expected compact JOSE")
	}
	sig, err := base64.RawURLEncoding.DecodeString(parts[2])
	if err != nil || !ed25519.Verify(signer.PublicKey(), []byte(parts[0]+"."+parts[1]), sig) {
		t.Fatal("bad status list signature")
	}
	payload, err := base64.RawURLEncoding.DecodeString(parts[1])
	if err != nil {
		t.Fatal(err)
	}
	var list struct {
		ID                string
		CredentialSubject struct {
			EncodedList string
			Type        string
		}
	}
	if err := json.Unmarshal(payload, &list); err != nil || list.ID != s.pack.Credential.StatusListURL || list.CredentialSubject.Type != "BitstringStatusList" {
		t.Fatalf("invalid list %s", payload)
	}
	compressed, err := base64.RawURLEncoding.DecodeString(strings.TrimPrefix(list.CredentialSubject.EncodedList, "u"))
	if err != nil {
		t.Fatal(err)
	}
	reader, err := gzip.NewReader(bytes.NewReader(compressed))
	if err != nil {
		t.Fatal(err)
	}
	defer reader.Close()
	bits, err := io.ReadAll(reader)
	if err != nil || len(bits) < 16384 {
		t.Fatalf("bitstring has %d bytes: %v", len(bits), err)
	}
	return bits
}

func TestE9bDelayedIssuanceCannotResurrectTerminalCredentials(t *testing.T) {
	t.Parallel()
	fx := newE4cFixture(t, "000000986", "Lara", "Lane")
	req := e4cProposeDeregistration(t, fx, "CESS-LATE")
	_, err := fx.s.svc.ApproveTaxpayerStatus(t.Context(), e4bChecker, "req-late", fx.app.Taxpayer.TIN, req.Reference, TypeStatusDecisionRequest{Revision: stringInt(1), Reason: stringPtr("independent closure")})
	if err != nil {
		t.Fatal(err)
	}
	deliverCredential(t, fx.s, ActionCompleted, fx.app.Reference)
	deliverCredential(t, fx.s, ActionTypeRegistrationActivated, fx.vat.Reference)
	assertStatusBits(t, fx.s, fx.app.TaxpayerRef)
}
