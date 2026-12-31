package payments

import (
	"testing"
	"time"

	"github.com/mtjikuzu/civiclevy/internal/auth"
	"github.com/mtjikuzu/civiclevy/internal/clock"
	"github.com/mtjikuzu/civiclevy/internal/domain"
	"github.com/mtjikuzu/civiclevy/internal/testpack"
)

func TestRefundClaimCloseTransitions(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name       string
		state      string
		credit     string
		decision   refundDecision
		wantState  string
		wantCancel bool
		wantErr    bool
	}{
		{"withdraw reserved", refundReserved, "", refundDecisionWithdraw, RefundClaimStateWithdrawn, true, false},
		{"reject reserved", refundReserved, "", refundDecisionReject, RefundClaimStateRejected, true, false},
		{"withdraw submitted", refundSubmitted, "", refundDecisionWithdraw, RefundClaimStateWithdrawn, true, false},
		{"withdraw verifying hold", refundVerifying, "CR-1", refundDecisionWithdraw, RefundClaimStateWithdrawn, false, false},
		{"reject verifying hold", refundVerifying, "CR-1", refundDecisionReject, RefundClaimStateRejected, false, false},
		{"withdraw verifying risk", refundVerifying, "", refundDecisionWithdraw, RefundClaimStateWithdrawn, true, false},
		{"withdraw pending approval", refundPendingApproval, "", refundDecisionWithdraw, RefundClaimStateWithdrawn, true, false},
		{"reject pending approval", refundPendingApproval, "", refundDecisionReject, RefundClaimStateRejected, true, false},
		{"approved", refundApproved, "", refundDecisionWithdraw, "", false, true},
		{"approved pending set off", "approved_pending_set_off", "", refundDecisionReject, "", false, true},
		{"refused", refundRefused, "", refundDecisionWithdraw, "", false, true},
		{"already withdrawn", RefundClaimStateWithdrawn, "", refundDecisionWithdraw, "", false, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			before := RefundClaim{State: tc.state, Revision: 1, CreditReference: tc.credit}
			after, cancel, err := before.close(tc.decision)
			if tc.wantErr {
				if conflictReason(err) != domain.ReasonInvalidState || after.State != "" || cancel {
					t.Fatalf("close = %+v, %t, %v", after, cancel, err)
				}
				return
			}
			if err != nil || after.State != tc.wantState || cancel != tc.wantCancel ||
				after.cancellationPending != tc.wantCancel || after.CreditReference != "" || after.Revision != 2 {
				t.Fatalf("after = %+v, cancel = %t, err = %v", after, cancel, err)
			}
		})
	}
}

func TestRefundCloseDecisionByRole(t *testing.T) {
	t.Parallel()
	pack, err := testpack.Default(clock.NewFixedClock(time.Date(2026, 12, 15, 12, 0, 0, 0, time.UTC)))
	if err != nil {
		t.Fatal(err)
	}
	s := refundClaims{pack: pack}
	for _, tc := range []struct {
		name  string
		actor auth.Principal
		want  refundDecision
	}{
		{"claimant", payoutOwner(), refundDecisionWithdraw},
		{"refund officer", auth.Principal{ID: "officer", Roles: []auth.Role{RoleRefundOfficer}}, refundDecisionReject},
		{"refund approver", auth.Principal{ID: "approver", Roles: []auth.Role{RoleRefundApprover}}, refundDecisionReject},
	} {
		if got := s.decisionFor(tc.actor); got != tc.want {
			t.Errorf("%s decision = %s, want %s", tc.name, got, tc.want)
		}
	}
	if refundClosed(refundSubmitted) || !refundClosed(RefundClaimStateWithdrawn) ||
		!refundClosed(RefundClaimStateRejected) || !refundClosed(RefundClaimStateReturned) {
		t.Fatal("closed state classification is wrong")
	}
}
