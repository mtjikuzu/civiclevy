package duplicate

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/auth"
	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/domain"
	"github.com/mtjikuzu/civiclevy/internal/store"
)

func checker(office auth.Office, id string) auth.Principal {
	return auth.Principal{
		ID:      domain.PrincipalID(id),
		Roles:   []auth.Role{auth.RoleChecker},
		Office:  office,
		Offices: []auth.Office{office},
	}
}

func TestScreenNameRuleCandidatesReasonsAndPersistence(t *testing.T) {
	t.Parallel()
	svc, st, _ := newTestService(t)
	existingCmd := reservationCommand("application-existing", 1, individualSubject("000000001", "Katherine Johnson"))
	existingCmd.Office = "B"
	existing, err := svc.Reserve(t.Context(), existingCmd)
	if err != nil {
		t.Fatalf("Reserve existing error = %v", err)
	}

	cmd := screeningCommand("application-single", 1, individualSubject("000000002", "Katharine Johnson"))
	cmd.Subject.Locality = "City"
	result, err := svc.Screen(t.Context(), cmd)
	if err != nil {
		t.Fatalf("Screen single-edit error = %v", err)
	}
	if len(result.Candidates) != 1 || result.NewCandidates != 1 {
		t.Fatalf("similar screening = %+v, want one new candidate", result)
	}
	candidate := result.Candidates[0]
	assertSimilarCandidate(t, candidate, existing)
	assertFreshCandidateMatches(t, freshCandidate(t, st, "application-single", 1, existing.Reference), candidate)
	if got := scalarInt(t, st,
		`SELECT count(*) FROM history_record WHERE target = 'application-single' AND target_revision = 1 AND action = 'review_candidates_screened' AND correlation_reference = 'req-screen-application-single'`); got != 1 {
		t.Fatalf("screening history rows = %d, want 1", got)
	}

	again, err := svc.Screen(t.Context(), cmd)
	if err != nil {
		t.Fatalf("rescreen error = %v", err)
	}
	if len(again.Candidates) != 1 || again.NewCandidates != 0 {
		t.Fatalf("rescreen = %+v, want no new candidates", again)
	}
	if got := scalarInt(t, st, `SELECT count(*) FROM history_record WHERE action = 'review_candidates_screened'`); got != 1 {
		t.Fatalf("screening history rows after rescreen = %d, want 1", got)
	}

	twoEdits, err := svc.Screen(t.Context(), screeningCommand("application-two", 1,
		individualSubject("000000003", "Kathoxine Johnson")))
	if err != nil {
		t.Fatalf("Screen two-edit error = %v", err)
	}
	if len(twoEdits.Candidates) != 1 || twoEdits.NewCandidates != 1 ||
		twoEdits.Candidates[0].MatchBand != MatchBandAdvisory {
		t.Fatalf("two-edit screening = %+v, want one advisory comparison", twoEdits)
	}
	if got := scalarInt(t, st, `SELECT count(*) FROM review_candidate WHERE application = 'application-two' AND match_band = 'advisory'`); got != 1 {
		t.Fatalf("two-edit persisted candidates = %d, want 1 advisory", got)
	}

	assertScreenEquality(t, svc)
	assertScreenShortNames(t, svc)
	assertScreenBadCases(t, svc)
	assertScreenTxPersists(t, svc, st)
}

func assertSimilarCandidate(t *testing.T, candidate Candidate, existing Reservation) {
	t.Helper()
	if candidate.Criterion != CriterionNameSimilar || candidate.CandidateReference != existing.Reference ||
		candidate.CandidateKind != StatePending || candidate.CandidateApplication != "application-existing" ||
		candidate.Office != "A" || candidate.Resolution != ResolutionOpen {
		t.Fatalf("similar candidate = %+v", candidate)
	}
	if candidate.Score < 95 || candidate.MatchBand != MatchBandBlocking || len(candidate.FieldScores) != 1 ||
		candidate.FieldScores[0].Field != "official_name:official_name" || candidate.FieldScores[0].Score != candidate.Score {
		t.Fatalf("similar candidate scores = %+v", candidate)
	}
	if !strings.Contains(candidate.Reason, "resembles") {
		t.Fatalf("similar reason = %q", candidate.Reason)
	}
	if strings.Join(candidate.Corroboration, ",") != "birth_date" {
		t.Fatalf("similar corroboration = %v", candidate.Corroboration)
	}
}

func assertFreshCandidateMatches(t *testing.T, fresh, candidate Candidate) {
	t.Helper()
	if fresh.Criterion != candidate.Criterion || fresh.Reason != candidate.Reason ||
		fresh.Score != candidate.Score || fresh.MatchBand != candidate.MatchBand ||
		len(fresh.FieldScores) != 1 || fresh.FieldScores[0] != candidate.FieldScores[0] ||
		fresh.Resolution != ResolutionOpen || fresh.Reviewer != "" || fresh.ResolutionReason != "" ||
		fresh.ResolvedAt != nil || fresh.PackVersion != "EXAMPLE-1" || !fresh.CreatedAt.Equal(fixedInstant) {
		t.Fatalf("fresh candidate = %+v", fresh)
	}
}

