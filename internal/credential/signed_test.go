package credential

import (
	"context"
	"crypto/ed25519"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/mtjikuzu/civiclevy/internal/clock"
	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/store"
	"github.com/mtjikuzu/civiclevy/internal/store/storetest"
	"github.com/mtjikuzu/civiclevy/internal/testpack"
)

func e9aPack(t *testing.T) *countrypack.Pack {
	t.Helper()
	pack, err := testpack.Default(clock.NewFixedClock(testNow))
	if err != nil {
		t.Fatalf("load pack: %v", err)
	}
	return pack
}

func e9aSigner(t *testing.T) (*Signer, *countrypack.Pack) {
	t.Helper()
	pack := e9aPack(t)
	signer, err := NewSigner(pack)
	if err != nil {
		t.Fatalf("new signer: %v", err)
	}
	return signer, pack
}

func canceledContext(t *testing.T) context.Context {
	t.Helper()
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	return ctx
}

func TestSignedNewSignerValidationErrors(t *testing.T) {
	t.Parallel()
	pack := e9aPack(t)
	cases := []struct {
		name   string
		mutate func(*countrypack.CredentialPolicy)
	}{
		{name: "missing issuer", mutate: func(p *countrypack.CredentialPolicy) { p.Issuer = " " }},
		{name: "missing contexts", mutate: func(p *countrypack.CredentialPolicy) { p.Contexts = nil }},
		{name: "missing registration types", mutate: func(p *countrypack.CredentialPolicy) { p.RegistrationTypes = nil }},
		{name: "missing tax type types", mutate: func(p *countrypack.CredentialPolicy) { p.TaxTypeTypes = nil }},
		{name: "missing registration prefix", mutate: func(p *countrypack.CredentialPolicy) { p.RegistrationSerialPrefix = "" }},
		{name: "missing tax prefix", mutate: func(p *countrypack.CredentialPolicy) { p.TaxTypeSerialPrefix = "" }},
		{name: "missing key id", mutate: func(p *countrypack.CredentialPolicy) { p.KeyID = " " }},
		{name: "invalid signing seed", mutate: func(p *countrypack.CredentialPolicy) { p.SigningSeed = "zz" }},
		{name: "short signing seed", mutate: func(p *countrypack.CredentialPolicy) { p.SigningSeed = "00" }},
		{name: "invalid public key", mutate: func(p *countrypack.CredentialPolicy) { p.PublicKey = "zz" }},
		{name: "short public key", mutate: func(p *countrypack.CredentialPolicy) { p.PublicKey = "00" }},
		{name: "mismatched key pair", mutate: func(p *countrypack.CredentialPolicy) {
			other := ed25519.NewKeyFromSeed(make([]byte, ed25519.SeedSize)).Public().(ed25519.PublicKey)
			p.PublicKey = hex.EncodeToString(other)
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			copyPack := *pack
			tc.mutate(&copyPack.Credential)
			if signer, err := NewSigner(&copyPack); err == nil || signer != nil {
				t.Fatalf("NewSigner with %s = %v/%v, want error", tc.name, signer, err)
			}
		})
	}
	if signer, err := NewSigner(nil); err == nil || signer != nil {
		t.Fatalf("NewSigner nil pack = %v/%v, want error", signer, err)
	}
}

func TestSignedSignerAccessorsAndStableSerials(t *testing.T) {
	t.Parallel()
	signer, pack := e9aSigner(t)
	assertSignerAccessors(t, signer, pack)
	base := IssueInput{
		IssuanceKey: "registration:evt-1", Kind: KindRegistration, Taxpayer: "taxpayer-1",
		TIN: "TIN-1", RegistrationReference: "app-1", EffectiveDate: "2026-06-18",
		IssuedAt: testNow,
	}
	assertStableRegistrationSerial(t, signer, pack, base)
	assertTaxTypeSerial(t, signer, pack, base)
}

