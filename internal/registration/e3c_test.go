package registration

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/auth"
	"github.com/mtjikuzu/civiclevy/internal/clock"
	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/domain"
	"github.com/mtjikuzu/civiclevy/internal/outbox"
	"github.com/mtjikuzu/civiclevy/internal/party"
)

func e3cDay(offset int) string {
	return fixedInstant.AddDate(0, 0, offset).Format("2006-01-02")
}

func e3cAssertIssue(t *testing.T, err error, pointer, reason string) {
	t.Helper()
	var validation *party.ValidationError
	if !errors.As(err, &validation) {
		t.Fatalf("error = %v, want *party.ValidationError", err)
	}
	for _, issue := range validation.Issues {
		if issue.Pointer == pointer && issue.Reason == reason {
			return
		}
	}
	t.Fatalf("validation issues = %+v, want pointer %q reason %q", validation.Issues, pointer, reason)
}

func e3cPackWithLeadDays(t *testing.T, days int) *countrypack.Pack {
	t.Helper()
	pack, err := countrypack.Default(clock.NewFixedClock(fixedInstant))
	if err != nil {
		t.Fatalf("load pack: %v", err)
	}
	copied := *pack
	copied.Scheduling.SuspensionExpiryWarningDays = days
	return &copied
}

func newE3cFixtureWithPack(t *testing.T, pack *countrypack.Pack, number, given, family string) *e3bFixture {
	t.Helper()
	open := NewLocalOpenCasesAdapter()
	balances := NewLocalBalanceAdapter()
	filing := NewLocalSuspensionFilingAdapter()
	s := newTestServerWithPack(t, pack,
		WithOpenCasesPort(open), WithBalancePort(balances), WithSuspensionFilingPort(filing))
	app := approveBusiness(t, s, number, given, family, "500000.00", []any{})
	today := fixedInstant.Format("2006-01-02")
	active := activateTypes(t, s, app.Taxpayer.TIN, today, "vat")
	return &e3bFixture{
		s: s, app: app, active: active, vat: active["vat"],
		open: open, balances: balances, filing: filing,
	}
}

func e3cApprovedLeave(t *testing.T, fx *e3bFixture, reasonCode, endDate string) SuspensionCase {
	t.Helper()
	c, err := fx.s.svc.OpenSuspensionCase(t.Context(), e3bSupervisor, "req-e3c-open-"+fx.vat.Reference,
		fx.app.Taxpayer.TIN, fx.vat.Reference, SuspensionCaseRequest{
			Reason: e3bStringPtr("approved leave"), ReasonCode: e3bStringPtr(reasonCode),
			EndDate: e3bStringPtr(endDate),
		})
	if err != nil {
		t.Fatalf("open suspension case: %v", err)
	}
	if _, err := fx.s.svc.EvaluateSuspensionCaseChecks(t.Context(), e3bFinalChecker, "req-e3c-eval", c.Reference); err != nil {
		t.Fatalf("evaluate suspension checks: %v", err)
	}
	executed, err := fx.s.svc.ApproveSuspensionCase(t.Context(), e3bFinalChecker, "req-e3c-approve",
		c.Reference, SuspensionCaseDecisionRequest{})
	if err != nil {
		t.Fatalf("approve suspension case: %v", err)
	}
	if executed.State != SuspensionCaseStateExecuted {
		t.Fatalf("case state = %q, want executed", executed.State)
	}
	return executed
}

func e3cExpiryWarningCount(t *testing.T, fx *e3bFixture, caseRef string) int64 {
	t.Helper()
	return scalarInt(t, fx.s.store,
		`SELECT count(*) FROM domain_events_outbox
		 WHERE event_type = $1 AND data->>'request_reference' = $2`,
		outbox.EventType(outbox.ActionSuspensionExpiryWarning), caseRef)
}

func e3cReviewTaskCount(t *testing.T, fx *e3bFixture) int64 {
	t.Helper()
	return scalarInt(t, fx.s.store,
		`SELECT count(*) FROM task_notice WHERE destination = $1 AND action = $2`,
		SuspensionDestinationCaseOfficer, SuspensionTaskActionExpiryReview)
}

func e3cCaseReviewFlag(t *testing.T, fx *e3bFixture, reference string) SuspensionCase {
	t.Helper()
	c, err := fx.s.svc.GetSuspensionCase(t.Context(), reference)
	if err != nil {
		t.Fatalf("get suspension case: %v", err)
	}
	return c
}

func TestE3cCase1StudyLeaveBeyondLimitRefused(t *testing.T) {
	t.Parallel()
	fx := newE3bFixture(t, "000000701", "Uma", "Umber")
	end := fixedInstant.AddDate(0, 37, 0).Format("2006-01-02")
	_, err := fx.s.svc.OpenSuspensionCase(t.Context(), e3bSupervisor, "req-e3c-37",
		fx.app.Taxpayer.TIN, fx.vat.Reference, SuspensionCaseRequest{
			Reason:     e3bStringPtr("study sabbatical"),
			ReasonCode: e3bStringPtr(SuspensionReasonStudyLeave), EndDate: e3bStringPtr(end),
		})
	e3cAssertIssue(t, err, "/end_date", SuspensionValidationDurationExceeded)
	if got := scalarInt(t, fx.s.store, `SELECT count(*) FROM suspension_case`); got != 0 {
		t.Fatalf("suspension cases after refused request = %d, want 0", got)
	}
}

func TestE3cCase4StudyLeaveExactlyAtLimitAccepted(t *testing.T) {
	t.Parallel()
	fx := newE3bFixture(t, "000000702", "Vera", "Vale")
	end := fixedInstant.AddDate(0, 36, 0).Format("2006-01-02")
	c, err := fx.s.svc.OpenSuspensionCase(t.Context(), e3bSupervisor, "req-e3c-36",
		fx.app.Taxpayer.TIN, fx.vat.Reference, SuspensionCaseRequest{
			ReasonCode: e3bStringPtr(SuspensionReasonStudyLeave), EndDate: e3bStringPtr(end),
		})
	if err != nil {
		t.Fatalf("open exactly at limit: %v", err)
	}
	if c.StartDate != fixedInstant.Format("2006-01-02") || c.EndDate != end ||
		c.ReasonCode != SuspensionReasonStudyLeave || c.Reason != "Study leave" {
		t.Fatalf("opened case = %+v, want study leave ending %s with label reason", c, end)
	}
}

