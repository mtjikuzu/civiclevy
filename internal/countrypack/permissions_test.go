package countrypack

import (
	"slices"
	"strings"
	"testing"
)

func TestAccountingPermissionsAndPractitionerMandate(t *testing.T) {
	t.Parallel()
	p, err := Default(testClock())
	if err != nil {
		t.Fatal(err)
	}
	const read = "read_account"
	kind, ok := p.MandateKind("tax_practitioner")
	if !ok || !slices.Contains(p.Mandates.Actions, read) || !slices.Contains(kind.Actions, read) {
		t.Fatal("a tax practitioner cannot be offered account reads")
	}
	for permission, roles := range map[string][]string{
		read:                         {"accounting_officer", "accounting_supervisor", "chief_accountant", "treasury_officer"},
		"make_accounting_request":    {"accounting_officer"},
		"approve_accounting_request": {"accounting_supervisor", "chief_accountant"},
		"close_period":               {"accounting_supervisor"},
		"reconcile_bank":             {"treasury_officer"},
	} {
		if got := p.Permissions[permission]; !slices.Equal(got, roles) {
			t.Errorf("%s roles = %v, want %v", permission, got, roles)
		}
	}
}

func TestPaymentsRolesPermissionsAndMandateActions(t *testing.T) {
	t.Parallel()
	p, err := Default(testClock())
	if err != nil {
		t.Fatal(err)
	}
	assertPaymentRoles(t, p)
	assertPaymentPermissions(t, p)
	assertPaymentMandateActions(t, p)
}

func assertPaymentRoles(t *testing.T, p *Pack) {
	t.Helper()
	roles := make(map[string]bool, len(p.Roles))
	for _, role := range p.Roles {
		roles[role.Code] = true
	}
	for _, role := range []string{
		"payments_officer", "refund_officer", "refund_approver", "cashier",
		"till_supervisor", "customs_officer", "refund_operator",
	} {
		if !roles[role] {
			t.Errorf("reference pack missing role %q", role)
		}
	}
}

func assertPaymentPermissions(t *testing.T, p *Pack) {
	t.Helper()
	for permission, roles := range map[string][]string{
		"manage_payments":      {"payments_officer"},
		"make_refund_decision": {"refund_officer"},
		"approve_refund":       {"refund_approver"},
		"release_payout":       {"treasury_officer"},
		"operate_till":         {"cashier"},
		"supervise_till":       {"till_supervisor"},
		"validate_exit":        {"customs_officer"},
	} {
		if got := p.Permissions[permission]; !slices.Equal(got, roles) {
			t.Errorf("%s roles = %v, want %v", permission, got, roles)
		}
	}
}

func assertPaymentMandateActions(t *testing.T, p *Pack) {
	t.Helper()
	for _, action := range []string{"request_refund", "request_plan"} {
		if !slices.Contains(p.Mandates.Actions, action) {
			t.Errorf("mandates.actions missing %q", action)
		}
		for _, kind := range p.Mandates.Kinds {
			if slices.Contains(kind.Actions, action) {
				t.Errorf("mandate kind %q grants %q by default", kind.Code, action)
			}
		}
	}
}

func TestInvalidPermissionGrants(t *testing.T) {
	t.Parallel()
	for _, roles := range [][]string{nil, {"unknown"}, {"maker", "maker"}} {
		_, err := loadMutated(t, func(m map[string]any) {
			m["permissions"] = map[string][]string{"read_account": roles}
		})
		if err == nil || !strings.Contains(err.Error(), "permissions") {
			t.Errorf("permission roles %v: got %v, want a permissions error", roles, err)
		}
	}
}

func TestUnknownPaymentRoleIsNamed(t *testing.T) {
	t.Parallel()
	const unknown = "ghost_role"
	_, err := loadMutated(t, func(m map[string]any) {
		obj(m, "permissions")["approve_refund"] = []string{unknown}
	})
	if err == nil || !strings.Contains(err.Error(), unknown) {
		t.Fatalf("load = %v, want error naming %q", err, unknown)
	}
}

func TestPaymentPermissionSeparation(t *testing.T) {
	t.Parallel()
	for _, ledgerPermission := range []string{"make_accounting_request", "approve_accounting_request"} {
		t.Run(ledgerPermission, func(t *testing.T) {
			t.Parallel()
			_, err := loadMutated(t, func(m map[string]any) {
				obj(m, "permissions")[ledgerPermission] = []string{"payments_officer"}
			})
			assertPaymentSeparationError(t, err, ledgerPermission)
		})
	}
}

func assertPaymentSeparationError(t *testing.T, err error, ledgerPermission string) {
	t.Helper()
	if err == nil {
		t.Fatalf("load = nil, want separation error for %s", ledgerPermission)
	}
	for _, part := range []string{"payments_officer", "manage_payments", ledgerPermission} {
		if !strings.Contains(err.Error(), part) {
			t.Fatalf("error %q does not name %q", err, part)
		}
	}
}
