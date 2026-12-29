package payments_test

import (
	"testing"

	"github.com/mtjikuzu/civiclevy/internal/payments"
)

func TestPaymentReceiptedContractIdentifiers(t *testing.T) {
	t.Parallel()
	payload := payments.PaymentReceipted{ReceiptReference: "RCT-1"}
	if payload.Subject() != payload.ReceiptReference {
		t.Fatalf("subject = %q", payload.Subject())
	}
	if payments.PaymentReceiptedType != "io.civiclevy.payments.payment_receipted" ||
		payments.SchemaPaymentReceipted != "PaymentReceipted" {
		t.Fatalf("receipted identifiers = %q %q", payments.PaymentReceiptedType, payments.SchemaPaymentReceipted)
	}
}
