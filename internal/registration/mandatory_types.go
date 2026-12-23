package registration

import (
	"context"
	"slices"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/domain"
	"github.com/mtjikuzu/civiclevy/internal/party"
)

// Only directly eligible head-office accounts are automatic. An election
// for the same account supplies its declaration, with the statutory start policy taking precedence.
func (s *Service) splitMandatoryTypes(app Application, requested []countrypack.TaxChoice, today string) (mandatory, remaining []countrypack.TaxChoice) {
	if app.Purpose == party.PurposeDigitalVAT {
		return requested, nil
	}
	if app.Profile.Subtype == nil {
		return nil, requested
	}
	candidates := s.mandatoryCandidates(app.Profile, today)
	facts := party.TaxChoiceFacts(app.Profile, today, true, true)
	decisions := s.pack.EvaluateTaxChoices(candidates, facts, s.evalOptions()...)
	remaining = slices.Clone(requested)
	for i, decision := range decisions {
		if decision.Outcome != countrypack.TaxOutcomeDirectlyEligible {
			continue
		}
		choice := candidates[i]
		index := slices.IndexFunc(remaining, func(r countrypack.TaxChoice) bool { return r.Type == choice.Type && r.BranchReference == "" })
		if index >= 0 {
			// A compulsory order retains its own statutory date and notice.
			if app.Compulsory != nil {
				continue
			}
			choice.Details = remaining[index].Details
			if tax, _ := s.pack.TaxDefinition(choice.Type); tax.IncomeStart == countrypack.IncomeCommencement {
				choice.RequestedStart = remaining[index].RequestedStart
			}
			remaining = slices.Delete(remaining, index, index+1)
		}
		mandatory = append(mandatory, choice)
	}
	return mandatory, remaining
}

func (s *Service) mandatoryCandidates(profile party.Profile, today string) []countrypack.TaxChoice {
	subtype, _ := s.pack.FindSubtype(*profile.Subtype)
	policy, _ := s.pack.FindAccreditation(subtype.Code)
	number, from, until, _ := profileAccreditation(profile)
	accredited := number != "" && from <= today && today < until
	var candidates []countrypack.TaxChoice
	for _, code := range subtype.MandatoryTaxTypes {
		if accredited && policy.TaxTypeExempt(code) {
			continue
		}
		candidates = append(candidates, countrypack.TaxChoice{Type: code})
	}
	return candidates
}

func (s *Service) activateMandatoryTypes(ctx context.Context, tx pgx.Tx, input typePersistInput, choices []countrypack.TaxChoice, digital bool) error {
	input.choices = choices
	input.runApproval = true
	input.mandatory = true
	regs, err := s.persistTypeRegistrations(ctx, tx, input)
	if err != nil {
		return err
	}
	if digital && regs[0].State == TypeRegistrationStateApproved && regs[0].EffectiveStart <= input.now.Format(isoDateLayout) {
		return domain.NewConflict(domain.ReasonTypeStateRefused, "/type_registration", "mandatory type registration state was not expected")
	}
	return nil
}
