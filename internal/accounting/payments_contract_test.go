package accounting

import (
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/mtjikuzu/civiclevy/internal/domain"
	"github.com/mtjikuzu/civiclevy/internal/paymentcontract"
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
	advanceTarget := strings.Replace(raw, "}", `,"target":{"registration_reference":"CLREG-1","tax_type":"vat","purpose":"advance","period_start":"2026-01-01","period_end":"2027-01-01"}}`, 1)
	if got, err := ReadPaymentCleared([]byte(advanceTarget)); err != nil || got.Target == nil ||
		got.Target.Purpose != "advance" || got.Target.PeriodStart != "2026-01-01" || got.Target.PeriodEnd != "2027-01-01" {
		t.Fatalf("advance target = %+v, err=%v", got.Target, err)
	}
	withPeriod := strings.Replace(raw, "}", `,"target":{"registration_reference":"REG-1","tax_type":"vat","period_start":"2026-03-01","period_end":"2026-04-01"}}`, 1)
	if got, err := ReadPaymentCleared([]byte(withPeriod)); err != nil || got.Target == nil ||
		got.Target.PeriodStart != "2026-03-01" || got.Target.PeriodEnd != "2026-04-01" {
		t.Fatalf("period target = %+v, err=%v", got.Target, err)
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
		{"}", `,"settled_amount":"0"}`, domain.ErrMalformedPayload},
		{"2026-12-24", "2026-02-31", domain.ErrMalformedPayload},
		{"}", `,"target":{"tax_type":"vat"}}`, domain.ErrMalformedPayload},
		{"}", `,"target":{"purpose":" "}}`, domain.ErrMalformedPayload},
		{"}", `,"target":{"registration_reference":"REG-1","tax_type":"vat","purpose":"advance"}}`, domain.ErrMalformedPayload},
		{"}", `,"target":{"registration_reference":"REG-1","tax_type":"vat","period_start":"2026-03-01"}}`, domain.ErrMalformedPayload},
		{"}", `,"target":{"registration_reference":"REG-1","tax_type":"vat","period_start":"2026-04-01","period_end":"2026-03-01"}}`, domain.ErrMalformedPayload},
		{"}", `,"target":{"period_start":"2026-03-01","period_end":"2026-04-01"}}`, domain.ErrMalformedPayload},
		{"}", `,"target":{"registration_reference":"REG-1","tax_type":"vat","period_start":"2026-02-31","period_end":"2026-04-01"}}`, domain.ErrMalformedPayload},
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

func TestInstructionAppliedEchoesMessageAndReferences(t *testing.T) {
	t.Parallel()
	const message = "refund_cancelled"
	const reference = "REF-9"
	const subject = "PAY-9"
	a, err := BuildInstructionApplied(message, reference, subject)
	if err != nil || a.Schema() != domain.VersionOne(SchemaInstructionApplied) ||
		a.Message != message || a.Reference != reference || a.Subject != subject {
		t.Fatalf("applied = %+v, err=%v", a, err)
	}
	for _, blank := range [][3]string{
		{"", reference, subject}, {message, "", subject}, {message, reference, ""}, {" ", reference, subject},
	} {
		if _, err := BuildInstructionApplied(blank[0], blank[1], blank[2]); !errors.Is(err, domain.ErrMalformedPayload) {
			t.Errorf("blank fields %v: %v", blank, err)
		}
	}
}

func TestPaymentProblemClosedOutcomes(t *testing.T) {
	t.Parallel()
	for _, outcome := range []string{ProblemClosedReversed, ProblemClosedNoReversal} {
		closed, err := BuildPaymentProblemClosed("PAY-12", "PP-7", outcome)
		if err != nil || closed.Schema() != domain.VersionOne(SchemaPaymentProblemClosed) ||
			closed.PaymentReference != "PAY-12" || closed.ProblemReference != "PP-7" || closed.Outcome != outcome {
			t.Fatalf("closed = %+v, err=%v", closed, err)
		}
	}
	for _, tc := range [][3]string{
		{"", "PP-7", ProblemClosedNoReversal}, {"PAY-12", "", ProblemClosedNoReversal},
		{"PAY-12", "PP-7", ""}, {"PAY-12", "PP-7", "other"},
	} {
		if _, err := BuildPaymentProblemClosed(tc[0], tc[1], tc[2]); !errors.Is(err, domain.ErrMalformedPayload) {
			t.Errorf("closed %v: %v", tc, err)
		}
	}
}

func TestPaymentInstructionSourceVersionAndShape(t *testing.T) {
	t.Parallel()
	const approval = "refund_approved"
	const raw = `{"schema_id":"RefundApproved","schema_version":1,"refund_reference":"REF-2","amount":"25.50"}`
	for action := range paymentcontract.Instructions() {
		if _, err := ReadPaymentInstruction(testFiling, action, []byte(raw)); !errors.Is(err, ErrSourceNotAuthorised) {
			t.Errorf("%s from Filing: %v", action, err)
		}
	}
	for _, tc := range []struct {
		action, data string
		want         error
	}{
		{"unknown", raw, ErrKindUnknown},
		{approval, raw, nil},
		{approval, "{}", domain.ErrMalformedPayload},
		{approval, strings.Replace(raw, "25.50", "0", 1), domain.ErrMalformedPayload},
		{approval, strings.Replace(raw, `"schema_version":1`, `"schema_version":2`, 1), domain.ErrUnknownVersion},
		{"refund_failed", raw, domain.ErrMalformedPayload},
	} {
		_, err := ReadPaymentInstruction(testPayments, tc.action, []byte(tc.data))
		if !errors.Is(err, tc.want) {
			t.Errorf("%s %s: got %v, want %v", tc.action, tc.data, err, tc.want)
		}
	}
}

func TestRefundJournalRetainsReplyIdentity(t *testing.T) {
	t.Parallel()
	for _, id := range []string{"RefundSettled", "RefundReturned"} {
		var reply RefundJournal
		raw := `{"schema_id":"` + id + `","schema_version":1,"refund_reference":"REF-1","journal_reference":"JRN-1"}`
		if err := json.Unmarshal([]byte(raw), &reply); err != nil || reply.Schema() != domain.VersionOne(id) {
			t.Errorf("reply %s = %+v, err=%v", id, reply, err)
		}
	}
}