func assertSignerAccessors(t *testing.T, signer *Signer, pack *countrypack.Pack) {
	t.Helper()
	var nilSigner *Signer
	if nilSigner.PublicKey() != nil || nilSigner.KeyID() != "" {
		t.Fatal("nil signer accessors must return zero values")
	}
	pub := signer.PublicKey()
	pub[0] ^= 0xff
	if signer.PublicKey()[0] == pub[0] {
		t.Fatal("PublicKey returned shared slice")
	}
	if signer.KeyID() != pack.Credential.KeyID {
		t.Fatalf("KeyID = %q, want configured", signer.KeyID())
	}
	if _, err := nilSigner.Sign(IssueInput{}); err == nil {
		t.Fatal("nil signer Sign = nil, want error")
	}
	if _, err := (&Signer{}).Sign(IssueInput{}); err == nil {
		t.Fatal("empty signer Sign = nil, want error")
	}
}

func assertStableRegistrationSerial(t *testing.T, signer *Signer, pack *countrypack.Pack, base IssueInput) {
	t.Helper()
	first, err := signer.Sign(base)
	if err != nil {
		t.Fatalf("sign registration: %v", err)
	}
	second, err := signer.Sign(base)
	if err != nil || first.Serial != second.Serial || first.Compact != second.Compact {
		t.Fatalf("stable serial mismatch first=%+v second=%+v err=%v", first, second, err)
	}
	if !strings.HasPrefix(first.Serial, pack.Credential.RegistrationSerialPrefix+"-") {
		t.Fatalf("registration serial = %q", first.Serial)
	}
	if first.Document.CredentialSubject.TaxType != "" {
		t.Fatalf("registration subject tax type = %q, want empty", first.Document.CredentialSubject.TaxType)
	}
}

func assertTaxTypeSerial(t *testing.T, signer *Signer, pack *countrypack.Pack, base IssueInput) {
	t.Helper()
	tax := base
	tax.Kind = KindTaxType
	tax.TaxType = "vat"
	tax.IssuanceKey = "tax_type:evt-2"
	signedTax, err := signer.Sign(tax)
	if err != nil {
		t.Fatalf("sign tax type: %v", err)
	}
	if !strings.HasPrefix(signedTax.Serial, pack.Credential.TaxTypeSerialPrefix+"-") {
		t.Fatalf("tax serial = %q", signedTax.Serial)
	}
	if signedTax.Document.CredentialSubject.TaxType != "vat" {
		t.Fatalf("tax subject = %+v", signedTax.Document.CredentialSubject)
	}
	if len(signedTax.Document.Context) != len(pack.Credential.Contexts) ||
		len(signedTax.Document.Type) != len(pack.Credential.TaxTypeTypes) {
		t.Fatalf("tax document metadata = %+v", signedTax.Document)
	}
	if _, err := VerifyCredential(signedTax.Compact, signer.PublicKey()); err != nil {
		t.Fatalf("verify tax credential: %v", err)
	}
}

func TestSignedSignValidationErrors(t *testing.T) {
	t.Parallel()
	signer, _ := e9aSigner(t)
	valid := IssueInput{
		IssuanceKey: "registration:evt-1", Kind: KindRegistration, Taxpayer: "taxpayer-1",
		TIN: "TIN-1", RegistrationReference: "app-1", EffectiveDate: "2026-06-18",
		IssuedAt: testNow,
	}
	trimmed := IssueInput{
		IssuanceKey: "  registration:evt-1  ", Kind: " registration ", Taxpayer: " taxpayer-1 ",
		TIN: " TIN-1 ", RegistrationReference: " app-1 ", EffectiveDate: " 2026-06-18 ", IssuedAt: testNow,
	}
	if signed, err := signer.Sign(trimmed); err != nil || signed.Document.CredentialSubject.TIN != "TIN-1" {
		t.Fatalf("trimmed sign = %+v/%v", signed, err)
	}
	cases := []struct {
		name   string
		mutate func(*IssueInput)
	}{
		{name: "blank issuance key", mutate: func(i *IssueInput) { i.IssuanceKey = " " }},
		{name: "blank taxpayer", mutate: func(i *IssueInput) { i.Taxpayer = " " }},
		{name: "blank tin", mutate: func(i *IssueInput) { i.TIN = " " }},
		{name: "blank registration reference", mutate: func(i *IssueInput) { i.RegistrationReference = " " }},
		{name: "blank effective date", mutate: func(i *IssueInput) { i.EffectiveDate = " " }},
		{name: "zero issued at", mutate: func(i *IssueInput) { i.IssuedAt = time.Time{} }},
		{name: "unsupported kind", mutate: func(i *IssueInput) { i.Kind = "notice" }},
		{name: "tax type missing", mutate: func(i *IssueInput) { i.Kind = KindTaxType; i.TaxType = " " }},
		{name: "invalid effective date", mutate: func(i *IssueInput) { i.EffectiveDate = "not-a-date" }},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			input := valid
			tc.mutate(&input)
			if signed, err := signer.Sign(input); err == nil || signed.Serial != "" {
				t.Fatalf("Sign with %s = %+v/%v, want error", tc.name, signed, err)
			}
		})
	}
}

