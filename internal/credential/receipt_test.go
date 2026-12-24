package credential

import (
	"bytes"
	"crypto/ed25519"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/mtjikuzu/civiclevy/internal/countrypack"
)

const invalidDateLiteral = "not-a-date"

func receiptTestInput() ReceiptInput {
	return ReceiptInput{
		IssuanceKey: "filing_receipt:return-1:1",
		Kind:        KindFilingReceipt,
		Taxpayer:    "taxpayer-1",
		ReturnType:  "vat",
		PeriodStart: "2026-12-01",
		PeriodEnd:   "2027-01-01",
		Version:     1,
		Digest:      strings.Repeat("ab", 32),
		FiledAt:     time.Date(2027, 1, 5, 9, 0, 0, 0, time.UTC),
		FiledOn:     "2027-01-05",
	}
}

func signTestReceipt(t *testing.T, signer *Signer) SignedReceipt {
	t.Helper()
	signed, err := signer.SignReceipt(receiptTestInput())
	if err != nil {
		t.Fatalf("sign receipt: %v", err)
	}
	return signed
}

func TestSignedReceiptRoundTrip(t *testing.T) {
	t.Parallel()
	signer, pack := e9aSigner(t)
	base := receiptTestInput()
	cases := []struct {
		name   string
		kind   string
		prefix string
		types  []string
	}{
		{name: "filing receipt", kind: KindFilingReceipt, prefix: pack.Credential.FilingReceiptSerialPrefix, types: pack.Credential.FilingReceiptTypes},
		{name: "fact of filing receipt", kind: KindFactOfFilingReceipt, prefix: pack.Credential.FactOfFilingReceiptSerialPrefix, types: pack.Credential.FactOfFilingReceiptTypes},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			input := base
			input.Kind = tc.kind
			assertSignedReceiptRoundTrip(t, signer, pack, input, tc.prefix, tc.types)
		})
	}
}

func assertSignedReceiptRoundTrip(t *testing.T, signer *Signer, pack *countrypack.Pack, input ReceiptInput, prefix string, types []string) {
	t.Helper()
	signed, err := signer.SignReceipt(input)
	if err != nil {
		t.Fatalf("SignReceipt: %v", err)
	}
	if !strings.HasPrefix(signed.Serial, prefix+"-") {
		t.Fatalf("serial = %q, want prefix %q", signed.Serial, prefix)
	}
	if !reflect.DeepEqual(signed.Document.Type, types) {
		t.Fatalf("types = %v, want %v", signed.Document.Type, types)
	}
	verified, err := VerifyReceipt(signed.Compact, signer.PublicKey())
	if err != nil {
		t.Fatalf("VerifyReceipt: %v", err)
	}
	if !reflect.DeepEqual(verified, signed.Document) {
		t.Fatalf("verified document = %+v, want %+v", verified, signed.Document)
	}
	subject := verified.CredentialSubject
	wantSubject := ReceiptSubject{
		Taxpayer: input.Taxpayer, ReturnType: input.ReturnType,
		PeriodStart: input.PeriodStart, PeriodEnd: input.PeriodEnd,
		Version: input.Version, Digest: input.Digest,
		FiledAt: "2027-01-05T09:00:00Z", FiledOn: input.FiledOn,
	}
	if subject != wantSubject {
		t.Fatalf("receipt subject = %+v, want %+v", subject, wantSubject)
	}
	if verified.Issuer != pack.Credential.Issuer || verified.ID != "urn:civiclevy:credential:"+signed.Serial {
		t.Fatalf("receipt envelope = %+v", verified)
	}
}

