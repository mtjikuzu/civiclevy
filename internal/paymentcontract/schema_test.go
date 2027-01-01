package paymentcontract

import (
	"errors"
	"strings"
	"testing"

	"github.com/mtjikuzu/civiclevy/internal/domain"
)

type refundApprovedV2 struct {
	header
	RefundReference string `json:"refund_reference"`
	Amount          string `json:"amount"`
	ApprovalNote    string `json:"approval_note"`
}

func (p refundApprovedV2) Subject() string { return p.RefundReference }

func (p *refundApprovedV2) validate(v *validator) {
	v.required("/refund_reference", p.RefundReference)
	v.money(amountPath, &p.Amount, false)
	v.required("/approval_note", p.ApprovalNote)
}

type paymentClearedV2Probe struct {
	header
	PaymentReference string `json:"payment_reference"`
}

func (p paymentClearedV2Probe) Subject() string { return p.PaymentReference }

func (p *paymentClearedV2Probe) validate(v *validator) {
	v.required("/payment_reference", p.PaymentReference)
}

func TestSchemasCoverActionsByVersion(t *testing.T) {
	t.Parallel()
	schemas := Schemas()
	if len(schemas) != 18 || len(schemas[ActionPaymentCleared]) != 2 || len(schemas["refund_interest_due"]) != 2 ||
		len(schemas[ActionPaymentProblemReported]) != 2 {
		t.Fatalf("schemas = %+v", schemas)
	}
	if _, ok := schemas[ActionPaymentCleared][2]; !ok {
		t.Fatal("cleared payment version 2 missing")
	}
	if _, ok := schemas["refund_interest_due"][2]; !ok {
		t.Fatal("refund interest version 2 missing")
	}
	if _, ok := schemas[ActionPaymentProblemReported][2]; !ok {
		t.Fatal("payment problem reported version 2 missing")
	}
	for action, def := range Instructions() {
		if got := schemas[action][1].Schema; got != def.Schema {
			t.Errorf("%s schema = %q, want %q", action, got, def.Schema)
		}
	}
	if _, ok := Instructions()[ActionPaymentCleared]; ok {
		t.Fatal("cleared payment leaked into instructions")
	}
	for action, versions := range schemas {
		if _, ok := versions[1]; !ok {
			t.Errorf("%s has no version 1", action)
		}
	}
}

func TestSchemaSetReadDispatchesVersions(t *testing.T) {
	t.Parallel()
	schemas := Schemas()
	schemas["refund_approved"][2] = Definition{Schema: "RefundApproved", New: func() Instruction { return &refundApprovedV2{} }}
	const v1 = `{"schema_id":"RefundApproved","schema_version":1,"refund_reference":"REF-1","amount":"25.50"}`
	const v2 = `{"schema_id":"RefundApproved","schema_version":2,"refund_reference":"REF-1","amount":"25.50","approval_note":"checked"}`
	first, err := schemas.Read("refund_approved", []byte(v1))
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := first.(*RefundAmount); !ok || first.Subject() != "REF-1" {
		t.Fatalf("version 1 = %T %+v", first, first)
	}
	second, err := schemas.Read("refund_approved", []byte(v2))
	if err != nil {
		t.Fatal(err)
	}
	approval, ok := second.(*refundApprovedV2)
	if !ok || approval.ApprovalNote != "checked" || approval.Subject() != "REF-1" {
		t.Fatalf("version 2 = %T %+v", second, second)
	}
	missingNote := `{"schema_id":"RefundApproved","schema_version":2,"refund_reference":"REF-1","amount":"25.50"}`
	for _, tc := range []struct {
		name, action, raw string
		want              error
	}{
		{"v2 schema validates", "refund_approved", missingNote, domain.ErrMalformedPayload},
		{"unregistered version", "refund_approved", `{"schema_id":"RefundApproved","schema_version":3,"refund_reference":"REF-1","amount":"25.50"}`, domain.ErrUnknownVersion},
		{"wrong schema id", "refund_approved", `{"schema_id":"Other","schema_version":2,"refund_reference":"REF-1","amount":"25.50"}`, domain.ErrMalformedPayload},
		{"wrong schema id v1", "refund_approved", `{"schema_id":"Other","schema_version":1,"refund_reference":"REF-1","amount":"25.50"}`, domain.ErrMalformedPayload},
		{"missing schema id", "refund_approved", `{"schema_version":1}`, domain.ErrMalformedPayload},
		{"missing version", "refund_approved", `{"schema_id":"RefundApproved"}`, domain.ErrMalformedPayload},
		{"bad json", "refund_approved", `{`, domain.ErrMalformedPayload},
		{"invalid payload", "refund_approved", `{"schema_id":"RefundApproved","schema_version":1,"refund_reference":"REF-1","amount":"0"}`, domain.ErrMalformedPayload},
		{"unknown action", "unknown", v1, ErrUnknownAction},
	} {
		if _, err := schemas.Read(tc.action, []byte(tc.raw)); !errors.Is(err, tc.want) {
			t.Errorf("%s: got %v, want %v", tc.name, err, tc.want)
		}
	}
	if _, err := Read("refund_approved", []byte(v1)); err != nil {
		t.Fatal(err)
	}
}

