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
