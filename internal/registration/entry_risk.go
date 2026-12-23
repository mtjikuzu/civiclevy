package registration

import (
	"context"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/auth"
	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/party"
)

// Recompute on the locked revision after refreshing links. A missing or
// outdated submission score must never lower the approval requirements.
func (s *Service) assessApproval(ctx context.Context, tx pgx.Tx, actor auth.Principal, app Application, now time.Time) (*countrypack.RiskScore, error) {
	if err := s.screenLinkedSignals(ctx, tx, app, now); err != nil {
		return nil, err
	}
	score, err := s.assessEntry(ctx, tx, app, now)
	if err != nil || score == nil {
		return nil, err
	}
	if s.highEntryRisk(score) {
		return score, s.requireHighApproval(ctx, tx, actor, app)
	}
	return score, nil
}

func (s *Service) highEntryRisk(score *countrypack.RiskScore) bool {
	return score.Total >= s.pack.Risk.Scoring.High
}

// Keep linked factors out of the applicant-facing trade risk preview.
func (s *Service) assessEntry(ctx context.Context, tx pgx.Tx, app Application, now time.Time) (*countrypack.RiskScore, error) {
	score, err := s.entryScore(ctx, tx, app, now)
	if err != nil || score == nil {
		return nil, err
	}
	if s.highEntryRisk(score) {
		if err := deliverEntryAlerts(ctx, tx, app, now, s.pack.Edition); err != nil {
			return nil, err
		}
	}
	return score, nil
}

func (s *Service) entryScore(ctx context.Context, tx pgx.Tx, app Application, now time.Time) (*countrypack.RiskScore, error) {
	if app.Purpose == PurposeProfileAmendment {
		route, _, err := loadTierRoute(ctx, tx, app.Reference, app.Revision)
		if err != nil || route.Tier != countrypack.ChangeTierHigh {
			return nil, err
		}
	}
	day := now.UTC().Format(time.DateOnly)
	first, err := previewFirstImportIntentOn(ctx, tx, app, day)
	if err != nil {
		return nil, err
	}
	facts := countrypack.EntryFacts{
		RiskFacts: party.RiskFacts(app.Kind, app.Profile, first, day),
		Sector:    stringValue(app.Profile.PrimarySector),
		VAT:       slices.ContainsFunc(app.Selections, func(c countrypack.TaxChoice) bool { return c.Type == countrypack.TaxTypeVAT }),
	}
	if !facts.VAT && app.Purpose == PurposeProfileAmendment {
		facts.VAT, err = hasActiveRefundType(ctx, tx, app.Party, []string{countrypack.TaxTypeVAT})
		if err != nil {
			return nil, err
		}
	}
	people, err := s.applicationPeople(app.Profile)
	if err != nil {
		return nil, err
	}
	directors, owners := s.screeningKeys(people, day)
	if err := loadEntryFacts(ctx, tx, app, directors, owners, &facts); err != nil {
		return nil, err
	}
	score := s.pack.ScoreEntry(facts)
	return &score, nil
}

func (s *Service) screeningKeys(people []OwnershipParty, day string) (directors, owners []string) {
	for _, person := range people {
		if person.Identifier == "" || !stakeActive(person, day) {
			continue
		}
		key := s.protectedKey.BlindIndex("ownership-person", person.Identifier)
		if person.Role == directorRole {
			directors = append(directors, key)
		}
		if partyQualifies(person, s.pack.ControllingPersons.ThresholdPercent) {
			owners = append(owners, key)
		}
	}
	return directors, owners
}