func assertScreenEquality(t *testing.T, svc *Service) {
	t.Helper()
	equal, err := svc.Screen(t.Context(), screeningCommand("application-equal", 1,
		individualSubject("000000004", "KATHERINE, JOHNSON!")))
	if err != nil {
		t.Fatalf("Screen equality error = %v", err)
	}
	if len(equal.Candidates) != 1 || equal.Candidates[0].Criterion != CriterionNameEqual ||
		equal.Candidates[0].Reason != "official name equals candidate official name" {
		t.Fatalf("equality screening = %+v", equal)
	}
	if strings.Join(equal.Candidates[0].Corroboration, ",") != "birth_date,locality" {
		t.Fatalf("equality corroboration = %v", equal.Candidates[0].Corroboration)
	}
}

func assertScreenShortNames(t *testing.T, svc *Service) {
	t.Helper()
	short, err := svc.Reserve(t.Context(), reservationCommand("application-short", 1,
		individualSubject("000000005", "Ada")))
	if err != nil {
		t.Fatalf("Reserve short error = %v", err)
	}
	shortEdit, err := svc.Screen(t.Context(), screeningCommand("application-short-edit", 1,
		individualSubject("000000006", "Aba")))
	if err != nil {
		t.Fatalf("Screen short edit error = %v", err)
	}
	if len(shortEdit.Candidates) != 0 {
		t.Fatalf("short one-edit screening = %+v, want none", shortEdit)
	}
	shortEqual, err := svc.Screen(t.Context(), screeningCommand("application-short-equal", 1,
		individualSubject("000000007", "ada!")))
	if err != nil {
		t.Fatalf("Screen short equal error = %v", err)
	}
	if len(shortEqual.Candidates) != 1 || shortEqual.Candidates[0].CandidateReference != short.Reference ||
		shortEqual.Candidates[0].Criterion != CriterionNameEqual {
		t.Fatalf("short equal screening = %+v", shortEqual)
	}
}

func assertScreenBadCases(t *testing.T, svc *Service) {
	t.Helper()
	badCases := []struct {
		name string
		cmd  ScreeningCommand
		want error
	}{
		{name: "blank application", cmd: ScreeningCommand{Application: " ", Revision: 1, Subject: individualSubject("000000008", "Bad")}, want: domain.ErrInvalid},
		{name: "zero revision", cmd: ScreeningCommand{Application: "application-bad", Revision: 0, Subject: individualSubject("000000008", "Bad")}, want: domain.ErrInvalid},
		{name: "incomplete identity", cmd: screeningCommand("application-bad", 1, Subject{Kind: KindIndividual}), want: ErrIncompleteIdentity},
		{name: "invalid issuer", cmd: screeningCommand("application-bad", 1, Subject{Kind: KindIndividual, Issuer: "AWAY", DocumentKind: "card", Number: "000000008"}), want: domain.ErrInvalid},
	}
	for _, tc := range badCases {
		if _, err := svc.Screen(t.Context(), tc.cmd); !errors.Is(err, tc.want) {
			t.Fatalf("%s: Screen error = %v, want %v", tc.name, err, tc.want)
		}
	}
}

func assertScreenTxPersists(t *testing.T, svc *Service, st *store.Store) {
	t.Helper()
	if err := withTx(t, st, func(ctx context.Context, tx pgx.Tx) error {
		txScreening, err := svc.ScreenTx(ctx, tx, screeningCommand("application-tx-screen", 1,
			individualSubject("000000009", "Katharine Johnson")))
		if err != nil {
			return err
		}
		if len(txScreening.Candidates) != 1 {
			t.Fatalf("ScreenTx candidates = %+v, want one", txScreening.Candidates)
		}
		return nil
	}); err != nil {
		t.Fatalf("ScreenTx error = %v", err)
	}
	if got := scalarInt(t, st, `SELECT count(*) FROM review_candidate WHERE application = 'application-tx-screen' AND revision = 1`); got != 1 {
		t.Fatalf("ScreenTx persisted rows = %d, want 1", got)
	}
}

func TestScreenUsesConfiguredPackThreshold(t *testing.T) {
	t.Parallel()
	svc, st, _ := newTestServiceWith(t, func(pack *countrypack.Pack) {
		pack.NameComparison.MinLengthForEdit = 8
	})
	if _, err := svc.Reserve(t.Context(), reservationCommand("application-short-threshold", 1,
		individualSubject("000000001", "Helena"))); err != nil {
		t.Fatalf("Reserve error = %v", err)
	}
	result, err := svc.Screen(t.Context(), screeningCommand("application-threshold", 1,
		individualSubject("000000002", "Helina")))
	if err != nil {
		t.Fatalf("Screen below threshold error = %v", err)
	}
	if len(result.Candidates) != 0 {
		t.Fatalf("configured threshold candidates = %+v, want none", result)
	}
	equal, err := svc.Screen(t.Context(), screeningCommand("application-threshold-equal", 1,
		individualSubject("000000003", "HELENA!")))
	if err != nil {
		t.Fatalf("Screen equal error = %v", err)
	}
	if len(equal.Candidates) != 1 || equal.Candidates[0].Criterion != CriterionNameEqual {
		t.Fatalf("equality candidate = %+v", equal)
	}
	if got := scalarInt(t, st, `SELECT count(*) FROM review_candidate WHERE application = 'application-threshold'`); got != 0 {
		t.Fatalf("threshold candidates persisted = %d, want 0", got)
	}
}

