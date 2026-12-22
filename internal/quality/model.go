// Package quality profiles current taxpayer records without changing them.
package quality

import (
	"strings"

	"github.com/mtjikuzu/civiclevy/internal/countrypack"
)

// Finding identifies affected taxpayers without exposing the matching value.
type Finding struct {
	Dimension  string   `json:"dimension"`
	Field      string   `json:"field"`
	Severity   string   `json:"severity"`
	References []string `json:"references"`
}

// Report counts findings by dimension and field within the examined sample.
type Report struct {
	Examined  int                       `json:"examined"`
	Truncated bool                      `json:"truncated"`
	Counts    map[string]map[string]int `json:"counts"`
	Findings  []Finding                 `json:"findings,omitempty"`
}

type record struct {
	reference, status, tin, name, identity, email, company string
	phone, address                                         bool
}

type match struct{ field, value string }

type profile struct {
	Report
	details bool
	groups  map[match][]string
	order   []match
}

func newProfile(details bool) *profile {
	return &profile{Report: Report{Counts: make(map[string]map[string]int)}, details: details, groups: make(map[match][]string)}
}

func (p *profile) add(dimension, field, severity string, refs ...string) {
	if p.Counts[dimension] == nil {
		p.Counts[dimension] = make(map[string]int)
	}
	p.Counts[dimension][field]++
	if p.details {
		p.Findings = append(p.Findings, Finding{dimension, field, severity, refs})
	}
}

func (p *profile) examine(r record, rule countrypack.TINRule) {
	p.Examined++
	const missing = "completeness"
	if strings.TrimSpace(r.name) == "" {
		p.add(missing, "name", "medium", r.reference)
	}
	if !r.phone && r.email == "" {
		p.add(missing, "contact", "medium", r.reference)
	}
	if !r.address {
		p.add(missing, "address", "medium", r.reference)
	}
	tin := strings.TrimSpace(r.tin)
	if tin == "" && r.status == "active" {
		p.add(missing, "tin", "high", r.reference)
	}
	if tin != "" && !rule.ValidTIN(r.tin) {
		p.add("validity", "tin", "high", r.reference)
	}
	id, _ := countrypack.NormalizeIdentifier(r.identity)
	for _, key := range []match{{"tin", tin}, {"identity", id}, {"email", r.email}, {"company_number", strings.TrimSpace(r.company)}} {
		if key.value == "" {
			continue
		}
		if len(p.groups[key]) == 0 {
			p.order = append(p.order, key)
		}
		p.groups[key] = append(p.groups[key], r.reference)
	}
}

// Taxpayer.party is unique and the join selects only its current revision.
func (p *profile) finish() Report {
	for _, key := range p.order {
		if refs := p.groups[key]; len(refs) > 1 {
			p.add("uniqueness", key.field, "high", refs...)
		}
	}
	return p.Report
}
