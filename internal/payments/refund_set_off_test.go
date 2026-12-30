package payments

import (
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/mtjikuzu/civiclevy/internal/accountingcontract"
	"github.com/mtjikuzu/civiclevy/internal/domain"
	"github.com/mtjikuzu/civiclevy/internal/paymentcontract"
)

func TestRefundApprovalRefusalAllowsFreshDecisionAndIgnoresOldAnswers(t *testing.T) {
	t.Parallel()
	rt := newRefundApprovalRuntime(t, refundApprovalTestAmount, false)
	claim := rt.reserve(t, rt.open(t, payoutOwner(), refundApprovalTestAmount))
	approve := func(actor string) RefundClaim {
		t.Helper()
		rt.recommend(t, refundOfficer("maker"), claim.Reference, refundRecommendationWhy)
		return rt.decide(t, refundApprover(actor), claim.Reference,
			RefundDecisionRequest{Decision: RefundDecisionApprove, Rationale: refundApprovalReason})
	}
	approved := approve("first")
	const reason = "reservation_unknown"
	refusal := answerTestEvent(accountingcontract.ActionInstructionRefused, "refusal-1",
		fmt.Sprintf(`{"schema_id":"InstructionRefused","schema_version":1,"source":%q,"message":%q,"reference":%q,"reason":%q}`,
			Source, instructionRefundApproved, claim.Reference, reason))
	refusal.Subject = claim.Reference
	if err := rt.consumer.Consume(t.Context(), refusal); err != nil {
		t.Fatal(err)
	}
	pending := rt.readClaim(t, payoutOwner(), claim.Reference)
	if pending.State != refundPendingApproval || pending.Revision != approved.Revision+1 || pending.RefusalReason != reason {
		t.Fatalf("refusal = %+v", pending)
	}
	reapproved := approve("second")
	if err := rt.consumer.Consume(t.Context(), refusal); err != nil {
		t.Fatal(err)
	}
	checkSetOffRedelivery(t, rt, reapproved)
}

func checkSetOffRedelivery(t *testing.T, rt *refundApprovalRuntime, approved RefundClaim) {
	t.Helper()
	ready := answerTestEvent(RefundReadyAction, "ready-2", strings.Replace(readyJSON, readyReference, approved.Reference, 1))
	ready.Subject = approved.Reference
	ready.Data = []byte(strings.Replace(string(ready.Data), "[]",
		`[{"liability_reference":"LIA-2","amount":"70.00"},{"liability_reference":"LIA-1","amount":"30.00"}]`, 1))
	if err := rt.consumer.Consume(t.Context(), ready); !errors.Is(err, domain.ErrMalformedPayload) {
		t.Fatalf("unbalanced reply = %v", err)
	}
	ready.Data = []byte(strings.Replace(string(ready.Data), approved.Amount, "10.00", 1))
	for range 2 {
		if err := rt.consumer.Consume(t.Context(), ready); err != nil {
			t.Fatal(err)
		}
	}
	got := rt.readClaim(t, payoutOwner(), approved.Reference)
	want := []paymentcontract.LiabilityAmount{
		{LiabilityReference: "LIA-2", Amount: "70.00"}, {LiabilityReference: "LIA-1", Amount: "30.00"},
	}
	if got.Revision != approved.Revision+1 || got.State != RefundClaimStateAwaitingFunding ||
		got.RefusalReason != "" || got.NetResidual != "10.00" || got.VoucherNumber != readyVoucher || !slices.Equal(got.SetOffs, want) {
		t.Fatalf("claim after replay = %+v", got)
	}
	var notice RefundSetOffNotified
	err := rt.store.QueryRow(t.Context(), `SELECT data FROM payments.outbox
		WHERE event_type=$1 AND subject=$2 AND revision=$3`, RefundSetOffNotifiedType, got.Reference, got.Revision).Scan(&notice)
	if err != nil || notice.PayloadSchema != domain.VersionOne(SchemaRefundSetOffNotified) ||
		notice.RefundReference != got.Reference || notice.TaxpayerReference != got.TaxpayerReference ||
		notice.VoucherNumber != got.VoucherNumber || notice.NetResidual != got.NetResidual || !slices.Equal(notice.SetOffs, want) {
		t.Fatalf("notice = %+v, %v", notice, err)
	}
}

func TestRefundApprovalStorageErrors(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	claims := refundClaims{pack: refundReadPack(t)}
	failure := errors.New("claim unavailable")
	tx := riskFailTx{queryErr: failure, queryRowErr: failure}
	a := InstructionAnswer{Message: instructionRefundApproved, Reference: readyReference}
	if err := claims.answerApproval(ctx, tx, a); !errors.Is(err, failure) {
		t.Fatalf("claim lock = %v", err)
	}
	if _, err := loadRefundSetOffs(ctx, tx, RefundClaim{Reference: a.Reference}); !errors.Is(err, failure) {
		t.Fatalf("set-off read = %v", err)
	}
	if err := appendRefundApprovedInstruction(ctx, tx, RefundClaim{Reference: a.Reference}, historyInstant); !errors.Is(err, failure) {
		t.Fatalf("approval attempt = %v", err)
	}
	if err := claims.answerApproval(ctx, riskFailTx{queryRowErr: domain.ErrNotFound}, a); err != nil {
		t.Fatalf("unrelated instruction = %v", err)
	}
	if err := recordRefundSetOffs(ctx, tx, RefundClaim{}, nil); err != nil {
		t.Fatalf("empty set-off = %v", err)
	}
}
