package registration

import (
	"strings"

	"github.com/mtjikuzu/civiclevy/internal/domain"
	"github.com/mtjikuzu/civiclevy/internal/party"
)

const (
	ownershipEntityKindEntity = "entity"
	ownershipEntityKindTrust  = "trust"

	ownershipStateSubmitted = "submitted"
	ownershipStateApproved  = "approved"

	ownershipActionSubmitted = "ownership_declaration_submitted"
	ownershipActionApproved  = "ownership_declaration_approved"

	ownershipPurpose      = "ownership-declaration"
	ownershipTargetKind   = "ownership-declaration"
	ownershipPercentLimit = 100
	ownershipPercentScale = 100
)

// OwnershipRequest declares direct ownership, voting shares and control roles
// for one entity or trust. Direct ownership percentages must total at most 100.
type OwnershipRequest struct {
	EntityKind   string           `json:"entity_kind"`
	Declarations []OwnershipParty `json:"declarations"`
}

// OwnershipParty is one natural person in a direct ownership declaration.
type OwnershipParty = party.OwnershipParty

// OwnershipDeclaration is the metadata of one submitted declaration. Its party
// declarations are stored protected and only readable through the scoped export.
type OwnershipDeclaration struct {
	Reference        string `json:"reference"`
	Taxpayer         string `json:"taxpayer"`
	TIN              string `json:"tin"`
	EntityKind       string `json:"entity_kind"`
	State            string `json:"state"`
	Version          int    `json:"version"`
	PackVersion      string `json:"pack_version"`
	ThresholdPercent int    `json:"threshold_percent"`
}

// OwnershipVersion is one approved, immutable ownership version.
type OwnershipVersion struct {
	Taxpayer         string           `json:"taxpayer"`
	Version          int              `json:"version"`
	Declaration      string           `json:"declaration"`
	EntityKind       string           `json:"entity_kind"`
	PackVersion      string           `json:"pack_version"`
	ThresholdPercent int              `json:"threshold_percent"`
	Parties          []OwnershipParty `json:"-"`
}

// BODSEntity is a BODS 0.4 entity statement.
type BODSEntity struct {
	StatementID   string `json:"statementId"`
	StatementType string `json:"statementType"`
	RecordID      string `json:"recordId"`
	Name          string `json:"name"`
}

// BODSPerson is a BODS 0.4 person statement.
type BODSPerson struct {
	StatementID   string `json:"statementId"`
	StatementType string `json:"statementType"`
	RecordID      string `json:"recordId"`
	FullName      string `json:"fullName"`
	PEP           bool   `json:"pep"`
}

// BODSRelationship is a BODS 0.4 relationship statement with a qualification
// marker showing whether the person meets the pack threshold or effective control.
type BODSRelationship struct {
	StatementID      string `json:"statementId"`
	StatementType    string `json:"statementType"`
	RecordID         string `json:"recordId"`
	Subject          string `json:"subject"`
	InterestedParty  string `json:"interestedParty"`
	Role             string `json:"role"`
	ProfitPercent    string `json:"profitPercent,omitempty"`
	OwnershipPercent string `json:"ownershipPercent,omitempty"`
	VotingPercent    string `json:"votingPercent,omitempty"`
	EffectiveControl bool   `json:"effectiveControl"`
	Qualified        bool   `json:"qualified"`
}

// BODSExport is a scoped BODS 0.4 bundle for one approved ownership version.
type BODSExport struct {
	Version       string             `json:"version"`
	Taxpayer      string             `json:"taxpayer"`
	TIN           string             `json:"tin"`
	OwnershipVer  int                `json:"ownership_version"`
	Entity        BODSEntity         `json:"entity"`
	Persons       []BODSPerson       `json:"persons"`
	Relationships []BODSRelationship `json:"relationships"`
}

func validateOwnershipHeader(req OwnershipRequest, issues *issueList) {
	if req.EntityKind != ownershipEntityKindEntity && req.EntityKind != ownershipEntityKindTrust {
		issues.add("/entity_kind", "unknown_code", "entity_kind must be entity or trust")
	}
	if len(req.Declarations) == 0 {
		issues.add(declarationsPointer, "missing", "at least one declaration is required")
	}
}

func validateOwnershipTotals(ownership, voting, profit int, path string, issues *issueList) {
	if profit > ownershipPercentLimit*ownershipPercentScale {
		issues.add(path, reasonTotalExceeds, "profit percentages total more than 100")
	}
	if ownership > ownershipPercentLimit*ownershipPercentScale {
		issues.add(path, reasonTotalExceeds, "direct ownership percentages total more than 100")
	}
	if voting > ownershipPercentLimit*ownershipPercentScale {
		issues.add(path, reasonTotalExceeds, "voting percentages total more than 100")
	}
}

