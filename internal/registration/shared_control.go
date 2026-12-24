package registration

import (
	"context"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
)

// ReviewSignal is a scoped projection. Neither identity keys nor account
// references belong in comparisons.
type ReviewSignal struct {
	SignalType     string         `json:"signal_type"`
	Severity       string         `json:"severity"`
	RelatedParties []RelatedParty `json:"related_parties,omitempty"`
}

// RelatedParty groups all shared roles held at one other party.
type RelatedParty struct {
	Party string   `json:"party"`
	Roles []string `json:"roles"`
}

type sharedRoles map[string][]string

func (r sharedRoles) relatedParties() []RelatedParty {
	var out []RelatedParty
	for _, ref := range slices.Sorted(maps.Keys(r)) {
		roles := r[ref]
		slices.Sort(roles)
		out = append(out, RelatedParty{Party: ref, Roles: slices.Compact(roles)})
	}
	return out
}

// Index all dates. A future interest can become active without a new version.
func (s *Service) personKeys(people []OwnershipParty) []string {
	keys := make([]string, 0, len(people))
	for _, p := range people {
		if id := strings.TrimSpace(p.Identifier); id != "" {
			keys = append(keys, s.protectedKey.BlindIndex("ownership-person", id))
		}
	}
	return keys
}

func controlRole(p OwnershipParty, threshold int, day string) bool {
	if strings.TrimSpace(p.Identifier) == "" || !stakeActive(p, day) {
		return false
	}
	switch p.Role {
	case directorRole, "trustee", "representative", "senior_managing_official", "public_officer":
		return true
	default:
		return partyQualifies(p, threshold)
	}
}

func (s *Service) screenSharedControl(ctx context.Context, tx pgx.Tx, app Application, now time.Time) error {
	people, err := s.applicationPeople(app.Profile)
	if err != nil {
		return err
	}
	if app.Purpose == PurposeProfileAmendment {
		rep, err := walkInPerson(ctx, tx, app)
		if err != nil {
			return err
		}
		people = append(people, OwnershipParty{Identifier: rep, Role: "representative"})
	}
	day := localDay(s.pack, now)
	people = slices.DeleteFunc(people, func(p OwnershipParty) bool { return !controlRole(p, s.pack.ControllingPersons.ThresholdPercent, day) })
	roles := sharedRoles{}
	if len(people) > 0 {
		if err := s.matchControl(ctx, tx, app.Party, people, now, roles); err != nil {
			return err
		}
	}
	return storeSharedControl(ctx, tx, app, roles.relatedParties(), now)
}

func (s *Service) matchControl(ctx context.Context, tx pgx.Tx, exclude string, people []OwnershipParty, now time.Time, roles sharedRoles) error {
	ids := map[string]bool{}
	for _, p := range people {
		ids[strings.TrimSpace(p.Identifier)] = true
	}
	if err := matchMandates(ctx, tx, exclude, slices.Collect(maps.Keys(ids)), now, roles, s.pack); err != nil {
		return err
	}
	versions, err := matchingOwnership(ctx, tx, exclude, s.personKeys(people))
	if err != nil {
		return err
	}
	for _, v := range versions {
		approved, err := s.openOwnershipPayload(v.Payload)
		if err != nil {
			return err
		}
		for _, p := range approved {
			if ids[strings.TrimSpace(p.Identifier)] && controlRole(p, v.Threshold, localDay(s.pack, now)) {
				roles[v.Party] = append(roles[v.Party], p.Role)
			}
		}
	}
	return nil
}
