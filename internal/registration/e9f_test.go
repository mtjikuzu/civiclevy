package registration

import (
	"bytes"
	"net/http"
	"strings"
	"testing"

	"github.com/mtjikuzu/civiclevy/internal/credential"
	"github.com/mtjikuzu/civiclevy/internal/outbox"
)

func TestE9fVATClosureImmediatelyRevokesOnlyVATAndClosureScans(t *testing.T) {
	t.Parallel()
	fx := tirionE4fNewFixture(t, "000000982", "Wade", "Wren", "500000.00", tirionE4fVATSelections()...)
	s, vat := fx.s, fx.active["vat"]
	deliverCredential(t, s, ActionTypeRegistrationActivated, vat.Reference)
	deliverCredential(t, s, ActionTypeRegistrationActivated, fx.active["income_tax"].Reference)
	req := tirionE4fProposeClose(t, fx, typeStatusRequestsPath(fx.app.Taxpayer.TIN, vat.Reference), "CESS-E9F", documentaryClosureVerification("CESS-E9F", e4gVATClosureDate))
	if code := e4gApprove(t, fx, vat.Reference, req.Reference, "independent VAT closure"); code != http.StatusOK {
		t.Fatalf("approval %d", code)
	}
	docs := assertStatusBits(t, s, fx.app.TaxpayerRef, true, false)
	for i, doc := range docs {
		e9dCheckLink(t, s, s.pack.Credential.VerificationBaseURL()+strings.TrimPrefix(doc.ID, "urn:civiclevy:credential:"), i == 1)
	}
	issueClosurePair(t, s, req.Reference)
	docs = assertStatusBits(t, s, fx.app.TaxpayerRef, true, false, false, false)
	checkClosurePDF(t, s, req.Reference, "certificate", docs[2], "vat")
	checkClosurePDF(t, s, req.Reference, "notice", docs[3], "vat")
	// Replaying both closure requests through the dispatcher keeps one serial
	// each. Only the VAT serial is invalid and only the VAT scope was revoked.
	issueClosurePair(t, s, req.Reference)
	tp := fx.app.TaxpayerRef
	requireRows(t, s, "stored credentials", 4, `SELECT count(*) FROM issued_credential WHERE taxpayer=$1`, tp)
	requireRows(t, s, "closure certificate serials", 1, `SELECT count(*) FROM issued_credential WHERE taxpayer=$1 AND kind='deregistration_certificate' AND tax_type='vat' AND status='valid'`, tp)
	requireRows(t, s, "closure notice serials", 1, `SELECT count(*) FROM issued_credential WHERE taxpayer=$1 AND kind='deregistration_notice' AND tax_type='vat' AND status='valid'`, tp)
	requireRows(t, s, "invalid VAT registration serials", 1, `SELECT count(*) FROM issued_credential WHERE taxpayer=$1 AND kind='tax_type' AND tax_type='vat' AND status='invalid' AND invalidation_effective_date='2026-06-18'`, tp)
	requireRows(t, s, "valid income tax serials", 1, `SELECT count(*) FROM issued_credential WHERE taxpayer=$1 AND kind='tax_type' AND tax_type='income_tax' AND status='valid'`, tp)
	requireRows(t, s, "invalid credentials of any other scope", 1, `SELECT count(*) FROM issued_credential WHERE taxpayer=$1 AND status='invalid'`, tp)
	requireRows(t, s, "revocation history", 1, `SELECT count(*) FROM history_record WHERE target=$1 AND action='credential_revoked'`, "credentials:"+tp)
	requireRows(t, s, "issue history", 4, `SELECT count(*) FROM history_record WHERE target=$1 AND action='credential_issued'`, "credentials:"+tp)
}

