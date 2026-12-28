package credential

import (
	"testing"
	"time"

	"github.com/mtjikuzu/civiclevy/internal/store/storetest"
)

func TestF0qSignerValidityUsesLocalDay(t *testing.T) {
	t.Parallel()

	pack := e9aPack(t)
	pack.Timezone = "Etc/GMT-2"
	signer, err := NewSigner(pack)
	if err != nil {
		t.Fatalf("new signer: %v", err)
	}
	issuedAt := time.Date(2027, time.January, 20, 22, 0, 1, 0, time.UTC)
	signed, err := signer.Sign(IssueInput{
		Kind: KindTaxType, IssuanceKey: "f0q:local-day", Taxpayer: "payer", TIN: "TIN-1",
		TaxType: "vat", RegistrationReference: "reg-1", EffectiveDate: "2027-01-21", IssuedAt: issuedAt,
	})
	if err != nil {
		t.Fatalf("sign: %v", err)
	}
	if signed.Document.ValidUntil != "2028-01-20T23:59:59Z" {
		t.Fatalf("validUntil = %q, want 2028-01-20T23:59:59Z", signed.Document.ValidUntil)
	}
}

func TestF0qVerificationUsesLocalDay(t *testing.T) {
	t.Parallel()

	st := storetest.NewRegistry(t)
	const taxpayer = "f0q-verify-owner"
	seedTaxpayer(t, st, taxpayer)
	pack := e9aPack(t)
	pack.Timezone = "Etc/GMT-2"
	signer, err := NewSigner(pack)
	if err != nil {
		t.Fatalf("new signer: %v", err)
	}
	record, err := IssueSigned(t.Context(), st, e9aSignedIssueRequest(t, signer, "f0q:verify", taxpayer), testNow)
	if err != nil {
		t.Fatalf("issue signed: %v", err)
	}
	if _, err := st.Exec(t.Context(), `UPDATE issued_credential SET valid_until = '2027-01-20T23:59:59Z' WHERE serial = $1`, record.Serial); err != nil {
		t.Fatalf("set valid_until: %v", err)
	}
	before, err := signer.verifySerial(t.Context(), st, record.Serial, time.Date(2027, time.January, 20, 21, 59, 58, 0, time.UTC))
	if err != nil || !before.Current || before.Lapsed {
		t.Fatalf("verification before local midnight = %+v/%v, want current", before, err)
	}
	after, err := signer.verifySerial(t.Context(), st, record.Serial, time.Date(2027, time.January, 20, 22, 0, 1, 0, time.UTC))
	if err != nil || after.Current || !after.Lapsed {
		t.Fatalf("verification after local midnight = %+v/%v, want lapsed", after, err)
	}
}
