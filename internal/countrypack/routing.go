package countrypack

import (
	"slices"
	"strings"
)

// RoutingRule uses empty criteria as wildcards. Lower priorities win.
type RoutingRule struct {
	ID           string `json:"id"`
	Priority     int    `json:"priority"`
	Region       string `json:"region,omitempty"`
	DistrictCode string `json:"districtCode,omitempty"`
	PartyKind    string `json:"partyKind,omitempty"`
	DeclaredSize string `json:"declaredSize,omitempty"`
	Office       string `json:"office"`
}

// RoutingFacts describe the first physical address and the applicant's declaration.
type RoutingFacts struct {
	Region, DistrictCode, PartyKind, DeclaredSize string
}

// OfficeRoute explains the application assignment independently of later decisions.
type OfficeRoute struct {
	Office, RuleID string
}

const (
	routeLarge          = "large"
	routeAssisted       = "assisted"
	routeDefault        = "default"
	routingRulesSetting = "routing.rules"
)

// RouteApplication accepts an optional validated assisted office.
func (p *Pack) RouteApplication(f RoutingFacts, assistedOffice string) OfficeRoute {
	if f.DeclaredSize == SizeLarge {
		return OfficeRoute{p.LargeTaxpayerOfficeCode(), routeLarge}
	}
	if assistedOffice != "" {
		return OfficeRoute{assistedOffice, routeAssisted}
	}
	var best *RoutingRule
	for i := range p.Routing.Rules {
		r := &p.Routing.Rules[i]
		if (best == nil || r.Priority < best.Priority) && r.matches(f) {
			best = r
		}
	}
	if best == nil {
		return OfficeRoute{p.Routing.Default, routeDefault}
	}
	return OfficeRoute{best.Office, best.ID}
}

func (r RoutingRule) matches(f RoutingFacts) bool {
	return (r.Region == "" || r.Region == f.Region) &&
		(r.DistrictCode == "" || r.DistrictCode == f.DistrictCode) &&
		(r.PartyKind == "" || r.PartyKind == f.PartyKind) &&
		(r.DeclaredSize == "" || r.DeclaredSize == f.DeclaredSize)
}

// ValidDeclaredSize checks the size vocabulary without recalculating a segment.
func ValidDeclaredSize(size string) bool {
	switch size {
	case SizeIndividual, SizeMicro, SizeSmall, SizeMedium, SizeLarge:
		return true
	}
	return false
}

func (p *Pack) checkRoutingRules() error {
	ids := map[string]bool{routeLarge: true, routeAssisted: true, routeDefault: true}
	priorities := map[int]bool{}
	for _, r := range p.Routing.Rules {
		if r.ID == "" || strings.TrimSpace(r.ID) != r.ID || ids[r.ID] {
			return invalid(routingRulesSetting, "invalid or duplicate rule id")
		}
		if r.Priority <= 0 || priorities[r.Priority] {
			return invalid(routingRulesSetting, "invalid or duplicate priority")
		}
		if !p.hasOfficeCode(r.Office) {
			return invalid(routingRulesSetting, unknownOfficeReason)
		}
		if !p.validRoutingCriteria(r) {
			return invalid(routingRulesSetting, "unknown routing criterion")
		}
		ids[r.ID] = true
		priorities[r.Priority] = true
	}
	return nil
}

func (p *Pack) validRoutingCriteria(r RoutingRule) bool {
	if r.PartyKind != "" && r.PartyKind != PartyKindIndividual && r.PartyKind != PartyKindOrganisation {
		return false
	}
	if r.DeclaredSize != "" && !ValidDeclaredSize(r.DeclaredSize) {
		return false
	}
	if r.DistrictCode != "" && !slices.ContainsFunc(p.Districts, func(d District) bool { return d.Code == r.DistrictCode }) {
		return false
	}
	return r.Region == "" || slices.ContainsFunc(p.Jurisdictions, func(j Jurisdiction) bool {
		return slices.ContainsFunc(j.Subdivisions, func(s Subdivision) bool { return s.Code == r.Region })
	})
}