func e9aSignRaw(t *testing.T, signer *Signer, headerJSON, payloadJSON string) string {
	t.Helper()
	input := base64.RawURLEncoding.EncodeToString([]byte(headerJSON)) + "." +
		base64.RawURLEncoding.EncodeToString([]byte(payloadJSON))
	signature := ed25519.Sign(signer.privateKey, []byte(input))
	return input + "." + base64.RawURLEncoding.EncodeToString(signature)
}

func e9aValidDocument() Document {
	return Document{
		Context:   []string{"https://www.w3.org/ns/credentials/v2"},
		ID:        "urn:civiclevy:credential:CLREG-1",
		Type:      []string{"VerifiableCredential", "TaxpayerRegistrationCredential"},
		Issuer:    "did:example:issuer",
		ValidFrom: "2026-06-18T12:00:00Z",
		CredentialSubject: Subject{
			ID: "taxpayer-1", TIN: "TIN-1", RegistrationReference: "app-1",
			EffectiveDate: "2026-06-18", Status: StatusValid,
		},
	}
}

func TestSignedVerifyCredentialMalformedAndTampered(t *testing.T) {
	t.Parallel()
	signer, _ := e9aSigner(t)
	header := `{"alg":"EdDSA","typ":"vc+jwt","kid":"key-1"}`
	document := e9aValidDocument()
	payload, err := json.Marshal(document)
	if err != nil {
		t.Fatalf("marshal document: %v", err)
	}
	valid := e9aSignRaw(t, signer, header, string(payload))
	if _, err := VerifyCredential(valid, signer.PublicKey()); err != nil {
		t.Fatalf("verify valid credential: %v", err)
	}
	if _, err := VerifyCredential(valid, nil); err == nil {
		t.Fatal("verify with nil key = nil, want error")
	}
	if _, err := VerifyCredential(valid, ed25519.PublicKey(make([]byte, ed25519.PublicKeySize-1))); err == nil {
		t.Fatal("verify with short key = nil, want error")
	}
	parts := strings.Split(valid, ".")
	mutated := append([]string(nil), parts...)
	mutated[1] = base64.RawURLEncoding.EncodeToString([]byte(`{"@context":["c"],"id":"urn:x","type":["VerifiableCredential"],"issuer":"i","validFrom":"2026-06-18T12:00:00Z","credentialSubject":{"id":"t","tin":"T","registration_reference":"r","effective_date":"2026-06-19"}}`))
	if _, err := VerifyCredential(strings.Join(mutated, "."), signer.PublicKey()); err == nil {
		t.Fatal("changed effective date verified, want error")
	}
	badSignature := strings.Join([]string{parts[0], parts[1], base64.RawURLEncoding.EncodeToString(make([]byte, ed25519.SignatureSize))}, ".")
	cases := []struct {
		name    string
		compact string
	}{
		{name: "empty", compact: ""},
		{name: "two parts", compact: "a.b"},
		{name: "four parts", compact: "a.b.c.d"},
		{name: "empty header", compact: "." + parts[1] + "." + parts[2]},
		{name: "malformed header", compact: "!!!!." + parts[1] + "." + parts[2]},
		{name: "malformed payload", compact: parts[0] + ".!!!!." + parts[2]},
		{name: "malformed signature encoding", compact: parts[0] + "." + parts[1] + ".!!!!"},
		{name: "short signature", compact: parts[0] + "." + parts[1] + "." + base64.RawURLEncoding.EncodeToString([]byte("abc"))},
		{name: "invalid header json", compact: base64.RawURLEncoding.EncodeToString([]byte("not json")) + "." + parts[1] + "." + parts[2]},
		{name: "wrong algorithm", compact: e9aSignRaw(t, signer, `{"alg":"none","typ":"vc+jwt","kid":"k"}`, string(payload))},
		{name: "wrong type", compact: e9aSignRaw(t, signer, `{"alg":"EdDSA","typ":"jwt","kid":"k"}`, string(payload))},
		{name: "blank kid", compact: e9aSignRaw(t, signer, `{"alg":"EdDSA","typ":"vc+jwt","kid":" "}`, string(payload))},
		{name: "invalid signature", compact: badSignature},
		{name: "invalid payload json", compact: e9aSignRaw(t, signer, header, "not json")},
		{name: "incomplete document", compact: e9aSignRaw(t, signer, header, `{"id":"urn:x"}`)},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if doc, err := VerifyCredential(tc.compact, signer.PublicKey()); err == nil || doc.ID != "" {
				t.Fatalf("VerifyCredential %s = %+v/%v, want error", tc.name, doc, err)
			}
		})
	}
}

