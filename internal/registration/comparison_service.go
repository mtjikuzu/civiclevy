package registration

import (
	"context"
	"slices"

	"github.com/mtjikuzu/civiclevy/internal/auth"
	"github.com/mtjikuzu/civiclevy/internal/duplicate"
)

func (s *Service) hydrateComparisons(ctx context.Context, actor auth.Principal, app *Application) error {
	id := string(actor.ID)
	if id == "" || id == app.Owner || id == app.Maker || slices.Contains(app.Contributors, id) || !s.assignmentMatches(actor, app.Office, app.segment) {
		return nil
	}
	reviewer := s.showCandidates(actor, *app)
	if !reviewer && !actor.HasRole(auth.RoleSupervisor) {
		return nil
	}
	candidates, err := s.duplicate.Candidates(ctx, app.Reference, app.Revision)
	if err != nil {
		return err
	}
	app.ReviewSignals, err = loadReviewSignals(ctx, s.store, *app)
	if err != nil {
		return err
	}
	if !reviewer {
		candidates = s.supervisorCandidates(candidates)
	}
	app.Candidates = candidates
	if len(candidates) == 0 {
		return nil
	}
	return s.addCandidateComparisons(ctx, actor, app)
}

func (s *Service) addCandidateComparisons(ctx context.Context, actor auth.Principal, app *Application) error {
	candidates := app.Candidates
	subject, err := subjectFromProfile(app.Kind, app.Profile)
	if err != nil {
		return err
	}
	records, err := loadComparisonRecords(ctx, s.store, candidates)
	if err != nil {
		return err
	}
	app.Candidates = slices.DeleteFunc(candidates, func(c duplicate.Candidate) bool {
		record, ok := records[c.CandidateReference]
		return !ok || !s.assignmentMatches(actor, record.office, record.segment)
	})
	if !actor.HasAnyRole(auth.RoleChecker, auth.RoleSupervisor) {
		return nil
	}
	for i, c := range app.Candidates {
		addComparison(&app.Candidates[i], subject, records[c.CandidateReference], actor.HasRole(auth.RoleChecker))
	}
	return nil
}

func (s *Service) supervisorCandidates(candidates []duplicate.Candidate) []duplicate.Candidate {
	open, confirmed := candidateCounts(candidates)
	return slices.DeleteFunc(candidates, func(c duplicate.Candidate) bool {
		if c.MatchBand == duplicate.MatchBandAdvisory {
			return false
		}
		return open != 0 || confirmed != 0 || c.Resolution != duplicate.ResolutionDistinct || !s.duplicate.VerifyDisposition(c)
	})
}