func TestScreenOrganisationAliasesAndCorroboration(t *testing.T) {
	t.Parallel()
	svc, st, _ := newTestService(t)
	existing, err := svc.Reserve(t.Context(), reservationCommand("application-org-existing", 1,
		organisationSubject("00001234", "Example Holdings Ltd", "Exco")))
	if err != nil {
		t.Fatalf("Reserve organisation error = %v", err)
	}
	cmd := screeningCommand("application-org-new", 1, organisationSubject("00005678", "exco", ""))
	cmd.Subject.Locality = " town "
	result, err := svc.Screen(t.Context(), cmd)
	if err != nil {
		t.Fatalf("Screen alias error = %v", err)
	}
	if len(result.Candidates) != 1 {
		t.Fatalf("alias screening = %+v, want one candidate", result)
	}
	candidate := result.Candidates[0]
	if candidate.CandidateReference != existing.Reference || candidate.Criterion != CriterionNameEqual ||
		candidate.Reason != "official name equals candidate alias" {
		t.Fatalf("alias candidate = %+v", candidate)
	}
	if strings.Join(candidate.Corroboration, ",") != "locality" {
		t.Fatalf("alias corroboration = %v", candidate.Corroboration)
	}
	if got := scalarInt(t, st, `SELECT count(*) FROM review_candidate WHERE application = 'application-org-new' AND criterion = 'name_equal'`); got != 1 {
		t.Fatalf("alias candidate rows = %d, want 1", got)
	}
}

func TestPriorRejectionScreeningAndLineageExclusion(t *testing.T) {
	t.Parallel()
	svc, st, _ := newTestService(t)
	oldCmd := reservationCommand("application-old", 1, individualSubject("000000001", "Unique Old Name"))
	oldCmd.Lineage = "application-old"
	if _, err := svc.Reserve(t.Context(), oldCmd); err != nil {
		t.Fatalf("Reserve old error = %v", err)
	}
	if err := withTx(t, st, func(ctx context.Context, tx pgx.Tx) error {
		_, err := svc.RejectApplicationTx(ctx, tx, TransitionCommand{
			Application: "application-old", Revision: 1, Reason: "confirmed duplicate",
			Actor: domain.PrincipalID("principal-checker-a"), Office: "A", RequestID: "req-reject-old",
		})
		return err
	}); err != nil {
		t.Fatalf("RejectApplicationTx error = %v", err)
	}

	newSubject := individualSubject("000000001", "Completely Different Name")
	newSubject.BirthDate = ""
	newCmd := screeningCommand("application-new-lineage", 1, newSubject)
	newCmd.Lineage = "application-new-lineage"
	result, err := svc.Screen(t.Context(), newCmd)
	if err != nil {
		t.Fatalf("Screen prior rejection error = %v", err)
	}
	if len(result.Candidates) != 1 {
		t.Fatalf("prior rejection screening = %+v, want one candidate", result)
	}
	candidate := result.Candidates[0]
	if candidate.Criterion != CriterionPriorRejection || candidate.CandidateKind != StateRejected ||
		candidate.CandidateApplication != "application-old" ||
		candidate.Reason != "candidate was previously rejected for the same identity key" {
		t.Fatalf("prior rejection candidate = %+v", candidate)
	}
	if strings.Join(candidate.Corroboration, ",") != "locality" {
		t.Fatalf("prior rejection corroboration = %v", candidate.Corroboration)
	}
	fresh := freshCandidate(t, st, "application-new-lineage", 1, candidate.CandidateReference)
	if fresh.Criterion != CriterionPriorRejection || fresh.Resolution != ResolutionOpen {
		t.Fatalf("fresh prior rejection candidate = %+v", fresh)
	}

	correctedCmd := screeningCommand("application-corrected", 2, individualSubject("000000001", "Another Unique Name"))
	correctedCmd.Lineage = "application-old"
	corrected, err := svc.Screen(t.Context(), correctedCmd)
	if err != nil {
		t.Fatalf("Screen corrected lineage error = %v", err)
	}
	if len(corrected.Candidates) != 0 || corrected.NewCandidates != 0 {
		t.Fatalf("same-lineage rejection screening = %+v, want none", corrected)
	}
	if got := scalarInt(t, st, `SELECT count(*) FROM review_candidate WHERE application = 'application-corrected'`); got != 0 {
		t.Fatalf("same-lineage candidates persisted = %d, want 0", got)
	}
}

