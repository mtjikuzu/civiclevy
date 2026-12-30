package payments

import (
	"errors"
	"strings"
	"testing"

	"github.com/mtjikuzu/civiclevy/internal/domain"
	"github.com/mtjikuzu/civiclevy/internal/paymentcontract"
)

const (
	readyReference = "RFC-1"
	readyVoucher   = "V-1"
	readyJSON      = `{"schema_id":"RefundReady","schema_version":1,"refund_reference":"RFC-1","set_offs":[],"net_residual":"110.00","voucher_number":"V-1"}`
)

func TestDecodeRefundReady(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, body string
		want       error
	}{
		{"no debt", readyJSON, nil},
		{"bad JSON", "{", domain.ErrMalformedPayload},
		{"wrong version", strings.Replace(readyJSON, "version\":1", "version\":2", 1), domain.ErrUnknownVersion},
		{"wrong subject", strings.Replace(readyJSON, readyReference, "RFC-2", 1), domain.ErrMalformedPayload},
		{"missing voucher", strings.Replace(readyJSON, readyVoucher, " ", 1), domain.ErrMalformedPayload},
		{"missing debts", strings.Replace(readyJSON, "[]", "null", 1), domain.ErrMalformedPayload},
		{"missing residual", strings.Replace(readyJSON, refundApprovalTestAmount, "", 1), domain.ErrMalformedPayload},
	} {
		event := answerTestEvent(RefundReadyAction, answerEventOne, tc.body)
		event.Subject = readyReference
		a, keep, err := decodeInstructionAnswer(event)
		if !errors.Is(err, tc.want) || keep != (tc.want == nil) {
			t.Errorf("%s: got %+v, %v", tc.name, a, err)
		}
	}
}

func TestRefundReadyRequiresExactReconciliation(t *testing.T) {
	t.Parallel()
	pack := refundReadPack(t)
	before := RefundClaim{State: refundApproved, Reference: readyReference, Revision: 5,
		Currency: pack.Currency, fractionalDigits: pack.FractionalDigits, Amount: refundApprovalTestAmount, ApprovedBySystem: true}
	line := func(ref, amount string) paymentcontract.LiabilityAmount {
		return paymentcontract.LiabilityAmount{LiabilityReference: ref, Amount: amount}
	}
	const debt = "LIA-1"
	for _, tc := range []struct {
		name, residual, state string
		lines                 []paymentcontract.LiabilityAmount
	}{
		{"no debt", before.Amount, RefundClaimStateAwaitingFunding, []paymentcontract.LiabilityAmount{}},
		{"all debt", "0.00", RefundClaimStateSettledBySetOff, []paymentcontract.LiabilityAmount{line(debt, before.Amount)}},
		{"different debts", "10.00", RefundClaimStateAwaitingFunding, []paymentcontract.LiabilityAmount{line(debt, "75.00"), line("LIA-2", "25.00")}},
		{"duplicate", "10.00", "", []paymentcontract.LiabilityAmount{line(debt, "75.00"), line(debt, "25.00")}},
		{"blank debt", "10.00", "", []paymentcontract.LiabilityAmount{line(" ", "100.00")}},
		{"zero line", before.Amount, "", []paymentcontract.LiabilityAmount{line(debt, "0.00")}},
		{"bad scale", "10.00", "", []paymentcontract.LiabilityAmount{line(debt, "100.001")}},
		{"too much", "0.00", "", []paymentcontract.LiabilityAmount{line(debt, "110.01")}},
		{"missing cent", "0.00", "", []paymentcontract.LiabilityAmount{line(debt, "109.99")}},
		{"negative residual", "-1.00", "", []paymentcontract.LiabilityAmount{}},
	} {
		a := InstructionAnswer{Message: instructionRefundApproved, Reference: before.Reference,
			Outcome: InstructionStateAnswered, VoucherNumber: readyVoucher, SetOffs: tc.lines, NetResidual: tc.residual}
		got, _, err := before.transitionSetOff(pack, a)
		if tc.state == "" {
			if !errors.Is(err, domain.ErrMalformedPayload) {
				t.Errorf("%s: expected invalid payload, got %+v, %v", tc.name, got, err)
			}
		} else if err != nil || got.State != tc.state || got.Revision != 6 || !got.ApprovedBySystem {
			t.Errorf("%s: got %+v, %v", tc.name, got, err)
		}
	}
}

func TestRefundApprovalAnswerGuards(t *testing.T) {
	t.Parallel()
	pack := refundReadPack(t)
	before := RefundClaim{State: refundApproved, Reference: readyReference, Currency: pack.Currency, fractionalDigits: pack.FractionalDigits,
		Amount: refundApprovalTestAmount, ApprovedBySystem: true}
	answer := InstructionAnswer{Message: instructionRefundApproved, Reference: before.Reference,
		Outcome: InstructionStateAnswered, NetResidual: before.Amount, VoucherNumber: readyVoucher,
		SetOffs: []paymentcontract.LiabilityAmount{}}
	for _, tc := range []struct {
		name   string
		change func(*RefundClaim, *InstructionAnswer)
		want   error
	}{
		{"not approved", func(c *RefundClaim, _ *InstructionAnswer) { c.State = refundReserved }, domain.ErrConflict},
		{"wrong reference", func(_ *RefundClaim, a *InstructionAnswer) { a.Reference = "other" }, domain.ErrConflict},
		{"generic acknowledgement", func(_ *RefundClaim, a *InstructionAnswer) { a.SetOffs = nil }, domain.ErrMalformedPayload},
		{"refusal without reason", func(_ *RefundClaim, a *InstructionAnswer) { a.Outcome = InstructionStateRefused }, domain.ErrMalformedPayload},
		{"currency changed", func(c *RefundClaim, _ *InstructionAnswer) { c.Currency = "other" }, domain.ErrUnavailable},
		{"invalid amount", func(c *RefundClaim, _ *InstructionAnswer) { c.Amount = "" }, domain.ErrUnavailable},
	} {
		c, a := before, answer
		tc.change(&c, &a)
		if _, _, err := c.transitionSetOff(pack, a); !errors.Is(err, tc.want) {
			t.Errorf("%s: got %v, want %v", tc.name, err, tc.want)
		}
	}
	answer.Outcome, answer.Reason = InstructionStateRefused, "invalid_reservation"
	next, _, err := before.transitionSetOff(pack, answer)
	if err != nil || next.ApprovedBySystem || next.RefusalReason != answer.Reason || next.State != refundPendingApproval {
		t.Fatalf("system approval refused = %+v, %v", next, err)
	}
}