func TestE3cCase5And6ExtensionEvidenceAndEndDate(t *testing.T) {
	t.Parallel()
	fx := newE3bFixture(t, "000000703", "Wade", "Willow")
	originalEnd := fixedInstant.AddDate(0, 12, 0).Format("2006-01-02")
	c := e3cApprovedLeave(t, fx, SuspensionReasonStudyLeave, originalEnd)
	newEnd := fixedInstant.AddDate(0, 24, 0).Format("2006-01-02")

	_, err := fx.s.svc.ExtendSuspensionCase(t.Context(), e3bFinalChecker, "req-e3c-ext-no-evidence",
		c.Reference, SuspensionExtensionRequest{EndDate: e3bStringPtr(newEnd)})
	e3cAssertIssue(t, err, "/evidence_references", SuspensionValidationEvidenceRequired)
	var evidenceValidation *party.ValidationError
	if !errors.As(err, &evidenceValidation) {
		t.Fatalf("evidence error = %v, want validation error", err)
	}
	if evidenceValidation.Issues[0].Reason == SuspensionValidationDurationExceeded {
		t.Fatal("evidence error reason must be distinct from the duration error")
	}

	tooFar := fixedInstant.AddDate(0, 37, 0).Format("2006-01-02")
	_, err = fx.s.svc.ExtendSuspensionCase(t.Context(), e3bFinalChecker, "req-e3c-ext-too-far",
		c.Reference, SuspensionExtensionRequest{
			EndDate: e3bStringPtr(tooFar), EvidenceReferences: []string{"EVIDENCE-E3C-1"},
		})
	e3cAssertIssue(t, err, "/end_date", SuspensionValidationDurationExceeded)

	extended, err := fx.s.svc.ExtendSuspensionCase(t.Context(), e3bFinalChecker, "req-e3c-ext-ok",
		c.Reference, SuspensionExtensionRequest{
			Revision: e3bIntPtr(c.Revision), EndDate: e3bStringPtr(newEnd),
			EvidenceReferences: []string{" EVIDENCE-E3C-1 ", "EVIDENCE-E3C-1"},
			Reason:             e3bStringPtr("medical grounds"),
		})
	if err != nil {
		t.Fatalf("extend with evidence: %v", err)
	}
	if extended.EndDate != newEnd || extended.Revision != c.Revision+1 {
		t.Fatalf("extended case = %+v, want end %s revision %d", extended, newEnd, c.Revision+1)
	}
	if len(extended.EvidenceReferences) != 1 || extended.EvidenceReferences[0] != "EVIDENCE-E3C-1" {
		t.Fatalf("evidence references = %+v, want one trimmed reference", extended.EvidenceReferences)
	}
	stored := e3cCaseReviewFlag(t, fx, c.Reference)
	if stored.EndDate != newEnd || stored.Reason != "approved leave" {
		t.Fatalf("stored extended case = %+v, want end %s", stored, newEnd)
	}
	if got := scalarInt(t, fx.s.store,
		`SELECT count(*) FROM history_record WHERE target = $1 AND action = $2`,
		fx.vat.Reference, ActionTypeSuspensionExtended); got != 1 {
		t.Fatalf("extension history rows = %d, want 1", got)
	}
}

func TestE3cCase2And8PreExpiryWarningAndReviewTaskIdempotent(t *testing.T) {
	t.Parallel()
	fx := newE3bFixture(t, "000000704", "Xena", "Xenon")
	clk := useMutableClock(t, fx.s)
	c := e3cApprovedLeave(t, fx, SuspensionReasonStudyLeave, e3cDay(60))

	clk.Set(fixedInstant.AddDate(0, 0, 30))
	first := e3aRunDaily(t, fx.s.svc, "req-e3c-warn-day30")
	if first.SuspensionWarningsSent != 1 || first.SuspensionReviewTasksCreated != 1 {
		t.Fatalf("day-30 result = %+v, want 1 warning and 1 review task", first)
	}
	second := e3aRunDaily(t, fx.s.svc, "req-e3c-warn-day30-again")
	if second.SuspensionWarningsSent != 0 || second.SuspensionReviewTasksCreated != 0 {
		t.Fatalf("same-day repeat result = %+v, want no duplicates", second)
	}
	clk.Set(fixedInstant.AddDate(0, 0, 31))
	next := e3aRunDaily(t, fx.s.svc, "req-e3c-warn-day31")
	if next.SuspensionWarningsSent != 0 || next.SuspensionReviewTasksCreated != 0 {
		t.Fatalf("next-day result = %+v, want no duplicates", next)
	}
	if got := e3cExpiryWarningCount(t, fx, c.Reference); got != 1 {
		t.Fatalf("owner warnings = %d, want 1", got)
	}
	if got := e3cReviewTaskCount(t, fx); got != 1 {
		t.Fatalf("case officer review tasks = %d, want 1", got)
	}
	if got := scalarInt(t, fx.s.store,
		`SELECT count(*) FROM suspension_expiry_notice WHERE suspension_reference = $1`, c.Reference); got != 2 {
		t.Fatalf("dedupe rows = %d, want 2", got)
	}
	if stored := e3cCaseReviewFlag(t, fx, c.Reference); stored.ReviewFlagged {
		t.Fatalf("case flagged before expiry: %+v", stored)
	}
}