func TestSignedVerifyCredentialDocumentRules(t *testing.T) {
	t.Parallel()
	signer, _ := e9aSigner(t)
	header := `{"alg":"EdDSA","typ":"vc+jwt","kid":"key-1"}`
	valid := e9aValidDocument()
	cases := []struct {
		name   string
		mutate func(*Document)
	}{
		{name: "missing context", mutate: func(d *Document) { d.Context = nil }},
		{name: "missing id", mutate: func(d *Document) { d.ID = "" }},
		{name: "missing issuer", mutate: func(d *Document) { d.Issuer = "" }},
		{name: "missing type", mutate: func(d *Document) { d.Type = nil }},
		{name: "missing verifiable type", mutate: func(d *Document) { d.Type = []string{"TaxpayerRegistrationCredential"} }},
		{name: "missing subject id", mutate: func(d *Document) { d.CredentialSubject.ID = "" }},
		{name: "missing tin", mutate: func(d *Document) { d.CredentialSubject.TIN = "" }},
		{name: "missing registration reference", mutate: func(d *Document) { d.CredentialSubject.RegistrationReference = "" }},
		{name: "missing effective date", mutate: func(d *Document) { d.CredentialSubject.EffectiveDate = "" }},
		{name: "invalid validFrom", mutate: func(d *Document) { d.ValidFrom = "not-a-time" }},
		{name: "invalid validUntil", mutate: func(d *Document) { d.ValidUntil = "invalid" }},
		{name: "invalid effective date", mutate: func(d *Document) { d.CredentialSubject.EffectiveDate = "not-a-date" }},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			doc := valid
			tc.mutate(&doc)
			encoded, err := json.Marshal(doc)
			if err != nil {
				t.Fatalf("marshal case document: %v", err)
			}
			compact := e9aSignRaw(t, signer, header, string(encoded))
			if _, err := VerifyCredential(compact, signer.PublicKey()); err == nil {
				t.Fatalf("VerifyCredential %s = nil, want document validation error", tc.name)
			}
		})
	}
}

