package payments

import (
	"github.com/mtjikuzu/civiclevy/internal/auth"
	"github.com/mtjikuzu/civiclevy/internal/countrypack"
)

// Pack roles owned by the Payments module.
const (
	RolePaymentsOfficer = "payments_officer"
	RoleRefundOfficer   = "refund_officer"
	RoleRefundApprover  = "refund_approver"
	RoleCashier         = "cashier"
	RoleTillSupervisor  = "till_supervisor"
	RoleCustomsOfficer  = "customs_officer"
	RoleRefundOperator  = "refund_operator"
)

// Pack permissions checked for Payments operations.
const (
	PermissionManagePayments     = "manage_payments"
	PermissionMakeRefundDecision = "make_refund_decision"
	PermissionApproveRefund      = "approve_refund"
	PermissionReleasePayout      = "release_payout"
	PermissionOperateTill        = "operate_till"
	PermissionSuperviseTill      = "supervise_till"
	PermissionValidateExit       = "validate_exit"
)

// paymentStaffRoles may read Payments job progress and published report snapshots.
var paymentStaffRoles = []string{
	RolePaymentsOfficer, RoleRefundOfficer, RoleRefundApprover, RoleCashier,
	RoleTillSupervisor, RoleCustomsOfficer, RoleRefundOperator,
}

func hasPaymentStaffRole(p auth.Principal) bool {
	for _, role := range paymentStaffRoles {
		if p.HasRole(auth.Role(role)) {
			return true
		}
	}
	return false
}

const paymentRoleRequiredDetail = "A Payments role is required."

// hasManagePaymentsRole reports whether actor holds a role the pack grants
// manage_payments.
func hasManagePaymentsRole(actor auth.Principal, pack *countrypack.Pack) bool {
	if pack == nil || actor.ID == "" {
		return false
	}
	for _, role := range pack.Permissions[PermissionManagePayments] {
		if actor.HasRole(auth.Role(role)) {
			return true
		}
	}
	return false
}

// isPaymentsOfficer reports whether actor holds a role the pack grants
// manage_payments or any staff role other than the applicant.
func isPaymentsOfficer(actor auth.Principal, pack *countrypack.Pack) bool {
	if actor.ID == "" {
		return false
	}
	if hasManagePaymentsRole(actor, pack) {
		return true
	}
	for _, role := range actor.Roles {
		if role != auth.RoleApplicant {
			return true
		}
	}
	return false
}