func TestE3cCase7JustOutsideLeadTimeProducesNothing(t *testing.T) {
	t.Parallel()
	fx := newE3bFixture(t, "000000705", "Yara", "Yew")
	clk := useMutableClock(t, fx.s)
	c := e3cApprovedLeave(t, fx, SuspensionReasonSeasonalHalt, e3cDay(60))
	clk.Set(fixedInstant.AddDate(0, 0, 29)) // 31 days left
	result := e3aRunDaily(t, fx.s.svc, "req-e3c-day31")
	if result.SuspensionWarningsSent != 0 || result.SuspensionReviewTasksCreated != 0 ||
		result.SuspensionReviewFlagsRaised != 0 {
		t.Fatalf("day-31 result = %+v, want no expiry work", result)
	}
	if got := e3cExpiryWarningCount(t, fx, c.Reference); got != 0 {
		t.Fatalf("owner warnings = %d, want 0", got)
	}
	if got := e3cReviewTaskCount(t, fx); got != 0 {
		t.Fatalf("case officer review tasks = %d, want 0", got)
	}
	if stored := e3cCaseReviewFlag(t, fx, c.Reference); stored.ReviewFlagged {
		t.Fatalf("case flagged 31 days out: %+v", stored)
	}
}

func TestE3cCase3ExpiryFlagsSuspendedTypeForReview(t *testing.T) {
	t.Parallel()
	fx := newE3bFixture(t, "000000706", "Zane", "Zephyr")
	clk := useMutableClock(t, fx.s)
	c := e3cApprovedLeave(t, fx, SuspensionReasonStudyLeave, e3cDay(60))
	clk.Set(fixedInstant.AddDate(0, 0, 60))
	result := e3aRunDaily(t, fx.s.svc, "req-e3c-expiry")
	if result.SuspensionReviewFlagsRaised != 1 || result.SuspensionReviewTasksCreated != 1 {
		t.Fatalf("expiry result = %+v, want 1 flag and 1 review task", result)
	}
	if got := e3bRegistrationState(t, fx, fx.vat.Reference); got != TypeRegistrationStateSuspended {
		t.Fatalf("registration state at expiry = %q, want suspended", got)
	}
	stored := e3cCaseReviewFlag(t, fx, c.Reference)
	if !stored.ReviewFlagged || stored.ReviewFlaggedAt == nil || !stored.ReviewFlaggedAt.Equal(fixedInstant.AddDate(0, 0, 60)) {
		t.Fatalf("flagged case = %+v, want flagged at expiry instant", stored)
	}
	queue, err := fx.s.svc.SuspensionReviewQueue(t.Context(), e3bFinalChecker, "req-e3c-review-queue")
	if err != nil {
		t.Fatalf("suspension review queue: %v", err)
	}
	if len(queue) != 1 || queue[0].Reference != c.Reference || !queue[0].ReviewFlagged {
		t.Fatalf("suspension review queue = %+v, want the flagged case", queue)
	}
	if got := e3cExpiryWarningCount(t, fx, c.Reference); got != 0 {
		t.Fatalf("owner warnings at expiry = %d, want 0", got)
	}
}

func TestE3cCase9ExpiredFlagAndTaskAreIdempotent(t *testing.T) {
	t.Parallel()
	fx := newE3bFixture(t, "000000707", "Abel", "Aspen")
	clk := useMutableClock(t, fx.s)
	c := e3cApprovedLeave(t, fx, SuspensionReasonStudyLeave, e3cDay(60))
	clk.Set(fixedInstant.AddDate(0, 0, 60))
	e3aRunDaily(t, fx.s.svc, "req-e3c-expire-first")
	first := e3cCaseReviewFlag(t, fx, c.Reference)
	if !first.ReviewFlagged || first.ReviewFlaggedAt == nil {
		t.Fatalf("first expiry flag = %+v, want flagged", first)
	}
	firstFlagAt := *first.ReviewFlaggedAt
	tasks := e3cReviewTaskCount(t, fx)
	clk.Set(fixedInstant.AddDate(0, 0, 61))
	result := e3aRunDaily(t, fx.s.svc, "req-e3c-expire-second")
	if result.SuspensionReviewFlagsRaised != 0 || result.SuspensionReviewTasksCreated != 0 {
		t.Fatalf("repeat expiry result = %+v, want no duplicates", result)
	}
	again := e3cCaseReviewFlag(t, fx, c.Reference)
	if !again.ReviewFlagged || again.ReviewFlaggedAt == nil || !again.ReviewFlaggedAt.Equal(firstFlagAt) ||
		again.Revision != first.Revision {
		t.Fatalf("flag changed on repeat = %+v, want timestamp %v revision %d", again, firstFlagAt, first.Revision)
	}
	if got := e3cReviewTaskCount(t, fx); got != tasks || got != 1 {
		t.Fatalf("review tasks after repeat = %d, want %d", got, tasks)
	}
	if got := e3bRegistrationState(t, fx, fx.vat.Reference); got != TypeRegistrationStateSuspended {
		t.Fatalf("registration state after repeat = %q, want suspended", got)
	}
}