func TestIndependentResolutionsStillBlockApproval(t *testing.T) {
	t.Parallel()
	svc, st, _ := newTestService(t)
	first, err := svc.Reserve(t.Context(), reservationCommand("application-candidate-one", 1,
		individualSubject("000000011", "Katherine Johnson")))
	if err != nil {
		t.Fatalf("Reserve first candidate error = %v", err)
	}
	second, err := svc.Reserve(t.Context(), reservationCommand("application-candidate-two", 1,
		individualSubject("000000012", "Katharine Johnson")))
	if err != nil {
		t.Fatalf("Reserve second candidate error = %v", err)
	}
	screen, err := svc.Screen(t.Context(), screeningCommand("application-review", 1,
		individualSubject("000000013", "Katherine Johnson")))
	if err != nil {
		t.Fatalf("Screen error = %v", err)
	}
	assertIndependentScreenCriteria(t, screen, first.Reference, second.Reference)
	assertIndependentResolution(t, svc, st, first.Reference, second.Reference)
}

func assertIndependentScreenCriteria(t *testing.T, screen Screening, firstRef, secondRef string) {
	t.Helper()
	if len(screen.Candidates) != 2 || screen.NewCandidates != 2 {
		t.Fatalf("screening = %+v, want two candidates", screen)
	}
	criteria := map[string]string{}
	for _, candidate := range screen.Candidates {
		criteria[candidate.CandidateReference] = candidate.Criterion
	}
	if criteria[firstRef] != CriterionNameEqual || criteria[secondRef] != CriterionNameSimilar {
		t.Fatalf("candidate criteria = %+v", criteria)
	}
}

func assertIndependentResolution(t *testing.T, svc *Service, st *store.Store, firstRef, secondRef string) {
	t.Helper()
	before, err := svc.CheckApproval(t.Context(), approvalCommand("application-review", 1,
		individualSubject("000000013", "Katherine Johnson")))
	if err != nil {
		t.Fatalf("CheckApproval before resolution error = %v", err)
	}
	if before.Allowed || !before.Held || before.Open != 2 || before.NewCandidates != 0 {
		t.Fatalf("approval before resolution = %+v, want held with two open", before)
	}
	assertIndependentValidation(t, svc, st, firstRef)
	assertIndependentFirstResolve(t, svc, st, firstRef, secondRef)
	assertIndependentRefusals(t, svc, st, firstRef)
	assertIndependentSecondResolve(t, svc, secondRef)
}

func assertIndependentValidation(t *testing.T, svc *Service, st *store.Store, firstRef string) {
	t.Helper()
	validationCases := []ResolveCommand{
		{Application: " ", Revision: 1, CandidateReference: firstRef, Resolution: ResolutionDistinct, Reason: "ok"},
		{Application: "application-review", Revision: 0, CandidateReference: firstRef, Resolution: ResolutionDistinct, Reason: "ok"},
		{Application: "application-review", Revision: 1, CandidateReference: " ", Resolution: ResolutionDistinct, Reason: "ok"},
		{Application: "application-review", Revision: 1, CandidateReference: firstRef, Resolution: "maybe", Reason: "ok"},
		{Application: "application-review", Revision: 1, CandidateReference: firstRef, Resolution: ResolutionDistinct, Reason: "   "},
		{Application: "application-review", Revision: 1, CandidateReference: firstRef, Resolution: ResolutionConfirmed, Reason: ""},
	}
	for _, cmd := range validationCases {
		if _, err := svc.Resolve(t.Context(), cmd); !errors.Is(err, domain.ErrInvalid) {
			t.Fatalf("Resolve validation command %+v error = %v, want ErrInvalid", cmd, err)
		}
	}
	if fresh := freshCandidate(t, st, "application-review", 1, firstRef); fresh.Resolution != ResolutionOpen {
		t.Fatalf("candidate changed by invalid resolution: %+v", fresh)
	}
}

func assertIndependentFirstResolve(t *testing.T, svc *Service, st *store.Store, firstRef, secondRef string) {
	t.Helper()
	resolved, err := svc.Resolve(t.Context(), ResolveCommand{
		Application: "application-review", Revision: 1, CandidateReference: firstRef,
		Resolution: ResolutionDistinct, Reason: "verified different person", Actor: checker("A", "principal-checker-a"),
		RequestID: "req-resolve-first",
	})
	if err != nil {
		t.Fatalf("Resolve first error = %v", err)
	}
	if resolved.Resolution != ResolutionDistinct || resolved.Reviewer != "principal-checker-a" ||
		resolved.ResolutionReason != "verified different person" || resolved.ResolvedAt == nil ||
		!resolved.ResolvedAt.Equal(fixedInstant) {
		t.Fatalf("resolved candidate = %+v", resolved)
	}
	freshFirst := freshCandidate(t, st, "application-review", 1, firstRef)
	if freshFirst.Resolution != ResolutionDistinct || freshFirst.Reviewer != "principal-checker-a" ||
		freshFirst.ResolutionReason != "verified different person" || freshFirst.ResolvedAt == nil {
		t.Fatalf("fresh resolved first candidate = %+v", freshFirst)
	}
	freshSecond := freshCandidate(t, st, "application-review", 1, secondRef)
	if freshSecond.Resolution != ResolutionOpen || freshSecond.Reviewer != "" {
		t.Fatalf("second candidate changed by first resolution: %+v", freshSecond)
	}
	if got := scalarInt(t, st,
		`SELECT count(*) FROM history_record WHERE target = 'application-review' AND target_revision = 1 AND action = 'review_candidate_resolved' AND actor = 'principal-checker-a' AND office = 'A' AND previous_state = 'open' AND next_state = 'distinct' AND reason = 'verified different person' AND channel = 'staff' AND correlation_reference = 'req-resolve-first'`); got != 1 {
		t.Fatalf("resolution history rows = %d, want 1", got)
	}
}

