package payments

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/domain"
	"github.com/mtjikuzu/civiclevy/internal/store"
)

const (
	mobileReceiptNumber = "+254712345678"
	mobileMoneyChannel  = "mobile_money"
)

func TestCallbackPayerSealsOnlyMobileMoneyNumbers(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name, kind, payer, provider string
		wantPayer, wantNumber       string
	}{
		{"mobile number", mobileMoneyChannel, mobileReceiptNumber, "MOMO-1", "*********5678", mobileReceiptNumber},
		{"short mobile number", mobileMoneyChannel, "1234", "MOMO-2", "****", "1234"},
		{"mobile without payer", mobileMoneyChannel, "", "MOMO-3", "MOMO-3", ""},
		{"bank transfer keeps payer", "bank_transfer", "Example payer", "BANK-1", "Example payer", ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			payer, number := callbackPayer(tc.kind, tc.payer, tc.provider)
			if payer != tc.wantPayer || number != tc.wantNumber {
				t.Fatalf("callbackPayer = %q/%q, want %q/%q",
					payer, number, tc.wantPayer, tc.wantNumber)
			}
		})
	}
}

func TestMobileMoneyCallbackSealsPayerNumberAndReceiptPublishesSMSRecipient(t *testing.T) {
	t.Parallel()
	f := newReceiptTestFixture(t)
	order := seedMobileReceiptOrder(t, f)
	paymentReference := postMobileReceiptCallback(t, f.pay, order.Reference, mobileReceiptNumber)
	rowJSON, cipher := readStoredPaymentRow(t, f, paymentReference)
	if len(cipher) == 0 {
		t.Fatal("payer number cipher is empty")
	}
	if strings.Contains(rowJSON, mobileReceiptNumber) {
		t.Fatalf("payment row exposes the paying number: %s", rowJSON)
	}
	assertSealedPayerNumber(t, f, cipher, mobileReceiptNumber)
	part := mobileReceiptPart(t, f, paymentReference)
	consumeReceiptOutcome(t, f, outcomeEvent(PaymentAllocatedAction, part.Reference,
		outcomeAllocatedData(part.Reference, "400.00")))
	view := readReceiptOK(t, f, paymentReference)
	payload := readReceiptedEvent(t, f, view.Number)
	assertMobileReceiptedPayload(t, f, payload, view, order.Reference)
	assertNumberAbsentFromOutbox(t, f, mobileReceiptNumber)
}

func seedMobileReceiptOrder(t *testing.T, f receiptTestFixture) storedPaymentOrder {
	t.Helper()
	receiver, _, _ := orderReceiver(t, f.st)
	orderSeedFact(t, receiver, orderSeedFactInput{
		Ref: liabilityTestRef, Account: liabilityTestAccount, Registration: liabilityTestReg,
		TaxType: orderTestVAT, Due: "2026-04-24", Settlement: "open", Amount: "1200.00",
	})
	return orderByLiability(t, f.st, liabilityTestRef)
}

func postMobileReceiptCallback(t *testing.T, svc *PaymentService, orderReference, number string) string {
	t.Helper()
	const providerReference = "MOMO-1"
	raw := []byte(fmt.Sprintf(`{"provider_reference":%q,"amount":"400.00","channel":%q,`+
		`"payment_reference":%q,"payer_reference":%q}`,
		providerReference, mobileMoneyChannel, orderReference, number))
	now := svc.clock.Now().UTC()
	event := providerEvent{
		parsedProviderCallback: parsedProviderCallback{
			ProviderReference: providerReference, AmountMinor: 40000,
			CanonicalBody: raw, Channel: mobileMoneyChannel,
			PaymentReference: orderReference, PayerReference: number,
		},
		Provider: "example_mobile", ContentSHA256: callbackContentSHA256(raw),
		Signature: "test-signature", SignedAt: now, ReceivedAt: now,
	}
	if _, err := recordProviderEvent(t.Context(), svc, event); err != nil {
		t.Fatalf("record mobile callback: %v", err)
	}
	var reference string
	err := svc.store.QueryRow(t.Context(), `SELECT payment_reference FROM payments.payment_part
		WHERE provider = 'example_mobile' AND provider_reference = $1`, providerReference).Scan(&reference)
	if err != nil {
		t.Fatalf("read mobile payment reference: %v", err)
	}
	return reference
}

func readStoredPaymentRow(t *testing.T, f receiptTestFixture, reference string) (string, []byte) {
	t.Helper()
	var rowJSON string
	var cipher []byte
	err := f.st.QueryRow(t.Context(), `SELECT row_to_json(p)::text, p.payer_number_cipher
		FROM payments.payment p WHERE p.reference = $1`, reference).Scan(&rowJSON, &cipher)
	if err != nil {
		t.Fatalf("read payment row: %v", err)
	}
	return rowJSON, cipher
}