func TestE3cCase10AcceptedExtensionMovesExpiry(t *testing.T) {
	t.Parallel()
	fx := newE3bFixture(t, "000000708", "Bram", "Birch")
	clk := useMutableClock(t, fx.s)
	originalEnd := e3cDay(60)
	newEnd := e3cDay(240)
	c := e3cApprovedLeave(t, fx, SuspensionReasonStudyLeave, originalEnd)
	if _, err := fx.s.svc.ExtendSuspensionCase(t.Context(), e3bFinalChecker, "req-e3c-extend-before",
		c.Reference, SuspensionExtensionRequest{
			EndDate: e3bStringPtr(newEnd), EvidenceReferences: []string{"EVIDENCE-E3C-2"},
		}); err != nil {
		t.Fatalf("extend before expiry: %v", err)
	}
	clk.Set(fixedInstant.AddDate(0, 0, 60))
	result := e3aRunDaily(t, fx.s.svc, "req-e3c-original-end")
	if result.SuspensionWarningsSent != 0 || result.SuspensionReviewTasksCreated != 0 ||
		result.SuspensionReviewFlagsRaised != 0 {
		t.Fatalf("original-end result = %+v, want no warning, task or flag", result)
	}
	if got := e3cExpiryWarningCount(t, fx, c.Reference); got != 0 {
		t.Fatalf("owner warnings at original end = %d, want 0", got)
	}
	if got := e3cReviewTaskCount(t, fx); got != 0 {
		t.Fatalf("review tasks at original end = %d, want 0", got)
	}
	stored := e3cCaseReviewFlag(t, fx, c.Reference)
	if stored.ReviewFlagged || stored.EndDate != newEnd {
		t.Fatalf("case at original end = %+v, want unflagged with end %s", stored, newEnd)
	}
	if got := e3bRegistrationState(t, fx, fx.vat.Reference); got != TypeRegistrationStateSuspended {
		t.Fatalf("registration state = %q, want suspended", got)
	}
}

func TestE3cCase11ClosedSuspensionProducesNothing(t *testing.T) {
	t.Parallel()
	fx := newE3bFixture(t, "000000709", "Cora", "Cedar")
	clk := useMutableClock(t, fx.s)
	c := e3cApprovedLeave(t, fx, SuspensionReasonStudyLeave, e3cDay(60))
	today := fixedInstant.Format("2006-01-02")
	revision := int(scalarInt(t, fx.s.store,
		`SELECT revision FROM type_registration WHERE reference = $1`, fx.vat.Reference))
	statusReq, err := fx.s.svc.ProposeTypeStatus(t.Context(), e3bMaker, "req-e3c-close-propose",
		fx.app.Taxpayer.TIN, fx.vat.Reference, TypeStatusProposalRequest{
			Revision: &revision, ProposedState: e3bStringPtr(TypeStatusProposalClose),
			Reason:              e3bStringPtr("closed before expiry"),
			SupportingReference: e3bStringPtr("CEASE-E3C-1"), EventDate: e3bStringPtr(today),
			Verification: &DeregistrationVerificationRequest{
				EvidenceItems:      []string{ProofClosureEvidence},
				EvidenceReferences: []string{"CEASE-E3C-1"},
				EventDate:          e3bStringPtr(today),
			},
		})
	if err != nil {
		t.Fatalf("propose closure: %v", err)
	}
	if _, err := fx.s.svc.ApproveTypeStatus(t.Context(), e3bFinalChecker, "req-e3c-close-approve",
		fx.app.Taxpayer.TIN, fx.vat.Reference, statusReq.Reference,
		TypeStatusDecisionRequest{Reason: e3bStringPtr("approve closure")}); err != nil {
		t.Fatalf("approve closure: %v", err)
	}
	if got := e3bRegistrationState(t, fx, fx.vat.Reference); got != TypeRegistrationStateClosed {
		t.Fatalf("registration state after closure = %q, want closed", got)
	}
	clk.Set(fixedInstant.AddDate(0, 0, 60))
	result := e3aRunDaily(t, fx.s.svc, "req-e3c-closed")
	if result.SuspensionWarningsSent != 0 || result.SuspensionReviewTasksCreated != 0 ||
		result.SuspensionReviewFlagsRaised != 0 {
		t.Fatalf("closed result = %+v, want no expiry work", result)
	}
	if got := e3cExpiryWarningCount(t, fx, c.Reference); got != 0 {
		t.Fatalf("owner warnings = %d, want 0", got)
	}
	if got := e3cReviewTaskCount(t, fx); got != 0 {
		t.Fatalf("review tasks = %d, want 0", got)
	}
	if stored := e3cCaseReviewFlag(t, fx, c.Reference); stored.ReviewFlagged {
		t.Fatalf("closed suspension flagged = %+v", stored)
	}
}

func TestE3cCase11WithdrawnCaseProducesNothing(t *testing.T) {
	t.Parallel()
	fx := newE3bFixture(t, "000000710", "Dina", "Dawn")
	clk := useMutableClock(t, fx.s)
	c, err := fx.s.svc.OpenSuspensionCase(t.Context(), e3bSupervisor, "req-e3c-withdraw-open",
		fx.app.Taxpayer.TIN, fx.vat.Reference, SuspensionCaseRequest{
			Reason: e3bStringPtr("planned leave"), ReasonCode: e3bStringPtr(SuspensionReasonStudyLeave),
			EndDate: e3bStringPtr(e3cDay(60)),
		})
	if err != nil {
		t.Fatalf("open case: %v", err)
	}
	if _, err := fx.s.svc.WithdrawSuspensionCase(t.Context(), e3bFinalChecker, "req-e3c-withdraw",
		c.Reference, SuspensionCaseDecisionRequest{Reason: e3bStringPtr("withdrawn")}); err != nil {
		t.Fatalf("withdraw case: %v", err)
	}
	clk.Set(fixedInstant.AddDate(0, 0, 60))
	result := e3aRunDaily(t, fx.s.svc, "req-e3c-withdrawn")
	if result.SuspensionWarningsSent != 0 || result.SuspensionReviewTasksCreated != 0 ||
		result.SuspensionReviewFlagsRaised != 0 {
		t.Fatalf("withdrawn result = %+v, want no expiry work", result)
	}
	if stored := e3cCaseReviewFlag(t, fx, c.Reference); stored.ReviewFlagged || stored.State != SuspensionCaseStateWithdrawn {
		t.Fatalf("withdrawn case = %+v", stored)
	}
}