func TestSignedReceiptTrimsFieldsAndKeepsSerialStable(t *testing.T) {
	t.Parallel()
	signer, _ := e9aSigner(t)
	input := receiptTestInput()
	first, err := signer.SignReceipt(input)
	if err != nil {
		t.Fatalf("SignReceipt first: %v", err)
	}
	input.IssuanceKey = "  filing_receipt:return-1:1  "
	input.Taxpayer = " taxpayer-1 "
	input.ReturnType = " vat "
	input.PeriodStart = " 2026-12-01 "
	input.PeriodEnd = " 2027-01-01 "
	input.Digest = " " + strings.Repeat("ab", 32) + " "
	input.FiledOn = " 2027-01-05 "
	second, err := signer.SignReceipt(input)
	if err != nil {
		t.Fatalf("SignReceipt trimmed: %v", err)
	}
	if second.Serial != first.Serial || second.Compact != first.Compact {
		t.Fatalf("stable serial mismatch first=%+v second=%+v", first, second)
	}
}

func TestSignedReceiptRejectsForeignKeyAndTampering(t *testing.T) {
	t.Parallel()
	signer, pack := e9aSigner(t)
	seed := bytes.Repeat([]byte{0x02}, ed25519.SeedSize)
	otherPrivate := ed25519.NewKeyFromSeed(seed)
	otherPublic := otherPrivate.Public().(ed25519.PublicKey)
	otherPack := *pack
	otherPack.Credential.SigningSeed = hex.EncodeToString(seed)
	otherPack.Credential.PublicKey = hex.EncodeToString(otherPublic)
	otherSigner, err := NewSigner(&otherPack)
	if err != nil {
		t.Fatalf("other signer: %v", err)
	}
	original := signTestReceipt(t, signer)
	if _, err := VerifyReceipt(original.Compact, otherSigner.PublicKey()); err == nil {
		t.Fatal("receipt signed by another key verified, want failure")
	}
	foreign := signTestReceipt(t, otherSigner)
	if _, err := VerifyReceipt(foreign.Compact, signer.PublicKey()); err == nil {
		t.Fatal("foreign receipt verified with pack key, want failure")
	}
	for _, part := range []int{1, 2} {
		altered := mutateCompactPart(t, original.Compact, part)
		if altered == original.Compact {
			t.Fatal("tampering did not change the compact receipt")
		}
		if _, err := VerifyReceipt(altered, signer.PublicKey()); err == nil {
			t.Fatalf("receipt with altered part %d verified, want failure", part)
		}
	}
}

func mutateCompactPart(t *testing.T, compact string, index int) string {
	t.Helper()
	parts := strings.Split(compact, ".")
	if len(parts) != 3 {
		t.Fatalf("compact receipt parts = %d", len(parts))
	}
	part := []byte(parts[index])
	position := len(part) / 2
	if part[position] == 'A' {
		part[position] = 'B'
	} else {
		part[position] = 'A'
	}
	parts[index] = string(part)
	return strings.Join(parts, ".")
}

func TestSignedReceiptInputValidation(t *testing.T) {
	t.Parallel()
	signer, _ := e9aSigner(t)
	valid := receiptTestInput()
	var nilSigner *Signer
	if signed, err := nilSigner.SignReceipt(valid); err == nil || signed.Serial != "" {
		t.Fatalf("nil signer = %+v/%v, want error", signed, err)
	}
	if signed, err := (&Signer{}).SignReceipt(valid); err == nil || signed.Serial != "" {
		t.Fatalf("empty signer = %+v/%v, want error", signed, err)
	}
	cases := []struct {
		name   string
		mutate func(*ReceiptInput)
	}{
		{name: "blank issuance key", mutate: func(i *ReceiptInput) { i.IssuanceKey = " " }},
		{name: "blank taxpayer", mutate: func(i *ReceiptInput) { i.Taxpayer = " " }},
		{name: "blank return type", mutate: func(i *ReceiptInput) { i.ReturnType = " " }},
		{name: "blank period start", mutate: func(i *ReceiptInput) { i.PeriodStart = " " }},
		{name: "blank period end", mutate: func(i *ReceiptInput) { i.PeriodEnd = " " }},
		{name: "zero version", mutate: func(i *ReceiptInput) { i.Version = 0 }},
		{name: "blank digest", mutate: func(i *ReceiptInput) { i.Digest = " " }},
		{name: "zero filed at", mutate: func(i *ReceiptInput) { i.FiledAt = time.Time{} }},
		{name: "blank filed on", mutate: func(i *ReceiptInput) { i.FiledOn = " " }},
		{name: "unsupported kind", mutate: func(i *ReceiptInput) { i.Kind = "registration" }},
		{name: "invalid period start", mutate: func(i *ReceiptInput) { i.PeriodStart = invalidDateLiteral }},
		{name: "invalid period end", mutate: func(i *ReceiptInput) { i.PeriodEnd = invalidDateLiteral }},
		{name: "period end before start", mutate: func(i *ReceiptInput) { i.PeriodEnd = i.PeriodStart }},
		{name: "invalid filing day", mutate: func(i *ReceiptInput) { i.FiledOn = invalidDateLiteral }},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			input := valid
			tc.mutate(&input)
			if signed, err := signer.SignReceipt(input); err == nil || signed.Serial != "" || signed.Compact != "" {
				t.Fatalf("SignReceipt with %s = %+v/%v, want error", tc.name, signed, err)
			}
		})
	}
	failing := *signer
	failing.marshal = func(any) ([]byte, error) { return nil, errors.New("encode failed") }
	if signed, err := failing.SignReceipt(valid); err == nil || signed.Serial != "" {
		t.Fatalf("marshal failure = %+v/%v, want error", signed, err)
	}
}

