package countrypack

import "slices"

// OwnershipRule lists permitted roles, alternative minimums and statutory officers.
type OwnershipRule struct {
	Roles        []string      `json:"roles"`
	Requirements []RoleMinimum `json:"requirements,omitempty"`
	Officers     []string      `json:"officers,omitempty"`
}

// RoleMinimum counts distinct people across any of the listed roles.
type RoleMinimum struct {
	Roles   []string `json:"roles"`
	Minimum int      `json:"minimum"`
}

func (p *Pack) checkOwnershipRules() error {
	const setting = "ownershipByForm"
	if len(p.OwnershipByForm) != len(p.LegalForms) {
		return invalid(setting, "expected one rule per legal form")
	}
	for _, form := range p.LegalForms {
		r := p.OwnershipByForm[form.Code]
		if err := p.checkOwnershipRule(form.Code, r); err != nil {
			return err
		}
	}
	return nil
}

func (p *Pack) checkOwnershipRule(form string, r OwnershipRule) error {
	const setting = "ownershipByForm"
	if !validRoles(form, r.Roles) {
		return invalid(setting, "invalid or duplicate role")
	}
	for _, req := range r.Requirements {
		if req.Minimum < 1 || !validRoles(form, req.Roles) {
			return invalid(setting, "invalid minimum")
		}
		for _, role := range req.Roles {
			if !slices.Contains(r.Roles, role) {
				return invalid(setting, "minimum for disallowed role")
			}
		}
	}
	for i, kind := range r.Officers {
		if !p.validOfficer(kind) || slices.Contains(r.Officers[:i], kind) {
			return invalid(setting, "invalid or duplicate officer kind")
		}
	}
	return nil
}

func validRoles(form string, roles []string) bool {
	for i, role := range roles {
		if slices.Contains(roles[:i], role) {
			return false
		}
		switch role {
		case "settlor", "trustee", "protector", "beneficiary":
			if form != "trust" {
				return false
			}
		case "director", "shareholder", "partner", "senior_managing_official":
			if form == "trust" {
				return false
			}
		default:
			return false
		}
	}
	return len(roles) > 0
}

func (p *Pack) validOfficer(kind string) bool {
	for _, k := range p.Mandates.Kinds {
		if k.Code == kind && k.OrganisationOnly && k.RepresentativeIndividual && kind != "trustee" {
			return true
		}
	}
	return false
}
