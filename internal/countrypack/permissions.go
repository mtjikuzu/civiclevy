package countrypack

import (
	"slices"
	"strings"
)

func (p *Pack) checkPermissions() error {
	const setting = "permissions"
	for operation, roles := range p.Permissions {
		if strings.TrimSpace(operation) == "" || len(roles) == 0 {
			return invalid(setting, "expected an operation and at least one role")
		}
		if err := unique(setting, roles, func(role string) string { return role }); err != nil {
			return err
		}
		for _, role := range roles {
			if !slices.ContainsFunc(p.Roles, func(r Role) bool { return r.Code == role }) {
				return invalid(setting, "unknown role")
			}
		}
	}
	return nil
}
