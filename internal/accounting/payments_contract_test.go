package accounting

import (
	"errors"
	"strings"
	"testing"

	"github.com/mtjikuzu/civiclevy/internal/domain"
)

func TestReadPaymentClearedChecksContractBeforeReceiptIntake(t *testing.T) {
	t.Parallel()
	const raw = `{"schema_id":"PaymentCleared","schema_version":1,"payment_reference":"PAY-2","amount":"12.00","currency":"example","value_date":"2026-12-24","channel":"cash","bank_account":"BANK-1"}`
	p, err := ReadPaymentCleared([]byte(raw))
	if err != nil || p.Target != nil || p.PaymentReference != "PAY-2" {
		t.Fatalf("payment = %+v, err=%v", p, err)
	}
	withTarget := strings.Replace(raw, "}", `,"target":{"plan_reference":"PLAN-1"}}`, 1)
	if got, err := ReadPaymentCleared([]byte(withTarget)); err != nil || got.Target == nil || got.Target.PlanReference != "PLAN-1" {
		t.Fatalf("plan target = %+v, err=%v", got.Target, err)
	}
	for _, tc := range []struct {
		field, replacement string
		want               error
	}{
		{"PaymentCleared", "", domain.ErrMalformedPayload},
		{"PaymentCleared", "unknown", domain.ErrMalformedPayload},
		{`"schema_version":1`, `"schema_version":2`, domain.ErrUnknownVersion},
		{"PAY-2", " ", domain.ErrMalformedPayload},
		{"12.00", "0", domain.ErrMalformedPayload},
		{"2026-12-24", "2026-02-31", domain.ErrMalformedPayload},
		{"}", `,"target":{"tax_type":"vat"}}`, domain.ErrMalformedPayload},
		{"}", `,"target":{"purpose":" "}}`, domain.ErrMalformedPayload},
	} {
		_, err := ReadPaymentCleared([]byte(strings.Replace(raw, tc.field, tc.replacement, 1)))
		if !errors.Is(err, tc.want) {
			t.Errorf("replacing %s with %s: %v", tc.field, tc.replacement, err)
		}
	}
}

func TestInstructionRefusedNamesNonFilingInstruction(t *testing.T) {
	t.Parallel()
	const source = "urn:civiclevy:payments"
	const message = "payment_cleared"
	const reason = "instruction_reference_conflict"
	const reference = "PAY-9"
	r, err := BuildInstructionRefused(source, message, reference, reason)
	if err != nil || r.Schema() != domain.VersionOne(SchemaInstructionRefused) || r.Reference != reference || r.Reason != reason {
		t.Fatalf("refusal = %+v, err=%v", r, err)
	}
	for _, sender := range []string{"", "urn:civiclevy:filing"} {
		if _, err := BuildInstructionRefused(sender, message, reference, reason); !errors.Is(err, domain.ErrMalformedPayload) {
			t.Errorf("sender %q: %v", sender, err)
		}
	}
}
