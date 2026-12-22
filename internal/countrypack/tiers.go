package countrypack

import (
	"sort"
	"strings"
)

// Verification tiers for profile amendments.
const (
	ChangeTierNone   = 0
	ChangeTierLow    = 1
	ChangeTierMedium = 2
	ChangeTierHigh   = 3
)

// DefaultProfileChangeTiers classifies the editable profile fields when a pack
// omits an explicit tier table. The reference pack supplies the same table as
// data so another jurisdiction can change it without a code change.
func DefaultProfileChangeTiers() ProfileChangeTiers {
	return ProfileChangeTiers{
		Tier1: []string{
			"/profile/contact/phone",
			"/profile/contact/email",
			"/profile/contact/language",
			"/profile/contact/correspondence",
			"/profile/contact/postal",
			"/profile/contact/correspondence_preference",
			"/profile/contact/postal_preference",
			"/profile/correspondence_preference",
			"/profile/postal_preference",
		},
		Tier2: []string{
			"/profile/addresses",
			"/profile/economic_activity",
			"/profile/primary_sector",
			"/profile/secondary_sectors",
			"/profile/annual_turnover",
			"/profile/employee_count",
			"/profile/import_intent",
			"/profile/export_intent",
			"/profile/expected_refund",
			"/profile/declared_net_assets",
			"/profile/informal_activity",
			"/profile/legal_form",
			"/profile/branches",
			"/profile/directors",
		},
		Tier3: []string{
			"/profile/bank_reference",
			"/profile/lei",
			"/profile/given_names",
			"/profile/family_name",
			"/profile/marital_status",
			"/profile/spouse_name",
			"/profile/spouse_tin",
			"/profile/registered_name",
			"/profile/financial_year_end",
			"/profile/trading_names",
			"/profile/relationships",
			"/profile/tax_types",
			"/profile/ownership",
		},
	}
}

func (p *Pack) effectiveChangeTiers() ProfileChangeTiers {
	if p == nil || p.ProfileChangeTiers.empty() {
		return DefaultProfileChangeTiers()
	}
	return p.ProfileChangeTiers
}

func (t ProfileChangeTiers) empty() bool {
	return len(t.Tier1) == 0 && len(t.Tier2) == 0 && len(t.Tier3) == 0
}

func (t ProfileChangeTiers) entries() []struct {
	tier int
	path string
} {
	out := make([]struct {
		tier int
		path string
	}, 0, len(t.Tier1)+len(t.Tier2)+len(t.Tier3))
	for _, path := range t.Tier1 {
		out = append(out, struct {
			tier int
			path string
		}{ChangeTierLow, path})
	}
	for _, path := range t.Tier2 {
		out = append(out, struct {
			tier int
			path string
		}{ChangeTierMedium, path})
	}
	for _, path := range t.Tier3 {
		out = append(out, struct {
			tier int
			path string
		}{ChangeTierHigh, path})
	}
	return out
}

// ChangeTierForField returns the pack tier for one changed profile field path.
// An unclassified field fails safe at the highest tier.
func (p *Pack) ChangeTierForField(fieldPath string) int {
	tier := ChangeTierNone
	for _, entry := range p.effectiveChangeTiers().entries() {
		if pathCovers(entry.path, fieldPath) && entry.tier > tier {
			tier = entry.tier
		}
	}
	if tier == ChangeTierNone {
		return ChangeTierHigh
	}
	return tier
}

// EffectiveChangeTier returns the highest field tier, the fields that drove it
// and the tier assigned to every changed field. Results are deterministic
// regardless of input order.
func (p *Pack) EffectiveChangeTier(fieldPaths []string) (int, []string, map[string]int) {
	tiers := make(map[string]int, len(fieldPaths))
	effective := ChangeTierNone
	drivers := make([]string, 0)
	for _, path := range fieldPaths {
		tier := p.ChangeTierForField(path)
		tiers[path] = tier
		if tier > effective {
			effective = tier
		}
	}
	if effective > ChangeTierNone {
		for path, tier := range tiers {
			if tier == effective {
				drivers = append(drivers, path)
			}
		}
		sort.Strings(drivers)
	}
	return effective, drivers, tiers
}

func pathCovers(prefix, path string) bool {
	if prefix == path {
		return true
	}
	return strings.HasPrefix(path, strings.TrimSuffix(prefix, "/")+"/")
}

func (p *Pack) checkLegalReferralFields() error {
	known := make(map[string]bool)
	for _, entry := range p.effectiveChangeTiers().entries() {
		known[entry.path] = true
	}
	for _, field := range p.LegalReferralFields {
		if !known[field] {
			return invalid("legalReferralFields", "expected a distinct profile tier field")
		}
		delete(known, field)
	}
	return nil
}

// RequiresLegalReferral matches amendment changes against the configured tier paths.
func (p *Pack) RequiresLegalReferral(fields map[string]int) bool {
	for _, prefix := range p.LegalReferralFields {
		for path := range fields {
			if pathCovers(prefix, path) {
				return true
			}
		}
	}
	return false
}