func TestE3cCase12CustomPackLeadTimeIsHonoured(t *testing.T) {
	t.Parallel()
	pack := e3cPackWithLeadDays(t, 10)
	if pack.Scheduling.SuspensionExpiryWarningDays != 10 {
		t.Fatalf("custom pack lead days = %d, want 10", pack.Scheduling.SuspensionExpiryWarningDays)
	}
	fx := newE3cFixtureWithPack(t, pack, "000000711", "Eran", "Elm")
	clk := useMutableClock(t, fx.s)
	c := e3cApprovedLeave(t, fx, SuspensionReasonStudyLeave, e3cDay(60))
	clk.Set(fixedInstant.AddDate(0, 0, 49)) // 11 days left
	if result := e3aRunDaily(t, fx.s.svc, "req-e3c-custom-day11"); result.SuspensionWarningsSent != 0 || result.SuspensionReviewTasksCreated != 0 {
		t.Fatalf("11 days left result = %+v, want no warning under a 10-day lead", result)
	}
	clk.Set(fixedInstant.AddDate(0, 0, 50)) // 10 days left
	result := e3aRunDaily(t, fx.s.svc, "req-e3c-custom-day10")
	if result.SuspensionWarningsSent != 1 || result.SuspensionReviewTasksCreated != 1 {
		t.Fatalf("10 days left result = %+v, want 1 warning and 1 review task", result)
	}
	if got := e3cExpiryWarningCount(t, fx, c.Reference); got != 1 {
		t.Fatalf("owner warnings = %d, want 1", got)
	}
	if got := e3cReviewTaskCount(t, fx); got != 1 {
		t.Fatalf("review tasks = %d, want 1", got)
	}
}

func TestE3cValidationHelpersAndDayArithmetic(t *testing.T) {
	t.Parallel()
	pack := e3cPackWithLeadDays(t, 30)
	start := "2026-12-15"

	e3cAssertSuspensionEndDateValidation(t, pack, start)
	e3cAssertSuspensionExtensionValidation(t, pack, start)
	e3cAssertSuspensionDayArithmetic(t, start)
	e3cAssertSuspensionWarningLeadDays(t, pack)
}

func e3cAssertSuspensionEndDateValidation(t *testing.T, pack *countrypack.Pack, start string) {
	t.Helper()
	if err := ValidateSuspensionEndDate(pack, SuspensionReasonStudyLeave, start, "2029-12-15"); err != nil {
		t.Fatalf("36-month boundary refused: %v", err)
	}
	e3cAssertIssue(t, ValidateSuspensionEndDate(pack, SuspensionReasonStudyLeave, start, "2029-12-16"),
		"/end_date", SuspensionValidationDurationExceeded)
	e3cAssertIssue(t, ValidateSuspensionEndDate(pack, SuspensionReasonSeasonalHalt, start, "2027-06-16"),
		"/end_date", SuspensionValidationDurationExceeded)
	e3cAssertIssue(t, ValidateSuspensionEndDate(pack, "unknown", start, "2027-01-01"),
		"/reason_code", SuspensionValidationReasonUnknown)
	e3cAssertIssue(t, ValidateSuspensionEndDate(pack, "", start, "2027-01-01"),
		"/reason_code", reasonMissing)
	e3cAssertIssue(t, ValidateSuspensionEndDate(pack, SuspensionReasonStudyLeave, start, ""),
		"/end_date", reasonMissing)
	e3cAssertIssue(t, ValidateSuspensionEndDate(pack, SuspensionReasonStudyLeave, start, "not-a-day"),
		"/end_date", reasonInvalidFormat)
	e3cAssertIssue(t, ValidateSuspensionEndDate(pack, SuspensionReasonStudyLeave, start, start),
		"/end_date", SuspensionValidationEndDateNotAfterStart)
	e3cAssertIssue(t, ValidateSuspensionEndDate(pack, SuspensionReasonStudyLeave, "bad", "2027-01-01"),
		"/start_date", reasonInvalidFormat)
	e3cAssertIssue(t, ValidateSuspensionEndDate(nil, SuspensionReasonStudyLeave, start, "2027-01-01"),
		"/reason_code", SuspensionValidationReasonUnknown)
}

func e3cAssertSuspensionExtensionValidation(t *testing.T, pack *countrypack.Pack, start string) {
	t.Helper()
	current := "2027-06-15"
	newEnd := "2028-06-15"
	const evidence = "EVIDENCE-1"

	e3cAssertIssue(t, ValidateSuspensionExtension(pack, SuspensionReasonStudyLeave, start, current, newEnd, nil),
		"/evidence_references", SuspensionValidationEvidenceRequired)
	e3cAssertIssue(t, ValidateSuspensionExtension(pack, SuspensionReasonStudyLeave, start, current, newEnd,
		[]string{"   "}), "/evidence_references", SuspensionValidationEvidenceRequired)
	if err := ValidateSuspensionExtension(pack, SuspensionReasonStudyLeave, start, current, newEnd,
		[]string{evidence}); err != nil {
		t.Fatalf("extension with evidence refused: %v", err)
	}
	e3cAssertIssue(t, ValidateSuspensionExtension(pack, SuspensionReasonSeasonalHalt, start, "2027-02-15", "2027-05-15", nil),
		"/evidence_references", SuspensionValidationEvidenceRequired)
	if err := ValidateSuspensionExtension(pack, SuspensionReasonSeasonalHalt, start, "2027-02-15", "2027-05-15",
		[]string{evidence}); err != nil {
		t.Fatalf("seasonal extension with evidence refused: %v", err)
	}
	e3cAssertIssue(t, ValidateSuspensionExtension(pack, SuspensionReasonStudyLeave, start, current, current,
		[]string{evidence}), "/end_date", SuspensionValidationExtensionNotLater)
	e3cAssertIssue(t, ValidateSuspensionExtension(pack, SuspensionReasonStudyLeave, start, current, "2030-01-01",
		[]string{evidence}), "/end_date", SuspensionValidationDurationExceeded)
	e3cAssertIssue(t, ValidateSuspensionExtension(pack, SuspensionReasonStudyLeave, start, current, "bad",
		[]string{evidence}), "/end_date", reasonInvalidFormat)
	e3cAssertIssue(t, ValidateSuspensionExtension(pack, "", start, current, newEnd, []string{evidence}),
		"/reason_code", reasonMissing)
	e3cAssertIssue(t, ValidateSuspensionExtension(pack, "", start, current, "", nil),
		"/end_date", reasonMissing)
	e3cAssertIssue(t, ValidateSuspensionExtension(pack, "unknown", start, current, newEnd, []string{evidence}),
		"/reason_code", SuspensionValidationReasonUnknown)
	e3cAssertIssue(t, ValidateSuspensionExtension(pack, SuspensionReasonStudyLeave, "bad", current, newEnd,
		[]string{evidence}), "/start_date", reasonInvalidFormat)
}