func assertIndependentRefusals(t *testing.T, svc *Service, st *store.Store, firstRef string) {
	t.Helper()
	if _, err := svc.Resolve(t.Context(), ResolveCommand{
		Application: "application-review", Revision: 1, CandidateReference: firstRef,
		Resolution: ResolutionDistinct, Reason: "again", Actor: checker("A", "principal-checker-a"), RequestID: "req-resolve-again",
	}); !errors.Is(err, domain.ErrConflict) {
		t.Fatalf("Resolve already resolved error = %v, want ErrConflict", err)
	}
	if got := scalarInt(t, st,
		`SELECT count(*) FROM audit_record WHERE action = 'refusal' AND request_id = 'req-resolve-again' AND target = 'identity-candidate' AND reason = 'already_resolved'`); got != 1 {
		t.Fatalf("already resolved refusal audit rows = %d, want 1", got)
	}
	if _, err := svc.Resolve(t.Context(), ResolveCommand{
		Application: "application-review", Revision: 1, CandidateReference: "identity-absent",
		Resolution: ResolutionDistinct, Reason: "absent", Actor: checker("A", "principal-checker-a"), RequestID: "req-resolve-missing",
	}); !errors.Is(err, domain.ErrNotFound) {
		t.Fatalf("Resolve missing candidate error = %v, want ErrNotFound", err)
	}
	if got := scalarInt(t, st,
		`SELECT count(*) FROM audit_record WHERE action = 'refusal' AND request_id = 'req-resolve-missing' AND reason = 'not_found'`); got != 1 {
		t.Fatalf("missing candidate refusal audit rows = %d, want 1", got)
	}
	afterOne, err := svc.CheckApproval(t.Context(), approvalCommand("application-review", 1,
		individualSubject("000000013", "Katherine Johnson")))
	if err != nil {
		t.Fatalf("CheckApproval after one resolution error = %v", err)
	}
	if afterOne.Allowed || !afterOne.Held || afterOne.Open != 1 {
		t.Fatalf("approval after one dismissal = %+v, want still held by open candidate", afterOne)
	}
}

func assertIndependentSecondResolve(t *testing.T, svc *Service, secondRef string) {
	t.Helper()
	if _, err := svc.Resolve(t.Context(), ResolveCommand{
		Application: "application-review", Revision: 1, CandidateReference: secondRef,
		Resolution: ResolutionDistinct, Reason: "different locality evidence", Actor: checker("A", "principal-checker-a"),
		RequestID: "req-resolve-second",
	}); err != nil {
		t.Fatalf("Resolve second error = %v", err)
	}
	allowed, err := svc.CheckApproval(t.Context(), approvalCommand("application-review", 1,
		individualSubject("000000013", "Katherine Johnson")))
	if err != nil {
		t.Fatalf("CheckApproval after all resolutions error = %v", err)
	}
	if !allowed.Allowed || allowed.Held || allowed.Open != 0 || allowed.Confirmed != 0 || allowed.NewCandidates != 0 {
		t.Fatalf("approval after all dismissals = %+v, want allowed", allowed)
	}
}

