package registration

import (
	"context"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/party"
)

// Keep linked factors out of the applicant-facing trade risk preview.
func (s *Service) recordEntryScore(ctx context.Context, tx pgx.Tx, app Application, now time.Time, stage string) error {
	if app.Purpose == PurposeProfileAmendment {
		route, _, err := loadTierRoute(ctx, tx, app.Reference, app.Revision)
		if err != nil || route.Tier != countrypack.ChangeTierHigh {
			return err
		}
	}
	day := now.UTC().Format(time.DateOnly)
	first, err := previewFirstImportIntentOn(ctx, tx, app, day)
	if err != nil {
		return err
	}
	facts := countrypack.EntryFacts{
		RiskFacts: party.RiskFacts(app.Kind, app.Profile, first, day),
		Sector:    stringValue(app.Profile.PrimarySector),
		VAT:       slices.ContainsFunc(app.Selections, func(c countrypack.TaxChoice) bool { return c.Type == countrypack.TaxTypeVAT }),
	}
	if !facts.VAT && app.Purpose == PurposeProfileAmendment {
		facts.VAT, err = hasActiveRefundType(ctx, tx, app.Party, []string{countrypack.TaxTypeVAT})
		if err != nil {
			return err
		}
	}
	people, err := s.applicationPeople(app.Profile)
	if err != nil {
		return err
	}
	directors, owners := s.screeningKeys(people, day)
	if err := loadEntryFacts(ctx, tx, app, directors, owners, &facts); err != nil {
		return err
	}
	return insertEntryScore(ctx, tx, app, now, stage, s.pack.Edition, s.pack.ScoreEntry(facts))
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