func validateOwnershipStakeDates(p *OwnershipParty, base string, issues *issueList) {
	p.EffectiveStart = strings.TrimSpace(p.EffectiveStart)
	p.EffectiveEnd = strings.TrimSpace(p.EffectiveEnd)
	p.Identifier = strings.TrimSpace(p.Identifier)
	if p.Identifier != "" && (len(p.Identifier) > 40 || strings.ContainsAny(p.Identifier, "\t\r\n")) {
		issues.add(base+"/identifier", "invalid_format", "identifier must be at most 40 characters")
	}
	if p.EffectiveStart != "" && !validDay(p.EffectiveStart) {
		issues.add(base+"/effective_start", "invalid_date", "must be a valid date in YYYY-MM-DD format")
	}
	if p.EffectiveEnd != "" && !validDay(p.EffectiveEnd) {
		issues.add(base+"/effective_end", "invalid_date", "must be a valid date in YYYY-MM-DD format")
		return
	}
	if p.EffectiveEnd != "" && p.EffectiveStart != "" && p.EffectiveEnd <= p.EffectiveStart {
		issues.add(base+"/effective_end", "invalid_date", "must be after effective_start")
	}
}

func validateOwnershipName(p *OwnershipParty, base string, seen map[string]bool, issues *issueList) {
	name := strings.TrimSpace(p.FullName)
	if name == "" {
		issues.add(base+fullNamePointer, "missing", "full_name is required")
		return
	}
	if len(name) > 160 {
		issues.add(base+fullNamePointer, "too_long", "full_name must be at most 160 characters")
		return
	}
	key := strings.ToLower(name)
	if seen[key] {
		issues.add(base+fullNamePointer, "duplicate", "the person is declared more than once")
		return
	}
	seen[key] = true
	p.FullName = name
}

func validateOwnershipPercentPointer(raw, pointer string, issues *issueList) {
	if raw == "" {
		return
	}
	parsed, err := domain.ParseDecimal(raw, 2)
	if err != nil || parsed == (domain.Decimal{}) || !percentWithinRange(parsed) {
		issues.add(pointer, "invalid_percent", "must be a decimal from 0 to 100 with at most 2 fractional digits")
	}
}

func percentWithinRange(d domain.Decimal) bool {
	hundredths, ok := hundredthsOf(d.String())
	return ok && hundredths <= ownershipPercentLimit*ownershipPercentScale
}

// validatedHundredths returns the percent in hundredths, or 0 when invalid.
func validatedHundredths(raw string) int {
	if raw == "" {
		return 0
	}
	parsed, err := domain.ParseDecimal(raw, 2)
	if err != nil || !percentWithinRange(parsed) {
		return 0
	}
	hundredths, _ := hundredthsOf(parsed.String())
	return hundredths
}

func hundredthsOf(raw string) (int, bool) {
	whole, frac, _ := strings.Cut(strings.TrimSpace(raw), ".")
	wholeValue, ok := atoi(whole)
	if !ok {
		return 0, false
	}
	fracValue := 0
	switch len(frac) {
	case 0:
	case 1:
		value, ok := atoi(frac)
		if !ok {
			return 0, false
		}
		fracValue = value * 10
	case 2:
		value, ok := atoi(frac)
		if !ok {
			return 0, false
		}
		fracValue = value
	default:
		return 0, false
	}
	return wholeValue*ownershipPercentScale + fracValue, true
}

func atoi(s string) (int, bool) {
	if s == "" {
		return 0, false
	}
	value := 0
	for _, c := range s {
		if c < '0' || c > '9' {
			return 0, false
		}
		value = value*10 + int(c-'0')
	}
	return value, true
}

func partyQualifies(party OwnershipParty, thresholdPercent int) bool {
	if party.EffectiveControl {
		return true
	}
	threshold := thresholdPercent * ownershipPercentScale
	return percentAtLeast(party.ProfitPercent, threshold) || percentAtLeast(party.OwnershipPercent, threshold) || percentAtLeast(party.VotingPercent, threshold)
}

func percentAtLeast(raw string, thresholdHundredths int) bool {
	if raw == "" {
		return false
	}
	parsed, err := domain.ParseDecimal(raw, 2)
	if err != nil {
		return false
	}
	hundredths, ok := hundredthsOf(parsed.String())
	return ok && hundredths >= thresholdHundredths
}