func e9aSignedIssueRequest(t *testing.T, signer *Signer, issuanceKey, taxpayer string) SignedIssueRequest {
	t.Helper()
	signed, err := signer.Sign(IssueInput{
		IssuanceKey: issuanceKey, Kind: KindRegistration, Taxpayer: taxpayer,
		TIN: taxpayer + "-tin", RegistrationReference: "app-" + taxpayer,
		EffectiveDate: "2026-06-18", IssuedAt: testNow,
	})
	if err != nil {
		t.Fatalf("sign request credential: %v", err)
	}
	return SignedIssueRequest{
		IssuanceKey: issuanceKey, Taxpayer: taxpayer, Kind: KindRegistration,
		RegistrationReference: "app-" + taxpayer, EffectiveDate: "2026-06-18",
		KeyID: signer.KeyID(), Signed: signed, IssuedAt: testNow,
	}
}

func TestSignedIssueSignedPersistsAndDeduplicates(t *testing.T) {
	t.Parallel()
	st := storetest.NewRegistryAdmin(t)
	seedTaxpayer(t, st, "taxpayer-signed-1")
	signer, _ := e9aSigner(t)
	req := e9aSignedIssueRequest(t, signer, "registration:evt-1", "taxpayer-signed-1")
	first, err := IssueSigned(t.Context(), st, req, testNow)
	if err != nil {
		t.Fatalf("issue signed credential: %v", err)
	}
	if first.Serial != req.Signed.Serial || first.Reference != "cred-"+req.Signed.Serial ||
		first.KeyID != signer.KeyID() || first.EffectiveDate != "2026-06-18" ||
		first.Credential != req.Signed.Compact {
		t.Fatalf("issued signed record = %+v", first)
	}
	replay, err := IssueSigned(t.Context(), st, req, testNow.Add(time.Hour))
	if err != nil {
		t.Fatalf("replay signed credential: %v", err)
	}
	if replay.Serial != first.Serial || !replay.IssuedAt.Equal(first.IssuedAt) {
		t.Fatalf("replayed record = %+v, want original %+v", replay, first)
	}
	var count int
	if err := st.QueryRow(t.Context(),
		`SELECT count(*) FROM issued_credential WHERE taxpayer = $1 AND credential <> ''`, "taxpayer-signed-1").Scan(&count); err != nil {
		t.Fatalf("count fresh signed credentials: %v", err)
	}
	if count != 1 {
		t.Fatalf("fresh signed credential rows = %d, want 1", count)
	}
	records, err := ListSignedByTaxpayer(t.Context(), st, "taxpayer-signed-1")
	if err != nil || len(records) != 1 || records[0].Serial != first.Serial {
		t.Fatalf("listed signed records = %+v/%v", records, err)
	}
	document, err := VerifyCredential(records[0].Credential, signer.PublicKey())
	if err != nil || document.CredentialSubject.TIN != "taxpayer-signed-1-tin" {
		t.Fatalf("verify persisted credential = %+v/%v", document, err)
	}
}