func TestE9fTaxpayerClosureReplayKeepsOneSerialPerAccessibleJune18Document(t *testing.T) {
	t.Parallel()
	fx := newE4cFixture(t, "000000984", "Rina", "Red")
	s := fx.s
	req := e4cProposeDeregistration(t, fx, "CESS-E9F")
	_, err := s.svc.ApproveTaxpayerStatus(t.Context(), e4bChecker, "req-e9f", fx.app.Taxpayer.TIN, req.Reference, TypeStatusDecisionRequest{Revision: stringInt(1), Reason: stringPtr("independent closure")})
	if err != nil {
		t.Fatal(err)
	}
	issueClosurePair(t, s, req.Reference)
	docs := assertStatusBits(t, s, fx.app.TaxpayerRef, false, false)
	if docs[0].ID == docs[1].ID {
		t.Fatal("shared serial")
	}
	checkClosurePDF(t, s, req.Reference, "certificate", docs[0], "")
	checkClosurePDF(t, s, req.Reference, "notice", docs[1], "")
	assertStatus(t, s.request(t, tokenOwner, http.MethodGet, certificatePath, "", ""), http.StatusNotFound)
	// The replayed requests kept one serial per document, both dated 18 June,
	// and no registration serial is still valid.
	issueClosurePair(t, s, req.Reference)
	tp := fx.app.TaxpayerRef
	requireRows(t, s, "closure certificate serials", 1, `SELECT count(*) FROM issued_credential WHERE taxpayer=$1 AND kind='deregistration_certificate' AND tax_type='' AND status='valid'`, tp)
	requireRows(t, s, "closure notice serials", 1, `SELECT count(*) FROM issued_credential WHERE taxpayer=$1 AND kind='deregistration_notice' AND tax_type='' AND status='valid'`, tp)
	requireRows(t, s, "distinct closure serials", 2, `SELECT count(DISTINCT serial) FROM issued_credential WHERE taxpayer=$1 AND kind LIKE 'deregistration_%'`, tp)
	requireRows(t, s, "valid registration credentials", 0, `SELECT count(*) FROM issued_credential WHERE taxpayer=$1 AND kind NOT LIKE 'deregistration_%' AND status='valid'`, tp)
}

func issueClosurePair(t *testing.T, s *testServer, ref string) {
	t.Helper()
	deliverCredential(t, s, outbox.ActionDeregistrationCertificate, ref)
	deliverCredential(t, s, outbox.ActionDeregistrationNotice, ref)
}

func checkClosurePDF(t *testing.T, s *testServer, ref, kind string, doc credential.Document, taxType string) {
	t.Helper()
	sub := doc.CredentialSubject
	if sub.TaxType != taxType || sub.Status != "deregistered" || sub.RegistrationReference != ref || sub.EffectiveDate != "2026-06-18" {
		t.Fatalf("wrong closure claims %+v", sub)
	}
	path := "/api/v1/profile/closures/" + ref + "/" + kind
	assertStatus(t, s.request(t, tokenOther, http.MethodGet, path, "", ""), http.StatusNotFound)
	rec := s.request(t, tokenOwner, http.MethodGet, path, "", "")
	assertStatus(t, rec, http.StatusOK)
	pdf := rec.Body.Bytes()
	if rec.Header().Get("Content-Type") != "application/pdf" || rec.Header().Get("Cache-Control") != "no-store" {
		t.Fatal(rec.Header())
	}
	scope := "Taxpayer"
	if taxType != "" {
		scope = "Tax type " + taxType
	}
	for _, field := range []string{"/StructTreeRoot", "/Alt ", "(Deregistration " + kind + ")", "18 June 2026", "Closure scope: " + scope} {
		if !bytes.Contains(pdf, []byte(field)) {
			t.Fatalf("missing %q", field)
		}
	}
	link := scanCertificateQR(t, pdf)
	if link != e9dTextLink(t, pdf) || link != s.pack.Credential.VerificationBaseURL()+strings.TrimPrefix(doc.ID, "urn:civiclevy:credential:") {
		t.Fatal("wrong verification link")
	}
	e9dCheckLink(t, s, link, true)
}