func TestResolveAuthorizationAndSeparation(t *testing.T) {
	t.Parallel()
	svc, st, _ := newTestService(t)
	existing, err := svc.Reserve(t.Context(), reservationCommand("application-auth-existing", 1,
		individualSubject("000000001", "Katherine Johnson")))
	if err != nil {
		t.Fatalf("Reserve error = %v", err)
	}
	screen, err := svc.Screen(t.Context(), screeningCommand("application-auth", 1,
		individualSubject("000000002", "Katherine Johnson")))
	if err != nil {
		t.Fatalf("Screen error = %v", err)
	}
	if len(screen.Candidates) != 1 || screen.Candidates[0].CandidateReference != existing.Reference {
		t.Fatalf("screening = %+v", screen)
	}

	maker := auth.Principal{ID: domain.PrincipalID("principal-maker"), Roles: []auth.Role{auth.RoleMaker}, Office: "A", Offices: []auth.Office{"A"}}
	unassigned := auth.Principal{ID: domain.PrincipalID("principal-checker-unassigned"), Roles: []auth.Role{auth.RoleChecker}, Office: "C", Offices: []auth.Office{"A"}}
	unknownOffice := auth.Principal{ID: domain.PrincipalID("principal-checker-unknown"), Roles: []auth.Role{auth.RoleChecker}, Office: "Z", Offices: []auth.Office{"Z"}}
	wrongOffice := checker("B", "principal-checker-b")
	valid := checker("A", "principal-checker-a")
	base := ResolveCommand{
		Application: "application-auth", Revision: 1, CandidateReference: existing.Reference,
		Resolution: ResolutionDistinct, Reason: "evidence checked", RequestID: "req-auth",
	}

	forbiddenCases := []struct {
		name         string
		actor        auth.Principal
		contributors []domain.PrincipalID
	}{
		{name: "non-checker", actor: maker},
		{name: "empty actor", actor: auth.Principal{Roles: []auth.Role{auth.RoleChecker}, Office: "A", Offices: []auth.Office{"A"}}},
		{name: "unassigned office", actor: unassigned},
		{name: "unknown office", actor: unknownOffice},
		{name: "contributor", actor: valid, contributors: []domain.PrincipalID{"principal-checker-a"}},
	}
	for index, tc := range forbiddenCases {
		cmd := base
		cmd.Actor = tc.actor
		cmd.Contributors = tc.contributors
		cmd.RequestID = "req-auth-forbidden-" + string(rune('a'+index))
		if _, err := svc.Resolve(t.Context(), cmd); !errors.Is(err, domain.ErrForbidden) {
			t.Fatalf("%s: Resolve error = %v, want ErrForbidden", tc.name, err)
		}
		if got := scalarInt(t, st,
			`SELECT count(*) FROM audit_record WHERE action = 'refusal' AND request_id = $1 AND target = 'identity-candidate' AND reason = 'forbidden'`,
			cmd.RequestID); got != 1 {
			t.Fatalf("%s: refusal audit rows = %d, want 1", tc.name, got)
		}
	}

	crossOffice := base
	crossOffice.Actor = wrongOffice
	crossOffice.RequestID = "req-auth-wrong-office"
	if _, err := svc.Resolve(t.Context(), crossOffice); !errors.Is(err, domain.ErrNotFound) {
		t.Fatalf("wrong office Resolve error = %v, want ErrNotFound", err)
	}
	if got := scalarInt(t, st,
		`SELECT count(*) FROM audit_record WHERE request_id = 'req-auth-wrong-office' AND reason = 'not_found'`); got != 1 {
		t.Fatalf("wrong office refusal audit rows = %d, want 1", got)
	}
	if fresh := freshCandidate(t, st, "application-auth", 1, existing.Reference); fresh.Resolution != ResolutionOpen {
		t.Fatalf("candidate changed by refused resolutions: %+v", fresh)
	}

	okCmd := base
	okCmd.Actor = valid
	okCmd.RequestID = "req-auth-ok"
	resolved, err := svc.Resolve(t.Context(), okCmd)
	if err != nil {
		t.Fatalf("valid Resolve error = %v", err)
	}
	if resolved.Resolution != ResolutionDistinct {
		t.Fatalf("valid resolution = %+v", resolved)
	}
	if fresh := freshCandidate(t, st, "application-auth", 1, existing.Reference); fresh.Resolution != ResolutionDistinct {
		t.Fatalf("fresh valid resolution = %+v", fresh)
	}
}

func TestResolveTxCommitsAndRefusals(t *testing.T) {
	t.Parallel()
	svc, st, _ := newTestService(t)
	if _, err := svc.Reserve(t.Context(), reservationCommand("application-tx-review-existing", 1,
		individualSubject("000000001", "Katherine Johnson"))); err != nil {
		t.Fatalf("Reserve error = %v", err)
	}
	screen, err := svc.Screen(t.Context(), screeningCommand("application-tx-review", 1,
		individualSubject("000000002", "Katherine Johnson")))
	if err != nil {
		t.Fatalf("Screen error = %v", err)
	}
	ref := screen.Candidates[0].CandidateReference

	if _, err := svc.ResolveTx(t.Context(), nil, ResolveCommand{Application: "application-tx-review", Revision: 1, CandidateReference: ref, Resolution: ResolutionDistinct, Reason: "", Actor: checker("A", "principal-checker-a")}); !errors.Is(err, domain.ErrInvalid) {
		t.Fatalf("ResolveTx validation error = %v, want ErrInvalid", err)
	}

	if err := withTx(t, st, func(ctx context.Context, tx pgx.Tx) error {
		_, txErr := svc.ResolveTx(ctx, tx, ResolveCommand{
			Application: "application-tx-review", Revision: 1, CandidateReference: ref,
			Resolution: ResolutionDistinct, Reason: "checked in transaction", Actor: checker("A", "principal-checker-a"),
			RequestID: "req-resolve-tx",
		})
		return txErr
	}); err != nil {
		t.Fatalf("ResolveTx transaction error = %v", err)
	}
	if fresh := freshCandidate(t, st, "application-tx-review", 1, ref); fresh.Resolution != ResolutionDistinct || fresh.ResolutionReason != "checked in transaction" {
		t.Fatalf("fresh ResolveTx candidate = %+v", fresh)
	}

	if err := withTx(t, st, func(ctx context.Context, tx pgx.Tx) error {
		_, txErr := svc.ResolveTx(ctx, tx, ResolveCommand{
			Application: "application-tx-review", Revision: 1, CandidateReference: ref,
			Resolution: ResolutionDistinct, Reason: "again", Actor: checker("A", "principal-checker-a"),
			RequestID: "req-resolve-tx-again",
		})
		if !errors.Is(txErr, domain.ErrConflict) {
			t.Fatalf("ResolveTx conflict error = %v, want ErrConflict", txErr)
		}
		return nil
	}); err != nil {
		t.Fatalf("ResolveTx conflict transaction error = %v", err)
	}
	if got := scalarInt(t, st,
		`SELECT count(*) FROM audit_record WHERE request_id = 'req-resolve-tx-again' AND target = 'identity-candidate' AND reason = 'already_resolved'`); got != 1 {
		t.Fatalf("ResolveTx conflict refusal audit rows = %d, want 1", got)
	}
}