func TestSignedIssueSignedValidationAndErrorPaths(t *testing.T) {
	t.Parallel()
	st := storetest.NewRegistryAdmin(t)
	seedTaxpayer(t, st, "taxpayer-signed-2")
	signer, _ := e9aSigner(t)
	valid := e9aSignedIssueRequest(t, signer, "registration:evt-2", "taxpayer-signed-2")
	if _, err := IssueSigned(t.Context(), nil, valid, testNow); err == nil {
		t.Fatal("IssueSigned nil db = nil, want error")
	}
	cases := []struct {
		name   string
		mutate func(*SignedIssueRequest)
	}{
		{name: "missing issuance key", mutate: func(r *SignedIssueRequest) { r.IssuanceKey = " " }},
		{name: "missing taxpayer", mutate: func(r *SignedIssueRequest) { r.Taxpayer = " " }},
		{name: "missing serial", mutate: func(r *SignedIssueRequest) { r.Signed.Serial = "" }},
		{name: "missing compact", mutate: func(r *SignedIssueRequest) { r.Signed.Compact = " " }},
		{name: "missing effective date", mutate: func(r *SignedIssueRequest) { r.EffectiveDate = " " }},
		{name: "missing registration reference", mutate: func(r *SignedIssueRequest) { r.RegistrationReference = " " }},
		{name: "missing key id", mutate: func(r *SignedIssueRequest) { r.KeyID = "" }},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			req := valid
			req.IssuanceKey = "registration:invalid-" + tc.name
			tc.mutate(&req)
			if record, err := IssueSigned(t.Context(), st, req, testNow); err == nil || record.Serial != "" {
				t.Fatalf("IssueSigned %s = %+v/%v, want error", tc.name, record, err)
			}
		})
	}
	badDate := valid
	badDate.IssuanceKey = "registration:bad-date"
	badDate.EffectiveDate = "not-a-date"
	if _, err := IssueSigned(t.Context(), st, badDate, testNow); err == nil {
		t.Fatal("IssueSigned invalid date = nil, want error")
	}
	conflict := valid
	conflict.IssuanceKey = "registration:evt-different"
	if _, err := IssueSigned(t.Context(), st, valid, testNow); err != nil {
		t.Fatalf("issue first credential: %v", err)
	}
	conflict.Signed = valid.Signed
	if record, err := IssueSigned(t.Context(), st, conflict, testNow); err == nil || record.Serial != "" {
		t.Fatalf("IssueSigned conflicting serial = %+v/%v, want reload error", record, err)
	}
	if _, err := ListSignedByTaxpayer(t.Context(), nil, "taxpayer-signed-2"); err == nil {
		t.Fatal("ListSignedByTaxpayer nil db = nil, want error")
	}
	if list, err := ListSignedByTaxpayer(t.Context(), st, "missing"); err != nil || len(list) != 0 {
		t.Fatalf("ListSignedByTaxpayer missing = %+v/%v", list, err)
	}
	if _, err := ListSignedByTaxpayer(canceledContext(t), st, "taxpayer-signed-2"); err == nil {
		t.Fatal("ListSignedByTaxpayer canceled = nil, want error")
	}
}

func TestSignedSignMarshalErrors(t *testing.T) {
	t.Parallel()
	signer, _ := e9aSigner(t)
	input := IssueInput{
		IssuanceKey: "registration:marshal", Kind: KindRegistration, Taxpayer: "taxpayer-1",
		TIN: "TIN-1", RegistrationReference: "app-1", EffectiveDate: "2026-06-18",
		IssuedAt: testNow,
	}
	calls := 0
	failingHeader := *signer
	failingHeader.marshal = func(any) ([]byte, error) {
		return nil, errors.New("encode failed")
	}
	if signed, err := failingHeader.Sign(input); err == nil || signed.Serial != "" || !strings.Contains(err.Error(), "encode header") {
		t.Fatalf("header marshal error = %+v/%v", signed, err)
	}
	failingPayload := *signer
	failingPayload.marshal = func(any) ([]byte, error) {
		calls++
		if calls == 1 {
			return []byte("{\"alg\":\"EdDSA\"}"), nil
		}
		return nil, errors.New("payload encode failed")
	}
	if signed, err := failingPayload.Sign(input); err == nil || signed.Serial != "" || !strings.Contains(err.Error(), "encode payload") {
		t.Fatalf("payload marshal error = %+v/%v", signed, err)
	}
}

func TestSignedListSignedIterationError(t *testing.T) {
	t.Parallel()
	failed := errors.New("rows failed")
	db := signedRowsDB{rows: &signedRows{err: failed}}
	if _, err := ListSignedByTaxpayer(t.Context(), db, "taxpayer"); err == nil || !strings.Contains(err.Error(), "iterate signed credentials") {
		t.Fatalf("iteration error = %v", err)
	}
	scanDB := signedRowsDB{rows: &signedRows{remaining: 1, scanErr: errors.New("scan failed")}}
	if _, err := ListSignedByTaxpayer(t.Context(), scanDB, "taxpayer"); err == nil || !strings.Contains(err.Error(), "scan signed credential") {
		t.Fatalf("scan error = %v", err)
	}
}

type signedRowsDB struct {
	rows pgx.Rows
}

func (d signedRowsDB) Exec(context.Context, string, ...any) (pgconn.CommandTag, error) {
	return pgconn.CommandTag{}, nil
}