func e3cAssertSuspensionDayArithmetic(t *testing.T, start string) {
	t.Helper()
	if got := suspensionToday(time.Date(2026, 12, 16, 2, 0, 0, 0, time.FixedZone("IST", 5*3600+1800))); got != "2026-12-15" {
		t.Fatalf("suspensionToday = %q, want 2026-12-15", got)
	}
	if got, err := addSuspensionDays("2026-12-15", 30); err != nil || got != "2027-01-14" {
		t.Fatalf("addSuspensionDays = %q %v, want 2027-01-14", got, err)
	}
	if got, err := addSuspensionMonths("2026-12-15", 36); err != nil || got != "2029-12-15" {
		t.Fatalf("addSuspensionMonths = %q %v, want 2029-12-15", got, err)
	}
	if _, err := addSuspensionDays("bad", 1); err == nil {
		t.Fatal("addSuspensionDays bad day = nil error")
	}
	if _, err := addSuspensionMonths("bad", 1); err == nil {
		t.Fatal("addSuspensionMonths bad day = nil error")
	}
	if _, err := compareSuspensionDays("bad", start); err == nil {
		t.Fatal("compareSuspensionDays bad left = nil error")
	}
	if _, err := compareSuspensionDays(start, "bad"); err == nil {
		t.Fatal("compareSuspensionDays bad right = nil error")
	}
	if cmp, err := compareSuspensionDays("2026-12-14", start); err != nil || cmp >= 0 {
		t.Fatalf("compare earlier = %d %v", cmp, err)
	}
	if cmp, err := compareSuspensionDays("2026-12-16", start); err != nil || cmp <= 0 {
		t.Fatalf("compare later = %d %v", cmp, err)
	}
	if cmp, err := compareSuspensionDays(start, start); err != nil || cmp != 0 {
		t.Fatalf("compare equal = %d %v", cmp, err)
	}
}

func e3cAssertSuspensionWarningLeadDays(t *testing.T, pack *countrypack.Pack) {
	t.Helper()
	var svc Service
	if svc.suspensionExpiryWarningDays() != 30 {
		t.Fatalf("nil-pack lead days = %d, want 30", svc.suspensionExpiryWarningDays())
	}
	svc.pack = &countrypack.Pack{}
	if svc.suspensionExpiryWarningDays() != 30 {
		t.Fatalf("zero-pack lead days = %d, want 30", svc.suspensionExpiryWarningDays())
	}
	svc.pack = pack
	if svc.suspensionExpiryWarningDays() != 30 {
		t.Fatalf("configured lead days = %d, want 30", svc.suspensionExpiryWarningDays())
	}
}

func TestE3cParseRequestValidationEdges(t *testing.T) {
	t.Parallel()
	pack := e3cPackWithLeadDays(t, 30)
	start := "2026-12-15"

	_, err := parseSuspensionCaseRequest(SuspensionCaseRequest{
		Reason: e3bStringPtr("legacy"), EndDate: e3bStringPtr("2027-01-01"),
	}, start, pack)
	e3cAssertIssue(t, err, "/reason_code", reasonMissing)

	_, err = parseSuspensionCaseRequest(SuspensionCaseRequest{
		ReasonCode: e3bStringPtr("unknown"), EndDate: e3bStringPtr("2027-01-01"),
	}, start, pack)
	e3cAssertIssue(t, err, "/reason_code", SuspensionValidationReasonUnknown)

	longReason := strings.Repeat("x", 501)
	_, err = parseSuspensionCaseRequest(SuspensionCaseRequest{
		Reason: e3bStringPtr(longReason), ReasonCode: e3bStringPtr(SuspensionReasonStudyLeave),
		EndDate: e3bStringPtr("2027-01-01"),
	}, start, pack)
	e3cAssertIssue(t, err, "/reason", "too_long")

	parsed, err := parseSuspensionCaseRequest(SuspensionCaseRequest{
		Reason: e3bStringPtr("custom reason"), ReasonCode: e3bStringPtr(SuspensionReasonSeasonalHalt),
		EndDate: e3bStringPtr("2027-01-01"), EvidenceReferences: []string{" REF-1 ", "REF-1"},
	}, start, pack)
	if err != nil || parsed.Reason != "custom reason" || parsed.ReasonCode != SuspensionReasonSeasonalHalt ||
		len(parsed.EvidenceReferences) != 1 || parsed.EvidenceReferences[0] != "REF-1" {
		t.Fatalf("parsed case request = %+v err=%v", parsed, err)
	}

	caseRef := SuspensionCase{ReasonCode: "", EndDate: "2027-01-01"}
	_, _, _, err = parseSuspensionExtensionRequest(SuspensionExtensionRequest{
		EndDate: e3bStringPtr("2027-02-01"), EvidenceReferences: []string{"REF-1"},
	}, caseRef, pack)
	e3cAssertIssue(t, err, "/reason_code", reasonMissing)

	executedAt := fixedInstant
	withExecuted := SuspensionCase{
		ReasonCode: SuspensionReasonStudyLeave, EndDate: "2027-12-15", ExecutedAt: &executedAt,
	}
	endDate, evidence, reason, err := parseSuspensionExtensionRequest(SuspensionExtensionRequest{
		EndDate: e3bStringPtr("2028-12-15"), EvidenceReferences: []string{"REF-2"},
		Reason: e3bStringPtr("extension"),
	}, withExecuted, pack)
	if err != nil || endDate != "2028-12-15" || len(evidence) != 1 || evidence[0] != "REF-2" || reason != "extension" {
		t.Fatalf("parsed extension = %q %+v %q %v", endDate, evidence, reason, err)
	}

	tooLong := strings.Repeat("y", 501)
	_, _, _, err = parseSuspensionExtensionRequest(SuspensionExtensionRequest{
		EndDate: e3bStringPtr("2028-12-15"), EvidenceReferences: []string{"REF-2"},
		Reason: e3bStringPtr(tooLong),
	}, withExecuted, pack)
	e3cAssertIssue(t, err, "/reason", "too_long")
}