func TestConfirmedResolutionBlocksApproval(t *testing.T) {
	t.Parallel()
	svc, st, _ := newTestService(t)
	if _, err := svc.Reserve(t.Context(), reservationCommand("application-confirm-existing", 1,
		individualSubject("000000001", "Katherine Johnson"))); err != nil {
		t.Fatalf("Reserve error = %v", err)
	}
	screen, err := svc.Screen(t.Context(), screeningCommand("application-confirm", 1,
		individualSubject("000000002", "Katherine Johnson")))
	if err != nil {
		t.Fatalf("Screen error = %v", err)
	}
	verify := func(actor domain.PrincipalID) error {
		return withTx(t, st, func(ctx context.Context, tx pgx.Tx) error {
			return svc.CheckDispositionsTx(ctx, tx, "application-confirm", 1, actor)
		})
	}
	if svc.VerifyDisposition(screen.Candidates[0]) || verify("independent") != nil {
		t.Fatal("open candidate treated as a disposition")
	}
	ref := screen.Candidates[0].CandidateReference
	resolved, err := svc.Resolve(t.Context(), ResolveCommand{
		Application: "application-confirm", Revision: 1, CandidateReference: ref,
		Resolution: ResolutionConfirmed, Reason: "same person confirmed", Actor: checker("A", "principal-checker-a"),
		RequestID: "req-confirm-candidate",
	})
	if err != nil {
		t.Fatalf("Resolve confirmed error = %v", err)
	}
	if resolved.Resolution != ResolutionConfirmed {
		t.Fatalf("resolved = %+v", resolved)
	}
	if fresh := freshCandidate(t, st, "application-confirm", 1, ref); fresh.Resolution != ResolutionConfirmed {
		t.Fatalf("fresh confirmed candidate = %+v", fresh)
	}
	check, err := svc.CheckApproval(t.Context(), approvalCommand("application-confirm", 1,
		individualSubject("000000002", "Katherine Johnson")))
	if err != nil {
		t.Fatalf("CheckApproval error = %v", err)
	}
	if check.Allowed || check.Held || check.Open != 0 || check.Confirmed != 1 {
		t.Fatalf("approval with confirmed candidate = %+v, want blocked not held", check)
	}
	if err := verify("principal-checker-a"); !errors.Is(err, domain.ErrForbidden) {
		t.Fatalf("self decision = %v", err)
	}
	if err := verify("independent"); err != nil {
		t.Fatal(err)
	}
	if _, err := st.Exec(t.Context(), `UPDATE review_candidate SET reviewer='someone-else' WHERE application=$1`, resolved.Application); err != nil {
		t.Fatal(err)
	}
	if err := verify("independent"); !errors.Is(err, domain.ErrConflict) {
		t.Fatalf("tampered reviewer = %v", err)
	}
}

func TestEvidenceSignatureBindsRevisionAndFailsClosedOnKeyMismatch(t *testing.T) {
	t.Parallel()
	svc, _, pack := newTestService(t)
	sign := func(revision int) (string, error) {
		return svc.SignEvidenceRequest("application", revision, "controller", "Provide proof")
	}
	first, err := sign(1)
	if err != nil {
		t.Fatal(err)
	}
	second, err := sign(2)
	if err != nil || first == second {
		t.Fatalf("revision binding failed: %v", err)
	}
	pack.Credential.PublicKey = ""
	if _, err := sign(1); err == nil {
		t.Fatal("missing verification key accepted")
	}
	pack.Credential.SigningSeed = ""
	if _, err := sign(1); err == nil {
		t.Fatal("missing signing seed accepted")
	}
}

func TestCorrectionInvalidatesClearancesAndApprovalFindsNewCandidates(t *testing.T) {
	t.Parallel()
	svc, st, _ := newTestService(t)
	if _, err := svc.Reserve(t.Context(), reservationCommand("application-existing", 1,
		individualSubject("000000001", "Katherine Johnson"))); err != nil {
		t.Fatalf("Reserve existing error = %v", err)
	}
	subject := individualSubject("000000002", "Katharine Johnson")
	ref := assertCorrectionRev1Cleared(t, svc, subject)
	assertCorrectionRev2(t, svc, st, subject, ref)
	assertCorrectionNewTarget(t, svc, st)
}