func TestSignedReceiptVerifyErrorsAndDocumentRules(t *testing.T) {
	t.Parallel()
	signer, _ := e9aSigner(t)
	signed := signTestReceipt(t, signer)
	if _, err := VerifyReceipt(signed.Compact, nil); err == nil {
		t.Fatal("nil verification key = nil, want error")
	}
	if _, err := VerifyReceipt(signed.Compact, ed25519.PublicKey(make([]byte, ed25519.PublicKeySize-1))); err == nil {
		t.Fatal("short verification key = nil, want error")
	}
	parts := strings.Split(signed.Compact, ".")
	header := `{"alg":"EdDSA","typ":"vc+jwt","kid":"key-1"}`
	cases := []struct {
		name    string
		compact string
	}{
		{name: "empty", compact: ""},
		{name: "two parts", compact: "a.b"},
		{name: "four parts", compact: "a.b.c.d"},
		{name: "empty header", compact: "." + parts[1] + "." + parts[2]},
		{name: "empty payload", compact: parts[0] + ".." + parts[2]},
		{name: "empty signature", compact: parts[0] + "." + parts[1] + "."},
		{name: "malformed header", compact: "!!!!." + parts[1] + "." + parts[2]},
		{name: "malformed payload", compact: parts[0] + ".!!!!." + parts[2]},
		{name: "malformed signature encoding", compact: parts[0] + "." + parts[1] + ".!!!!"},
		{name: "short signature", compact: parts[0] + "." + parts[1] + "." + base64.RawURLEncoding.EncodeToString([]byte("abc"))},
		{name: "invalid header json", compact: base64.RawURLEncoding.EncodeToString([]byte("not json")) + "." + parts[1] + "." + parts[2]},
		{name: "wrong algorithm", compact: e9aSignRaw(t, signer, `{"alg":"none","typ":"vc+jwt","kid":"k"}`, "{}")},
		{name: "wrong type", compact: e9aSignRaw(t, signer, `{"alg":"EdDSA","typ":"jwt","kid":"k"}`, "{}")},
		{name: "blank kid", compact: e9aSignRaw(t, signer, `{"alg":"EdDSA","typ":"vc+jwt","kid":" "}`, "{}")},
		{name: "invalid signature", compact: parts[0] + "." + parts[1] + "." + base64.RawURLEncoding.EncodeToString(make([]byte, ed25519.SignatureSize))},
		{name: "invalid payload json", compact: e9aSignRaw(t, signer, header, "not json")},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if doc, err := VerifyReceipt(tc.compact, signer.PublicKey()); err == nil || doc.ID != "" {
				t.Fatalf("VerifyReceipt %s = %+v/%v, want error", tc.name, doc, err)
			}
		})
	}
	documentCases := []struct {
		name   string
		mutate func(*ReceiptDocument)
	}{
		{name: "missing context", mutate: func(d *ReceiptDocument) { d.Context = nil }},
		{name: "missing id", mutate: func(d *ReceiptDocument) { d.ID = "" }},
		{name: "missing issuer", mutate: func(d *ReceiptDocument) { d.Issuer = "" }},
		{name: "missing type", mutate: func(d *ReceiptDocument) { d.Type = nil }},
		{name: "missing verifiable type", mutate: func(d *ReceiptDocument) { d.Type = []string{"FilingReceiptCredential"} }},
		{name: "invalid validFrom", mutate: func(d *ReceiptDocument) { d.ValidFrom = "not-a-time" }},
		{name: "missing taxpayer", mutate: func(d *ReceiptDocument) { d.CredentialSubject.Taxpayer = "" }},
		{name: "missing return type", mutate: func(d *ReceiptDocument) { d.CredentialSubject.ReturnType = "" }},
		{name: "missing period start", mutate: func(d *ReceiptDocument) { d.CredentialSubject.PeriodStart = "" }},
		{name: "missing period end", mutate: func(d *ReceiptDocument) { d.CredentialSubject.PeriodEnd = "" }},
		{name: "zero version", mutate: func(d *ReceiptDocument) { d.CredentialSubject.Version = 0 }},
		{name: "missing digest", mutate: func(d *ReceiptDocument) { d.CredentialSubject.Digest = "" }},
		{name: "missing filed_at", mutate: func(d *ReceiptDocument) { d.CredentialSubject.FiledAt = "" }},
		{name: "missing filed_on", mutate: func(d *ReceiptDocument) { d.CredentialSubject.FiledOn = "" }},
		{name: "invalid filed_at", mutate: func(d *ReceiptDocument) { d.CredentialSubject.FiledAt = "not-a-time" }},
		{name: "invalid period start", mutate: func(d *ReceiptDocument) { d.CredentialSubject.PeriodStart = invalidDateLiteral }},
		{name: "invalid period end", mutate: func(d *ReceiptDocument) { d.CredentialSubject.PeriodEnd = invalidDateLiteral }},
		{name: "period end not after start", mutate: func(d *ReceiptDocument) {
			d.CredentialSubject.PeriodEnd = d.CredentialSubject.PeriodStart
		}},
		{name: "invalid filed_on", mutate: func(d *ReceiptDocument) { d.CredentialSubject.FiledOn = invalidDateLiteral }},
	}
	for _, tc := range documentCases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			doc := signed.Document
			tc.mutate(&doc)
			encoded, err := json.Marshal(doc)
			if err != nil {
				t.Fatalf("marshal case document: %v", err)
			}
			compact := e9aSignRaw(t, signer, header, string(encoded))
			if _, err := VerifyReceipt(compact, signer.PublicKey()); err == nil {
				t.Fatalf("VerifyReceipt %s = nil, want document validation error", tc.name)
			}
		})
	}
}

func TestSignedNewSignerRequiresFilingReceiptPolicy(t *testing.T) {
	t.Parallel()
	pack := e9aPack(t)
	cases := []struct {
		name   string
		mutate func(*countrypack.CredentialPolicy)
	}{
		{name: "missing filing receipt types", mutate: func(p *countrypack.CredentialPolicy) { p.FilingReceiptTypes = nil }},
		{name: "missing filing receipt prefix", mutate: func(p *countrypack.CredentialPolicy) { p.FilingReceiptSerialPrefix = "" }},
		{name: "missing fact of filing receipt types", mutate: func(p *countrypack.CredentialPolicy) { p.FactOfFilingReceiptTypes = nil }},
		{name: "missing fact of filing receipt prefix", mutate: func(p *countrypack.CredentialPolicy) { p.FactOfFilingReceiptSerialPrefix = "" }},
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
}
