package payments

import (
	"errors"
	"testing"

	"github.com/mtjikuzu/civiclevy/internal/auth"
	"github.com/mtjikuzu/civiclevy/internal/domain"
)

func TestPaymentCancellationReasonValidation(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name    string
		raw     string
		want    string
		pointer string
		reason  string
	}{
		{"trimmed", "  Duplicate intake  ", "Duplicate intake", "", ""},
		{"empty", "", "", paymentCancellationReasonPoint, paymentCancellationReasonCode},
		{"blank", "   ", "", paymentCancellationReasonPoint, paymentCancellationReasonCode},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got, issue := paymentCancellationReason(tc.raw)
			if tc.reason == "" {
				if got != tc.want || issue != nil {
					t.Fatalf("reason = %q issue = %+v", got, issue)
				}
				return
			}
			if got != "" || issue == nil || issue.Pointer != tc.pointer || issue.Reason != tc.reason {
				t.Fatalf("reason = %q issue = %+v", got, issue)
			}
		})
	}
}

func TestPaymentCancellationRoleAccess(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name  string
		actor auth.Principal
		want  bool
	}{
		{"payments officer", auth.Principal{
			ID: "officer-1", Roles: []auth.Role{auth.Role(RolePaymentsOfficer)},
		}, true},
		{"cashier", auth.Principal{
			ID: "cashier-1", Roles: []auth.Role{RoleCashier},
		}, false},
		{"service", auth.Principal{
			ID: "service-1", Roles: []auth.Role{auth.RoleService},
		}, false},
		{"no identity", auth.Principal{
			Roles: []auth.Role{auth.Role(RolePaymentsOfficer)},
		}, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if got := canCancelPayment(tc.actor); got != tc.want {
				t.Fatalf("canCancelPayment = %t, want %t", got, tc.want)
			}
		})
	}
}

func TestPaymentCancelStateError(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name  string
		state string
		want  domain.Code
	}{
		{"received", PaymentStateReceived, ""},
		{"cleared", PaymentStateCleared, domain.ReasonPaymentAlreadyCleared},
		{"cancelled", PaymentStateCancelled, domain.ReasonInvalidState},
		{"unknown", "pending", domain.ReasonInvalidState},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			err := paymentCancelStateError(tc.state)
			if tc.want == "" {
				if err != nil {
					t.Fatalf("state %s error = %v", tc.state, err)
				}
				return
			}
			var conflict domain.ConflictError
			if !errors.As(err, &conflict) || conflict.Conflict().Reason != tc.want ||
				conflict.Conflict().Pointer != paymentStatePointer {
				t.Fatalf("state %s error = %#v, want %s at %s",
					tc.state, err, tc.want, paymentStatePointer)
			}
		})
	}
}