func assertCorrectionRev1Cleared(t *testing.T, svc *Service, subject Subject) string {
	t.Helper()
	screen, err := svc.Screen(t.Context(), screeningCommand("application-review", 1, subject))
	if err != nil {
		t.Fatalf("Screen rev1 error = %v", err)
	}
	if len(screen.Candidates) != 1 {
		t.Fatalf("rev1 candidates = %+v", screen)
	}
	ref := screen.Candidates[0].CandidateReference
	if _, err := svc.Resolve(t.Context(), ResolveCommand{
		Application: "application-review", Revision: 1, CandidateReference: ref,
		Resolution: ResolutionDistinct, Reason: "rev1 cleared", Actor: checker("A", "principal-checker-a"),
		RequestID: "req-rev1-clear",
	}); err != nil {
		t.Fatalf("Resolve rev1 error = %v", err)
	}
	allowedRev1, err := svc.CheckApproval(t.Context(), approvalCommand("application-review", 1, subject))
	if err != nil {
		t.Fatalf("CheckApproval rev1 error = %v", err)
	}
	if !allowedRev1.Allowed {
		t.Fatalf("rev1 approval = %+v, want allowed", allowedRev1)
	}
	return ref
}

func assertCorrectionRev2(t *testing.T, svc *Service, st *store.Store, subject Subject, ref string) {
	t.Helper()
	blockedRev2, err := svc.CheckApproval(t.Context(), approvalCommand("application-review", 2, subject))
	if err != nil {
		t.Fatalf("CheckApproval rev2 error = %v", err)
	}
	if blockedRev2.Allowed || !blockedRev2.Held || blockedRev2.Open != 1 || blockedRev2.NewCandidates != 1 {
		t.Fatalf("rev2 approval = %+v, want held by fresh candidate", blockedRev2)
	}
	if fresh := freshCandidate(t, st, "application-review", 1, ref); fresh.Resolution != ResolutionDistinct {
		t.Fatalf("rev1 clearance changed: %+v", fresh)
	}
	if fresh := freshCandidate(t, st, "application-review", 2, ref); fresh.Resolution != ResolutionOpen {
		t.Fatalf("rev2 candidate = %+v, want open", fresh)
	}
	if _, err := svc.Resolve(t.Context(), ResolveCommand{
		Application: "application-review", Revision: 2, CandidateReference: ref,
		Resolution: ResolutionDistinct, Reason: "rev2 cleared", Actor: checker("A", "principal-checker-a"),
		RequestID: "req-rev2-clear",
	}); err != nil {
		t.Fatalf("Resolve rev2 error = %v", err)
	}
	allowedRev2, err := svc.CheckApproval(t.Context(), approvalCommand("application-review", 2, subject))
	if err != nil {
		t.Fatalf("CheckApproval rev2 after resolution error = %v", err)
	}
	if !allowedRev2.Allowed || allowedRev2.NewCandidates != 0 {
		t.Fatalf("rev2 approval after resolution = %+v, want allowed", allowedRev2)
	}
}

func assertCorrectionNewTarget(t *testing.T, svc *Service, st *store.Store) {
	t.Helper()
	targetSubject := individualSubject("000000010", "New Person")
	empty, err := svc.Screen(t.Context(), screeningCommand("application-target", 1, targetSubject))
	if err != nil {
		t.Fatalf("Screen target initial error = %v", err)
	}
	if len(empty.Candidates) != 0 {
		t.Fatalf("target initial screening = %+v, want none", empty)
	}
	allowedTarget, err := svc.CheckApproval(t.Context(), approvalCommand("application-target", 1, targetSubject))
	if err != nil {
		t.Fatalf("target initial approval error = %v", err)
	}
	if !allowedTarget.Allowed {
		t.Fatalf("target initial approval = %+v, want allowed", allowedTarget)
	}
	late, err := svc.Reserve(t.Context(), reservationCommand("application-late", 1,
		individualSubject("000000011", "New Person")))
	if err != nil {
		t.Fatalf("Reserve late error = %v", err)
	}
	heldTarget, err := svc.CheckApproval(t.Context(), approvalCommand("application-target", 1, targetSubject))
	if err != nil {
		t.Fatalf("target approval after new candidate error = %v", err)
	}
	if heldTarget.Allowed || !heldTarget.Held || heldTarget.NewCandidates != 1 || heldTarget.Open != 1 {
		t.Fatalf("target approval after new candidate = %+v, want held by newly discovered candidate", heldTarget)
	}
	if heldTarget.Candidates[0].CandidateReference != late.Reference {
		t.Fatalf("new approval candidate = %+v, want late reference %q", heldTarget.Candidates[0], late.Reference)
	}
	if fresh := freshCandidate(t, st, "application-target", 1, late.Reference); fresh.Resolution != ResolutionOpen {
		t.Fatalf("newly discovered candidate = %+v, want open", fresh)
	}
	if _, err := svc.Resolve(t.Context(), ResolveCommand{
		Application: "application-target", Revision: 1, CandidateReference: late.Reference,
		Resolution: ResolutionDistinct, Reason: "different person", Actor: checker("A", "principal-checker-a"),
		RequestID: "req-target-clear",
	}); err != nil {
		t.Fatalf("Resolve target candidate error = %v", err)
	}
	allowedAgain, err := svc.CheckApproval(t.Context(), approvalCommand("application-target", 1, targetSubject))
	if err != nil {
		t.Fatalf("target approval after clearing error = %v", err)
	}
	if !allowedAgain.Allowed || allowedAgain.NewCandidates != 0 {
		t.Fatalf("target approval after clearing = %+v, want allowed", allowedAgain)
	}
}
