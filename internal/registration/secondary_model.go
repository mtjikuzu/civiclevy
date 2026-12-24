package registration

import (
	"log/slog"
	"strings"
	"time"

	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/domain"
)

const (
	secondaryPurpose    = "secondary_identifier"
	secondaryActive     = "active"
	secondaryRevoked    = "revoked"
	secondaryHistorical = "historical"
	secondaryPending    = "pending"
	secondaryApproved   = "approved"
	secondaryRejected   = "rejected"
)

// Each target has exactly one permitted predecessor. A missing value is
// the only starting point and neither terminal state can be reactivated.
var secondaryTransitions = map[string]string{
	secondaryActive:     "",
	secondaryRevoked:    secondaryActive,
	secondaryHistorical: secondaryActive,
}

type secondaryKey struct {
	Kind  string `json:"kind"`
	Value string `json:"value"`
}

func (secondaryKey) LogValue() slog.Value { return slog.StringValue("[redacted]") }

type secondaryProposal struct {
	secondaryKey
	State  string `json:"state"`
	Reason string `json:"reason"`
}

type secondaryChangeRecord struct {
	secondaryProposal
	Reference   string             `json:"reference"`
	Revision    int                `json:"revision"`
	Decision    string             `json:"decision"`
	Maker       domain.PrincipalID `json:"maker"`
	PackVersion string             `json:"pack_version"`
}

type secondaryEntry struct {
	secondaryKey
	Reference   string    `json:"reference"`
	State       string    `json:"state"`
	Revision    int       `json:"revision"`
	PackVersion string    `json:"pack_version"`
	CreatedAt   time.Time `json:"created_at"`
}

type secondaryReview struct {
	Revision int `json:"revision"`
}

func (k *secondaryKey) normalize(pack *countrypack.Pack) error {
	rule, ok := pack.SecondaryRule(k.Kind)
	if !ok {
		return secondaryInvalid("/kind", "unknown identifier kind")
	}
	value, err := countrypack.NormalizeIdentifier(k.Value)
	if err != nil || value == "" || !rule.Format.Matches(value) {
		return secondaryInvalid("/value", "invalid identifier format")
	}
	k.Value = value
	return nil
}

func secondaryInvalid(pointer, detail string) error {
	return validationError(issueList{{Pointer: pointer, Reason: reasonInvalidFormat, Detail: detail}})
}

func (p *secondaryProposal) validate(pack *countrypack.Pack) error {
	if err := p.normalize(pack); err != nil {
		return err
	}
	p.Reason = strings.TrimSpace(p.Reason)
	if p.Reason == "" {
		return secondaryInvalid("/reason", "reason is required")
	}
	rule, _ := pack.SecondaryRule(p.Kind)
	if rule.ActivationType != "" && p.State == secondaryActive {
		return secondaryInvalid("/kind", "account references are issued on activation")
	}
	if _, ok := secondaryTransitions[p.State]; !ok {
		return secondaryInvalid(pointerState, "invalid identifier state")
	}
	return nil
}
