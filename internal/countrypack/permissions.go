package countrypack

import (
	"fmt"
	"slices"
	"strings"
)

const (
	settingPermissions       = "permissions"
	permissionManagePayments = "manage_payments"
)

var ledgerRequestPermissions = []string{"make_accounting_request", "approve_accounting_request"}

func (p *Pack) checkPermissions() error {
	for operation, roles := range p.Permissions {
		if err := p.checkPermissionGrant(operation, roles); err != nil {
			return err
		}
	}
	return p.checkPaymentSeparation()
}

func (p *Pack) checkPermissionGrant(operation string, roles []string) error {
	if strings.TrimSpace(operation) == "" || len(roles) == 0 {
		return invalid(settingPermissions, "expected an operation and at least one role")
	}
	if err := unique(settingPermissions, roles, func(role string) string { return role }); err != nil {
		return err
	}
	for _, role := range roles {
		if !slices.ContainsFunc(p.Roles, func(r Role) bool { return r.Code == role }) {
			return invalid(settingPermissions, fmt.Sprintf("role %q is unknown", role))
		}
	}
	return nil
}

func (p *Pack) checkPaymentSeparation() error {
	paymentRoles := p.Permissions[permissionManagePayments]
	for _, ledgerPermission := range ledgerRequestPermissions {
		for _, role := range p.Permissions[ledgerPermission] {
			if slices.Contains(paymentRoles, role) {
				return invalid(settingPermissions, fmt.Sprintf(
					"role %q holds both %q and %q", role, permissionManagePayments, ledgerPermission))
			}
		}
	}
	return nil
}
