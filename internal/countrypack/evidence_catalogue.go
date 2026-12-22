package countrypack

import (
	"fmt"
	"regexp"
	"slices"
	"strconv"
	"strings"
)

// EvidenceCatalogue is a complete edition, independent of the pack edition.
type EvidenceCatalogue struct {
	Version string         `json:"version"`
	Entries []EvidenceRule `json:"entries"`
}

// EvidenceRule describes one slot. Any one of its kinds satisfies the slot.
type EvidenceRule struct {
	Outcome   string   `json:"outcome,omitempty"`
	Action    string   `json:"action"`
	FieldPath string   `json:"fieldPath,omitempty"`
	Account   string   `json:"account,omitempty"`
	Ground    string   `json:"ground,omitempty"`
	PartyKind string   `json:"partyKind,omitempty"`
	LegalForm string   `json:"legalForm,omitempty"`
	Channel   string   `json:"channel"`
	TaxType   string   `json:"taxType,omitempty"`
	Kinds     []string `json:"kinds"`
	Mandatory *bool    `json:"mandatory"`
}

func catalogueVersion(v string) (uint64, error) {
	major, minor, ok := strings.Cut(v, ".")
	a, e1 := strconv.ParseUint(major, 10, 32)
	b, e2 := strconv.ParseUint(minor, 10, 32)
	if !ok || e1 != nil || e2 != nil || fmt.Sprintf("%d.%d", a, b) != v {
		return 0, fmt.Errorf("invalid evidence catalogue version %q", v)
	}
	return a<<32 | b, nil
}

// CurrentEvidenceCatalogue validates every edition, including when the
// catalogue is replaced at runtime. Publication order is immaterial.
func (p *Pack) CurrentEvidenceCatalogue() (EvidenceCatalogue, error) {
	var current EvidenceCatalogue
	var latest uint64
	seen := map[uint64]bool{}
	for _, c := range p.Evidence.Catalogues {
		v, err := catalogueVersion(c.Version)
		if err != nil {
			return EvidenceCatalogue{}, err
		}
		if seen[v] || len(c.Entries) == 0 {
			return EvidenceCatalogue{}, fmt.Errorf("duplicate or empty evidence catalogue %s", c.Version)
		}
		seen[v] = true
		for i, r := range c.Entries {
			if !r.validFor(p) {
				return EvidenceCatalogue{}, fmt.Errorf("invalid evidence catalogue %s entry %d", c.Version, i)
			}
		}
		if current.Version == "" || v > latest {
			current, latest = c, v
		}
	}
	if current.Version == "" {
		return current, fmt.Errorf("missing evidence catalogue")
	}
	return current, nil
}

func (r EvidenceRule) validFor(p *Pack) bool {
	if r.Mandatory == nil || (r.Channel != "self_service" && r.Channel != "assisted") || !r.validAction() {
		return false
	}
	if r.TaxType != "" && !p.HasTaxType(r.TaxType) {
		return false
	}
	if r.LegalForm != "" {
		if _, ok := p.LegalFormISOCode(r.LegalForm); !ok || r.PartyKind != "" {
			return false
		}
	} else if !isKnownPartyKind(r.PartyKind) {
		return false
	}
	return r.validKinds(p.Identity.EvidenceToken)
}

// TypeApplicationAction identifies documentary requirements for tax choices.
const TypeApplicationAction = "type_application"

const closureAction = "closure"

func (r EvidenceRule) validAction() bool {
	if r.Outcome != "" {
		if r.Action != TypeApplicationAction || !slices.Contains([]string{TaxOutcomeDirectlyEligible, TaxOutcomeVoluntaryOnly, TaxOutcomeRefused}, r.Outcome) {
			return false
		}
	}
	if (r.Action == "profile_change") != (r.FieldPath != "") || (r.Action == "bank_change") != (r.Account != "") || (r.Action == closureAction) != (r.Ground != "") {
		return false
	}
	switch r.Action {
	case "registration", TypeApplicationAction:
		return true
	case "profile_change":
		return validProfilePointer(r.FieldPath) && !strings.Contains(r.FieldPath, "//") && !strings.HasSuffix(r.FieldPath, "/")
	case "bank_change":
		return r.Account == "removed_account" || r.Account == "new_account"
	case closureAction:
		switch r.Ground {
		case "death", "closure", "liquidation", "dissolution", "permanent_emigration", "duplicate_record", "administrative_closure":
			return true
		}
	}
	return false
}

var attachmentKind = regexp.MustCompile("^[A-Z0-9]+$")
var closureKind = regexp.MustCompile("^[a-z][a-z0-9_]*$")

func (r EvidenceRule) validKinds(spec LengthSpec) bool {
	seen := map[string]bool{}
	for _, kind := range r.Kinds {
		if seen[kind] {
			return false
		}
		seen[kind] = true
		if r.Action == closureAction {
			if !closureKind.MatchString(kind) {
				return false
			}
		} else if len(kind) < spec.MinLength || len(kind) > spec.MaxLength || !attachmentKind.MatchString(kind) {
			return false
		}
	}
	return len(seen) > 0
}

// MatchesTaxDecision applies the type and outcome selectors to the same choice.
func (r EvidenceRule) MatchesTaxDecision(d TaxDecision) bool {
	return (r.TaxType == "" || r.TaxType == d.Type) && (r.Outcome == "" || r.Outcome == d.Outcome)
}

// TaxEvidenceKind limits later uploads to configured tax application documents.
func (p *Pack) TaxEvidenceKind(kind string) bool {
	cat, err := p.CurrentEvidenceCatalogue()
	return err == nil && slices.ContainsFunc(cat.Entries, func(r EvidenceRule) bool {
		return r.Action == TypeApplicationAction && slices.Contains(r.Kinds, kind)
	})
}

// MatchesApplicant checks the common evidence catalogue selectors.
func (r EvidenceRule) MatchesApplicant(kind, form, channel string) bool {
	return r.Channel == channel && (r.PartyKind == "" || r.PartyKind == kind) && (r.LegalForm == "" || r.LegalForm == form)
}
