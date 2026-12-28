package duplicate

import (
	"strings"
	"testing"

	"github.com/mtjikuzu/civiclevy/internal/clock"
	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/store"
	"github.com/mtjikuzu/civiclevy/internal/testpack"
)

func e12cPackWithThresholds(t *testing.T, advisory, block int) *countrypack.Pack {
	t.Helper()
	pack, err := testpack.Default(clock.NewFixedClock(fixedInstant))
	if err != nil {
		t.Fatalf("load pack: %v", err)
	}
	copyPack := *pack
	copyPack.NameComparison.AdvisoryThreshold = advisory
	copyPack.NameComparison.BlockThreshold = block
	return &copyPack
}

func TestE12cScoreNamesUsesConfiguredOrderedThresholds(t *testing.T) {
	t.Parallel()
	_ = t.Context()
	advisory := e12cPackWithThresholds(t, 91, 95)
	result := ScoreNames(advisory, Names{OfficialName: "Katherine Johnson"}, Names{OfficialName: "Kathoxine Johnson"})
	if result.Matched || result.Criterion != "" {
		t.Fatalf("score below custom advisory = %+v, want no match", result)
	}
	blocking := e12cPackWithThresholds(t, 80, 90)
	result = ScoreNames(blocking, Names{OfficialName: "Katherine Johnson"}, Names{OfficialName: "Kathoxine Johnson"})
	if !result.Matched || result.Criterion != CriterionNameSimilar || result.Band != MatchBandBlocking || result.Score != 90 {
		t.Fatalf("score at custom blocking = %+v, want blocking at 90", result)
	}
	atAdvisory := e12cPackWithThresholds(t, 90, 95)
	if got := ScoreNames(atAdvisory, Names{OfficialName: "Katherine Johnson"}, Names{OfficialName: "Kathoxine Johnson"}); !got.Matched || got.Band != MatchBandAdvisory {
		t.Fatalf("score at custom advisory boundary = %+v, want advisory because threshold is inclusive", got)
	}
}

func TestE12cAdvisoryCandidatePersistsScoresAndDoesNotBlockApproval(t *testing.T) {
	t.Parallel()
	svc, st, pack := newTestService(t)
	existing, err := svc.Reserve(t.Context(), reservationCommand("application-e12c-existing", 1,
		individualSubject("000000001", "Katherine Johnson")))
	if err != nil {
		t.Fatalf("Reserve existing error = %v", err)
	}
	assertE12cAdvisoryCandidate(t, svc, st, existing.Reference)
	assertE12cBelowAdvisory(t, svc, st, pack)
}

func assertE12cAdvisoryCandidate(t *testing.T, svc *Service, st *store.Store, existingReference string) {
	t.Helper()
	advisory, err := svc.Screen(t.Context(), screeningCommand("application-e12c-advisory", 1,
		individualSubject("000000002", "Kathoxine Johnson")))
	if err != nil {
		t.Fatalf("Screen advisory error = %v", err)
	}
	if len(advisory.Candidates) != 1 || advisory.NewCandidates != 1 {
		t.Fatalf("advisory screening = %+v, want one candidate", advisory)
	}
	candidate := advisory.Candidates[0]
	if candidate.CandidateReference != existingReference || candidate.Criterion != CriterionNameSimilar ||
		candidate.MatchBand != MatchBandAdvisory || candidate.Score != 90 || len(candidate.FieldScores) != 1 {
		t.Fatalf("advisory candidate = %+v", candidate)
	}
	field := candidate.FieldScores[0]
	if field.Field != "official_name:official_name" || field.ApplicationValue != "kathoxine johnson" ||
		field.CandidateValue != "katherine johnson" || field.Score != 90 {
		t.Fatalf("advisory field score = %+v", field)
	}
	if !strings.Contains(candidate.Reason, "score 90") {
		t.Fatalf("advisory reason = %q, want score", candidate.Reason)
	}
	fresh := freshCandidate(t, st, "application-e12c-advisory", 1, existingReference)
	if fresh.Score != 90 || fresh.MatchBand != MatchBandAdvisory || len(fresh.FieldScores) != 1 ||
		fresh.FieldScores[0] != field || fresh.Resolution != ResolutionOpen {
		t.Fatalf("fresh advisory candidate = %+v", fresh)
	}
	check, err := svc.CheckApproval(t.Context(), approvalCommand("application-e12c-advisory", 1,
		individualSubject("000000002", "Kathoxine Johnson")))
	if err != nil {
		t.Fatalf("CheckApproval advisory error = %v", err)
	}
	if !check.Allowed || check.Held || check.Open != 0 || check.Confirmed != 0 || check.NewCandidates != 0 {
		t.Fatalf("advisory approval check = %+v, want allowed without blocking", check)
	}
}

func assertE12cBelowAdvisory(t *testing.T, svc *Service, st *store.Store, pack *countrypack.Pack) {
	t.Helper()
	below, err := svc.Screen(t.Context(), screeningCommand("application-e12c-below", 1,
		individualSubject("000000003", "eatherine Jehnson")))
	if err != nil {
		t.Fatalf("Screen below advisory error = %v", err)
	}
	if len(below.Candidates) != 0 || below.NewCandidates != 0 {
		t.Fatalf("below advisory screening = %+v, want no candidate", below)
	}
	if got := pack.NameComparison.AdvisoryThreshold; got != 80 {
		t.Fatalf("default advisory threshold = %d, want 80", got)
	}
	if got := scalarInt(t, st, `SELECT count(*) FROM review_candidate WHERE application = 'application-e12c-below'`); got != 0 {
		t.Fatalf("below advisory persisted candidates = %d, want 0", got)
	}
	belowCheck, err := svc.CheckApproval(t.Context(), approvalCommand("application-e12c-below", 1,
		individualSubject("000000003", "eatherine Jehnson")))
	if err != nil || !belowCheck.Allowed || belowCheck.Held {
		t.Fatalf("below advisory approval check = %+v/%v, want allowed", belowCheck, err)
	}
}
