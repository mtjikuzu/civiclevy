package payments

import "github.com/mtjikuzu/civiclevy/internal/auth"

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