func (d signedRowsDB) Query(context.Context, string, ...any) (pgx.Rows, error) {
	return d.rows, nil
}

func (d signedRowsDB) QueryRow(context.Context, string, ...any) pgx.Row {
	return signedErrRow{err: errors.New("unexpected query row")}
}

type signedErrRow struct {
	err error
}

func (r signedErrRow) Scan(...any) error { return r.err }

type signedRows struct {
	remaining int
	scanErr   error
	err       error
}

func (r *signedRows) Close()                                       {}
func (r *signedRows) Err() error                                   { return r.err }
func (r *signedRows) CommandTag() pgconn.CommandTag                { return pgconn.CommandTag{} }
func (r *signedRows) FieldDescriptions() []pgconn.FieldDescription { return nil }
func (r *signedRows) RawValues() [][]byte                          { return nil }
func (r *signedRows) Conn() *pgx.Conn                              { return nil }
func (r *signedRows) TypeMap() *pgtype.Map                         { return nil }
func (r *signedRows) Values() ([]any, error)                       { return nil, nil }

func (r *signedRows) Next() bool {
	if r.remaining <= 0 {
		return false
	}
	r.remaining--
	return true
}

func (r *signedRows) Scan(...any) error {
	if r.scanErr != nil {
		return r.scanErr
	}
	return errors.New("unexpected scan")
}

var _ store.DBTX = signedRowsDB{}

func TestSignedListSignedQueryAndScanErrorPaths(t *testing.T) {
	t.Parallel()
	st := storetest.NewRegistryAdmin(t)
	seedTaxpayer(t, st, "taxpayer-signed-3")
	signer, _ := e9aSigner(t)
	for _, key := range []string{"registration:evt-b", "registration:evt-a"} {
		req := e9aSignedIssueRequest(t, signer, key, "taxpayer-signed-3")
		if _, err := IssueSigned(t.Context(), st, req, testNow); err != nil {
			t.Fatalf("issue %s: %v", key, err)
		}
	}
	if _, err := st.Exec(t.Context(), `ALTER TABLE issued_credential RENAME TO issued_credential_base`); err != nil {
		t.Fatalf("rename issued_credential: %v", err)
	}
	if _, err := ListSignedByTaxpayer(t.Context(), st, "taxpayer-signed-3"); err == nil {
		t.Fatal("ListSignedByTaxpayer without table = nil, want error")
	}
	if _, err := st.Exec(t.Context(), `CREATE VIEW issued_credential AS
		SELECT reference, issuance_key, taxpayer, tax_type, kind, effective_date,
		       registration_reference, key_id, credential, 1::integer AS issued_at, serial
		FROM issued_credential_base`); err != nil {
		t.Fatalf("create scan view: %v", err)
	}
	if _, err := ListSignedByTaxpayer(t.Context(), st, "taxpayer-signed-3"); err == nil {
		t.Fatal("ListSignedByTaxpayer with scan failure = nil, want error")
	}
}

func TestE9gOptionalValidityByFamily(t *testing.T) {
	t.Parallel()
	signer, _ := e9aSigner(t)
	input := IssueInput{IssuanceKey: "optional", Taxpayer: "payer", TIN: "TIN-1", TaxType: "vat", RegistrationReference: "registration", EffectiveDate: "2026-01-01", IssuedAt: time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC)}
	for _, tc := range []struct {
		kind        string
		replacement bool
		until       string
	}{
		{KindTaxType, false, "2026-12-31T23:59:59Z"},
		{KindNotice, false, ""},
		{KindRegistration, true, ""},
	} {
		input.Kind, input.Replacement = tc.kind, tc.replacement
		signed, err := signer.Sign(input)
		if err != nil {
			t.Fatal(err)
		}
		doc, err := VerifyCredential(signed.Compact, signer.PublicKey())
		if err != nil || doc.ValidUntil != tc.until {
			t.Errorf("%s validUntil %q: %v", tc.kind, doc.ValidUntil, err)
		}
	}
}