func assertSealedPayerNumber(t *testing.T, f receiptTestFixture, cipher []byte, number string) {
	t.Helper()
	plain, err := store.ProfileKey(f.st).Open(cipher)
	if err != nil || string(plain) != number {
		t.Fatalf("opened payer number = %q, %v; want %q", plain, err, number)
	}
}

func mobileReceiptPart(t *testing.T, f receiptTestFixture, reference string) PaymentPart {
	t.Helper()
	row, found, err := loadPaymentByReference(t.Context(), f.st, reference)
	if err != nil || !found {
		t.Fatalf("load mobile payment failed found=%v err=%v", found, err)
	}
	view, err := paymentView(row)
	if err != nil || len(view.Parts) != 1 {
		t.Fatalf("mobile payment view=%+v err=%v", view, err)
	}
	if view.PayerReference == mobileReceiptNumber || !strings.Contains(view.PayerReference, "5678") {
		t.Fatalf("mobile payment payer reference = %q", view.PayerReference)
	}
	return view.Parts[0]
}

func assertMobileReceiptedPayload(t *testing.T, f receiptTestFixture, payload PaymentReceipted,
	view PaymentReceiptView, orderReference string,
) {
	t.Helper()
	wantURL := f.pack.Credential.PublicOrigin() + "/api/v1/payment-receipts/" +
		view.Number + "/verification"
	if payload.ReceiptReference != view.Number || payload.PaymentReference != orderReference ||
		payload.Amount != "400.00" || payload.VerificationURL != wantURL ||
		payload.RecipientCipher == "" {
		t.Fatalf("mobile receipted payload = %+v, want URL %q", payload, wantURL)
	}
	sealed, err := base64.StdEncoding.DecodeString(payload.RecipientCipher)
	if err != nil {
		t.Fatalf("decode recipient cipher: %v", err)
	}
	assertSealedPayerNumber(t, f, sealed, mobileReceiptNumber)
}

func assertNumberAbsentFromOutbox(t *testing.T, f receiptTestFixture, number string) {
	t.Helper()
	var count int
	err := f.st.QueryRow(t.Context(), `SELECT count(*) FROM payments.outbox
		WHERE data::text LIKE '%' || $1 || '%' OR envelope::text LIKE '%' || $1 || '%'`,
		number).Scan(&count)
	if err != nil || count != 0 {
		t.Fatalf("outbox rows exposing paying number = %d, %v", count, err)
	}
}

func TestPaymentReceiptedPublishesMobileSMSWithoutKnownTaxpayer(t *testing.T) {
	t.Parallel()
	f := newReceiptTestFixture(t)
	order := seedMobileReceiptOrder(t, f)
	paymentReference := postMobileReceiptCallback(t, f.pay, order.Reference, mobileReceiptNumber)
	err := f.st.WithTx(t.Context(), func(ctx context.Context, tx pgx.Tx) error {
		row, found, err := lockPaymentByReference(ctx, tx, paymentReference)
		if err != nil || !found {
			t.Fatalf("lock mobile payment found=%v err=%v", found, err)
		}
		issuer := paymentReceiptIssuer{
			pack: f.pack, signer: f.signer,
			taxpayers: failingReceiptTaxpayers{err: domain.ErrNotFound},
		}
		return issuer.publishReceipted(ctx, tx, row, PaymentReceiptDocument{
			Number: "payment-receipt-000777", Amount: "400.00",
			Currency: "example", ValueDate: paymentTestDay,
		}, historyInstant)
	})
	if err != nil {
		t.Fatalf("publish without taxpayer: %v", err)
	}
	var raw []byte
	if err := f.st.QueryRow(t.Context(), `SELECT data FROM payments.outbox
		WHERE event_type = $1 AND subject = $2`, PaymentReceiptedType,
		"payment-receipt-000777").Scan(&raw); err != nil {
		t.Fatal(err)
	}
	var payload PaymentReceipted
	if err := json.Unmarshal(raw, &payload); err != nil {
		t.Fatal(err)
	}
	if payload.RecipientCipher == "" || payload.TaxpayerReference != "" ||
		payload.RegistrationReference != "" || payload.AccountReference != "" {
		t.Fatalf("standalone mobile receipted payload = %+v", payload)
	}
	assertNumberAbsentFromOutbox(t, f, mobileReceiptNumber)
}

func TestSealPaymentPayerNumberRequiresKeyForNonEmptyNumber(t *testing.T) {
	t.Parallel()
	if sealed, err := sealPaymentPayerNumber(nil, ""); err != nil || sealed != nil {
		t.Fatalf("empty payer number = %v, %v", sealed, err)
	}
	if _, err := sealPaymentPayerNumber(nil, mobileReceiptNumber); err == nil {
		t.Fatal("payer number sealed without a key")
	}
}