func TestE3cStoreHelpersAndExpiryFailurePaths(t *testing.T) {
	t.Parallel()
	fx := newE3bFixture(t, "000000712", "Faye", "Fir")
	ctx := t.Context()
	c := e3cApprovedLeave(t, fx, SuspensionReasonStudyLeave, e3cDay(60))

	e3cAssertExtensionErrors(ctx, t, fx, c)
	e3cAssertQueueAndMonitorErrors(ctx, t, fx, c)
	e3cAssertClosedStoreErrors(ctx, t, fx, c)
}

func e3cAssertExtensionErrors(ctx context.Context, t *testing.T, fx *e3bFixture, c SuspensionCase) {
	t.Helper()
	if _, err := fx.s.svc.ExtendSuspensionCase(ctx, e3bFinalChecker, "req-e3c-stale",
		c.Reference, SuspensionExtensionRequest{
			Revision: e3bIntPtr(c.Revision + 5), EndDate: e3bStringPtr(e3cDay(90)),
			EvidenceReferences: []string{"EVIDENCE-E3C-3"},
		}); !errors.Is(err, ErrStaleRevision) {
		t.Fatalf("stale extension error = %v, want ErrStaleRevision", err)
	}
	if _, err := fx.s.svc.ExtendSuspensionCase(ctx, e3bFinalChecker, "req-e3c-missing",
		"missing-case", SuspensionExtensionRequest{EndDate: e3bStringPtr(e3cDay(90))}); err == nil {
		t.Fatal("extension of missing case = nil error")
	}
	var notFound *SuspensionCaseNotFoundError
	_, err := fx.s.svc.ExtendSuspensionCase(ctx, e3bFinalChecker, "req-e3c-missing-2",
		"missing-case", SuspensionExtensionRequest{EndDate: e3bStringPtr(e3cDay(90))})
	if !errors.As(err, &notFound) {
		t.Fatalf("missing case error = %v, want SuspensionCaseNotFoundError", err)
	}
}

func e3cAssertQueueAndMonitorErrors(ctx context.Context, t *testing.T, fx *e3bFixture, c SuspensionCase) {
	t.Helper()
	withdrawn, err := fx.s.svc.OpenSuspensionCase(ctx, e3bSupervisor, "req-e3c-open-withdrawn",
		fx.app.Taxpayer.TIN, fx.vat.Reference, SuspensionCaseRequest{
			Reason: e3bStringPtr("already suspended"),
		})
	if err == nil {
		t.Fatalf("opening a second case while suspended = %+v, want refusal", withdrawn)
	}

	emptyQueue, err := fx.s.svc.SuspensionReviewQueue(ctx, e3bFinalChecker, "req-e3c-empty-queue")
	if err != nil || len(emptyQueue) != 0 {
		t.Fatalf("empty suspension review queue = %+v %v", emptyQueue, err)
	}
	if _, err := fx.s.svc.SuspensionReviewQueue(ctx, e3bMaker, "req-e3c-queue-forbidden"); !errors.Is(err, domain.ErrForbidden) {
		t.Fatalf("non-checker queue error = %v, want forbidden", err)
	}
	badOffice := auth.Principal{ID: domain.PrincipalID("principal-bad"), Roles: []auth.Role{auth.RoleChecker},
		Office: auth.Office("Z"), Offices: []auth.Office{"Z"}}
	if _, err := fx.s.svc.SuspensionReviewQueue(ctx, badOffice, "req-e3c-queue-bad-office"); !errors.Is(err, domain.ErrForbidden) {
		t.Fatalf("bad-office queue error = %v, want forbidden", err)
	}

	var badDayErr, badEndErr error
	err = fx.s.store.WithTx(ctx, func(ctx context.Context, tx pgx.Tx) error {
		badDayErr = fx.s.svc.monitorSuspensionExpiryTx(ctx, tx, ScheduledServicePrincipal(),
			"req-e3c-bad-day", "bad-day", fixedInstant, &DueWorkResult{})
		badEndErr = fx.s.svc.monitorSuspensionExpiryCaseTx(ctx, tx,
			suspensionMonitorInput{actor: ScheduledServicePrincipal(), requestID: "req-e3c-bad-end", day: "2026-12-15", now: fixedInstant, result: &DueWorkResult{}},
			&SuspensionCase{Reference: c.Reference, Registration: c.Registration, EndDate: "bad"})
		return fx.s.svc.monitorSuspensionExpiryCaseTx(ctx, tx,
			suspensionMonitorInput{actor: ScheduledServicePrincipal(), requestID: "req-e3c-missing-target", day: "2026-12-15", now: fixedInstant, result: &DueWorkResult{}},
			&SuspensionCase{Reference: c.Reference, Registration: "missing", TaxType: "vat", EndDate: "2026-12-20"})
	})
	if err != nil || badDayErr == nil || badEndErr == nil {
		t.Fatalf("monitor errors: tx=%v day=%v end=%v", err, badDayErr, badEndErr)
	}

	if _, err := updateSuspensionCaseEndDate(ctx, fx.s.store, c.Reference, c.Revision, "bad", nil, fixedInstant); err == nil {
		t.Fatal("update end date with bad day = nil error")
	}
	if _, err := loadDueSuspensionExpiryCases(ctx, fx.s.store, "bad-day"); err == nil {
		t.Fatal("load due cases with bad day = nil error")
	}
	emptySvc := &Service{}
	if _, err := emptySvc.ExtendSuspensionCase(ctx, e3bFinalChecker, "req", "ref", SuspensionExtensionRequest{}); err == nil {
		t.Fatal("extension on nil store = nil error")
	}
	if _, err := emptySvc.SuspensionReviewQueue(ctx, e3bFinalChecker, "req"); err == nil {
		t.Fatal("queue on nil store = nil error")
	}
}