func TestReadPaymentClearedDispatch(t *testing.T) {
	t.Parallel()
	const v1 = `{"schema_id":"PaymentCleared","schema_version":1,"payment_reference":"PAY-2","amount":"12.00","currency":"example","value_date":"2026-12-24","channel":"cash","bank_account":"BANK-1"}`
	const v2 = `{"schema_id":"PaymentCleared","schema_version":2,"payment_reference":"PAY-2","amount":"12.00","currency":"example","value_date":"2026-12-24","channel":"cash","bank_account":"BANK-1","bank_entry_reference":"ENTRY-1"}`
	payment, err := ReadPaymentCleared([]byte(v1))
	if err != nil || payment.PaymentReference != "PAY-2" || payment.SchemaVersion != 1 ||
		payment.BankEntryReference != "" || !Valid(payment) {
		t.Fatalf("version 1 payment = %+v, err=%v", payment, err)
	}
	second, err := ReadPaymentCleared([]byte(v2))
	if err != nil || second.PaymentReference != "PAY-2" || second.SchemaVersion != 2 ||
		second.BankEntryReference != "ENTRY-1" || !Valid(second) {
		t.Fatalf("version 2 payment = %+v, err=%v", second, err)
	}
	optional := `{"schema_id":"PaymentCleared","schema_version":2,"payment_reference":"PAY-2","amount":"12.00","currency":"example","value_date":"2026-12-24","channel":"cash","bank_account":"BANK-1"}`
	if got, err := ReadPaymentCleared([]byte(optional)); err != nil || got.SchemaVersion != 2 || got.BankEntryReference != "" {
		t.Fatalf("optional bank reference = %+v, err=%v", got, err)
	}
	for _, tc := range []struct {
		name string
		raw  string
		want error
	}{
		{"future version", strings.Replace(v2, `"schema_version":2`, `"schema_version":3`, 1), domain.ErrUnknownVersion},
		{"blank bank reference", strings.Replace(v2, `"ENTRY-1"`, `" "`, 1), domain.ErrMalformedPayload},
		{"bank reference on version 1", strings.Replace(v1, "}", `,"bank_entry_reference":"ENTRY-1"}`, 1), domain.ErrMalformedPayload},
	} {
		if _, err := ReadPaymentCleared([]byte(tc.raw)); !errors.Is(err, tc.want) {
			t.Errorf("%s: got %v, want %v", tc.name, err, tc.want)
		}
	}
	schemas := Schemas()
	schemas[ActionPaymentCleared][2] = Definition{Schema: SchemaPaymentCleared, New: func() Instruction { return &paymentClearedV2Probe{} }}
	if _, err := schemas.ReadPaymentCleared([]byte(v2)); !errors.Is(err, domain.ErrMalformedPayload) {
		t.Fatalf("wrong schema type = %v", err)
	}
}