func e3cAssertClosedStoreErrors(ctx context.Context, t *testing.T, fx *e3bFixture, c SuspensionCase) {
	t.Helper()
	fx.s.store.Close()
	if _, err := fx.s.svc.ExtendSuspensionCase(ctx, e3bFinalChecker, "req-e3c-closed-store",
		c.Reference, SuspensionExtensionRequest{EndDate: e3bStringPtr(e3cDay(90))}); err == nil {
		t.Fatal("extension on closed store = nil error")
	}
	if _, err := updateSuspensionCaseEndDate(ctx, fx.s.store, c.Reference, c.Revision, e3cDay(90), nil, fixedInstant); err == nil {
		t.Fatal("update end date on closed store = nil error")
	}
	if _, err := flagSuspensionCaseForReview(ctx, fx.s.store, c.Reference, fixedInstant); err == nil {
		t.Fatal("flag on closed store = nil error")
	}
	if _, err := recordSuspensionExpiryNotice(ctx, fx.s.store, c.Reference,
		SuspensionExpiryNoticeOwnerWarning, e3cDay(60), fixedInstant); err == nil {
		t.Fatal("notice on closed store = nil error")
	}
	if _, err := loadDueSuspensionExpiryCases(ctx, fx.s.store, e3cDay(90)); err == nil {
		t.Fatal("load due cases on closed store = nil error")
	}
	if _, err := loadFlaggedSuspensionCasesForOffice(ctx, fx.s.store, "A"); err == nil {
		t.Fatal("load flagged cases on closed store = nil error")
	}
	if _, err := fx.s.svc.SuspensionReviewQueue(ctx, e3bFinalChecker, "req-e3c-queue-closed"); err == nil {
		t.Fatal("queue on closed store = nil error")
	}
}

func TestE3cExtensionAfterClose(t *testing.T) {
	t.Parallel()
	fx := newE3bFixture(t, "000000713", "Gale", "Grove")
	ctx := t.Context()
	c, err := fx.s.svc.OpenSuspensionCase(ctx, e3bSupervisor, "req-e3c-open-wd",
		fx.app.Taxpayer.TIN, fx.vat.Reference, SuspensionCaseRequest{
			Reason: e3bStringPtr("withdraw me"), ReasonCode: e3bStringPtr(SuspensionReasonStudyLeave),
			EndDate: e3bStringPtr(e3cDay(60)),
		})
	if err != nil {
		t.Fatalf("open case: %v", err)
	}
	if _, err := fx.s.svc.WithdrawSuspensionCase(ctx, e3bFinalChecker, "req-e3c-wd",
		c.Reference, SuspensionCaseDecisionRequest{Reason: e3bStringPtr("withdrawn")}); err != nil {
		t.Fatalf("withdraw case: %v", err)
	}
	var closed *SuspensionCaseClosedError
	_, err = fx.s.svc.ExtendSuspensionCase(ctx, e3bFinalChecker, "req-e3c-ext-wd",
		c.Reference, SuspensionExtensionRequest{EndDate: e3bStringPtr(e3cDay(90))})
	if !errors.As(err, &closed) {
		t.Fatalf("extension after withdrawal = %v, want SuspensionCaseClosedError", err)
	}

	fx2 := newE3bFixture(t, "000000714", "Hana", "Hazel")
	executed := e3cApprovedLeave(t, fx2, SuspensionReasonStudyLeave, e3cDay(60))
	today := fixedInstant.Format("2006-01-02")
	revision := int(scalarInt(t, fx2.s.store,
		`SELECT revision FROM type_registration WHERE reference = $1`, fx2.vat.Reference))
	proposal, err := fx2.s.svc.ProposeTypeStatus(ctx, e3bMaker, "req-e3c-close2-propose",
		fx2.app.Taxpayer.TIN, fx2.vat.Reference, TypeStatusProposalRequest{
			Revision: &revision, ProposedState: e3bStringPtr(TypeStatusProposalClose),
			Reason:              e3bStringPtr("closed"),
			SupportingReference: e3bStringPtr("CEASE-E3C-2"), EventDate: e3bStringPtr(today),
			Verification: &DeregistrationVerificationRequest{
				EvidenceItems:      []string{ProofClosureEvidence},
				EvidenceReferences: []string{"CEASE-E3C-2"},
				EventDate:          e3bStringPtr(today),
			},
		})
	if err != nil {
		t.Fatalf("propose closure: %v", err)
	}
	if _, err := fx2.s.svc.ApproveTypeStatus(ctx, e3bFinalChecker, "req-e3c-close2-approve",
		fx2.app.Taxpayer.TIN, fx2.vat.Reference, proposal.Reference,
		TypeStatusDecisionRequest{Reason: e3bStringPtr("approve closure")}); err != nil {
		t.Fatalf("approve closure: %v", err)
	}
	_, err = fx2.s.svc.ExtendSuspensionCase(ctx, e3bFinalChecker, "req-e3c-ext-closed",
		executed.Reference, SuspensionExtensionRequest{
			EndDate: e3bStringPtr(e3cDay(120)), EvidenceReferences: []string{"EVIDENCE-E3C-4"},
		})
	if !errors.Is(err, ErrStateConflict) {
		t.Fatalf("extension after registration closure = %v, want ErrStateConflict", err)
	}
}
