package registration

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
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
	filing := NewLocalSuspensionFilingAdapter()
	s := newTestServerWithPack(t, pack,
		WithOpenCasesPort(open), WithSuspensionFilingPort(filing))
	app := approveBusiness(t, s, number, given, family, "500000.00", []any{})
	today := fixedInstant.Format("2006-01-02")
	active := activateTypes(t, s, app.Taxpayer.TIN, today, "vat")
	seedZeroBalances(t, s, activeReferences(active)...)
	return &e3bFixture{
		s: s, app: app, active: active, vat: active["vat"],
		open: open, filing: filing,
	}
}

// e3cLeaveTerms are the reason-coded proposal fields for a time-bound leave.
func e3cLeaveTerms(reasonCode, endDate string) map[string]any {
	return map[string]any{"reason_code": reasonCode, "end_date": endDate}
}

// e3cApprovedLeave suspends VAT for a reason-coded leave through the routes:
// the maker proposes it with its reason code and end date, the supervisor's
// approval opens the case, the gates pass and an independent checker decides.
func e3cApprovedLeave(t *testing.T, fx *e3bFixture, reasonCode, endDate string) SuspensionCase {
	t.Helper()
	c := e3bOpenCaseFor(t, fx, fx.vat, "approved leave", e3cLeaveTerms(reasonCode, endDate))
	requireEqual(t, "case reason code", c.ReasonCode, reasonCode)
	requireEqual(t, "case end date", c.EndDate, endDate)
	e3bRecordGates(t, fx, c.Reference)
	rec := e3bDecide(t, fx, e3bFinalToken, c.Reference, "approve", "")
	assertStatus(t, rec, http.StatusOK)
	executed := decodeSuspensionCaseForTest(t, rec)
	requireEqual(t, "case state", executed.State, SuspensionCaseStateExecuted)
	return executed
}

// e3cExtend posts an extension through the officer extension route.
func e3cExtend(t *testing.T, fx *e3bFixture, reference string, body map[string]any) *httptest.ResponseRecorder {
	t.Helper()
	return e3bDecide(t, fx, e3bFinalToken, reference, "extensions", mustJSON(t, body))
}

// e3cAssertRouteIssue checks a 422 problem carries the field issue.
func e3cAssertRouteIssue(t *testing.T, rec *httptest.ResponseRecorder, pointer, reason string) {
	t.Helper()
	assertStatus(t, rec, http.StatusUnprocessableEntity)
	problem := decodeProblem(t, rec)
	for _, issue := range problem.Errors {
		if issue.Pointer == pointer && issue.Reason == reason {
			return
		}
	}
	t.Fatalf("problem issues = %+v, want pointer %q reason %q", problem.Errors, pointer, reason)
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
	return e3bStoredCase(t, fx, reference)
}

// TestE3cStudyLeaveCeilingAtProposal submits reason-coded suspensions through
// the status proposal route: one month past the study leave ceiling is refused
// with no request or case written; exactly at the ceiling the request is
// stored and the supervisor's approval copies its terms into the case.
func TestE3cStudyLeaveCeilingAtProposal(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, number, given, family string
		months                      int
		accepted                    bool
	}{
		{"37 months refused", "000000701", "Uma", "Umber", 37, false},
		{"exactly 36 months accepted", "000000702", "Vera", "Vale", 36, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			fx := newE3bFixture(t, tc.number, tc.given, tc.family)
			end := fixedInstant.AddDate(0, tc.months, 0).Format(isoDateLayout)
			terms := e3cLeaveTerms(SuspensionReasonStudyLeave, end)
			terms["evidence_references"] = []string{" ENROL-1 ", "ENROL-1"}
			rec := e3bProposeSuspension(t, fx, fx.vat, "study sabbatical", terms)
			if !tc.accepted {
				e3cAssertRouteIssue(t, rec, "/end_date", SuspensionValidationDurationExceeded)
				requireEqual(t, "status requests", scalarInt(t, fx.s.store,
					`SELECT count(*) FROM type_registration_status_request`), int64(0))
				requireEqual(t, "suspension cases", scalarInt(t, fx.s.store, `SELECT count(*) FROM suspension_case`), int64(0))
				return
			}
			assertStatus(t, rec, http.StatusOK)
			proposal := decodeTypeStatusRequest(t, rec)
			if proposal.ReasonCode != SuspensionReasonStudyLeave || proposal.EndDate != end ||
				len(proposal.EvidenceReferences) != 1 || proposal.EvidenceReferences[0] != "ENROL-1" {
				t.Fatalf("stored proposal = %+v", proposal)
			}
			c := e3bApproveProposal(t, fx, fx.vat, proposal)
			if c.StartDate != fixedInstant.Format(isoDateLayout) || c.EndDate != end ||
				c.ReasonCode != SuspensionReasonStudyLeave || c.Reason != "study sabbatical" ||
				len(c.EvidenceReferences) != 1 || c.EvidenceReferences[0] != "ENROL-1" {
				t.Fatalf("opened case = %+v, want study leave ending %s with its evidence", c, end)
			}
		})
	}
}

// TestE3cUndatedLeaveStartsOnProposalDay proposes a leave with no start
// date: the request pins its start to the proposal day, the end date is
// checked against that day, and the case opened by the supervisor's approval
// keeps it. An approval after the start day has passed opens no case.
func TestE3cUndatedLeaveStartsOnProposalDay(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, number, given, family string
		approveAfterDays            int
		status                      int
	}{
		{"approved on the proposal day", "000000715", "Ines", "Iris", 0, http.StatusOK},
		{"approved after the start day", "000000716", "Jude", "Jasper", 1, http.StatusConflict},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			fx := newE3bFixture(t, tc.number, tc.given, tc.family)
			clk := useMutableClock(t, fx.s)
			terms := e3cLeaveTerms(SuspensionReasonStudyLeave, e3cDay(20))
			terms["event_date"] = nil
			proposal := e3bProposeSuspension(t, fx, fx.vat, "undated leave", terms)
			assertStatus(t, proposal, http.StatusOK)
			statusReq := decodeTypeStatusRequest(t, proposal)
			requireEqual(t, "request start", statusReq.EventDate, fixedInstant.Format(isoDateLayout))
			clk.Set(fixedInstant.AddDate(0, 0, tc.approveAfterDays))
			rec := fx.s.request(t, tokenCheckerA, http.MethodPost,
				typeStatusDecisionPath(fx.app.Taxpayer.TIN, fx.vat.Reference, statusReq.Reference, "approve"),
				actionBody(t, statusReq.TargetRevision, "verified"), "")
			assertStatus(t, rec, tc.status)
			if tc.status != http.StatusOK {
				requireEqual(t, "suspension cases", scalarInt(t, fx.s.store, `SELECT count(*) FROM suspension_case`), int64(0))
				requireEqual(t, "request state", scalarString(t, fx.s.store,
					`SELECT decision_state FROM type_registration_status_request WHERE reference = $1`, statusReq.Reference),
					TypeStatusRequestPending)
				return
			}
			c := e3bStoredCase(t, fx, requireSuspensionCaseReference(t, decodeTypeRegistration(t, rec)))
			requireEqual(t, "case start", c.StartDate, fixedInstant.Format(isoDateLayout))
			requireEqual(t, "case end", c.EndDate, e3cDay(20))
		})
	}
}

func TestE3cCase5And6ExtensionEvidenceAndEndDate(t *testing.T) {
	t.Parallel()
	fx := newE3bFixture(t, "000000703", "Wade", "Willow")
	originalEnd := fixedInstant.AddDate(0, 12, 0).Format(isoDateLayout)
	c := e3cApprovedLeave(t, fx, SuspensionReasonStudyLeave, originalEnd)
	newEnd := fixedInstant.AddDate(0, 24, 0).Format(isoDateLayout)

	noEvidence := e3cExtend(t, fx, c.Reference, map[string]any{"end_date": newEnd})
	e3cAssertRouteIssue(t, noEvidence, "/evidence_references", SuspensionValidationEvidenceRequired)
	for _, issue := range decodeProblem(t, noEvidence).Errors {
		if issue.Reason == SuspensionValidationDurationExceeded {
			t.Fatal("evidence error reason must be distinct from the duration error")
		}
	}
	tooFar := fixedInstant.AddDate(0, 37, 0).Format(isoDateLayout)
	e3cAssertRouteIssue(t, e3cExtend(t, fx, c.Reference, map[string]any{
		"end_date": tooFar, "evidence_references": []string{"EVIDENCE-E3C-1"},
	}), "/end_date", SuspensionValidationDurationExceeded)
	requireEqual(t, "end date after refusals", e3bStoredCase(t, fx, c.Reference).EndDate, originalEnd)

	rec := e3cExtend(t, fx, c.Reference, map[string]any{
		"revision": c.Revision, "end_date": newEnd,
		"evidence_references": []string{" EVIDENCE-E3C-1 ", "EVIDENCE-E3C-1"}, "reason": "medical grounds",
	})
	assertStatus(t, rec, http.StatusOK)
	extended := decodeSuspensionCaseForTest(t, rec)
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
	assertStatus(t, e3cExtend(t, fx, c.Reference, map[string]any{
		"end_date": newEnd, "evidence_references": []string{"EVIDENCE-E3C-2"},
	}), http.StatusOK)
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
	c := e3bOpenCaseFor(t, fx, fx.vat, "planned leave", e3cLeaveTerms(SuspensionReasonStudyLeave, e3cDay(60)))
	assertStatus(t, e3bDecide(t, fx, e3bFinalToken, c.Reference, "withdraw", e3fReasonBody(t, "withdrawn")), http.StatusOK)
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

	suspended := TypeStatusProposalSuspended
	_, err := parseSuspensionTerms(TypeStatusProposalRequest{EndDate: e3bStringPtr("2027-01-01")}, suspended, start, pack)
	e3cAssertIssue(t, err, "/reason_code", reasonMissing)

	_, err = parseSuspensionTerms(TypeStatusProposalRequest{
		ReasonCode: e3bStringPtr("unknown"), EndDate: e3bStringPtr("2027-01-01"),
	}, suspended, start, pack)
	e3cAssertIssue(t, err, "/reason_code", SuspensionValidationReasonUnknown)

	_, err = parseSuspensionTerms(TypeStatusProposalRequest{ReasonCode: e3bStringPtr(SuspensionReasonStudyLeave)},
		suspended, start, pack)
	e3cAssertIssue(t, err, "/end_date", reasonMissing)

	for _, pointer := range []string{"/reason_code", "/end_date", "/evidence_references"} {
		_, err = parseSuspensionTerms(TypeStatusProposalRequest{
			ReasonCode: e3bStringPtr(SuspensionReasonStudyLeave), EndDate: e3bStringPtr("2027-01-01"),
			EvidenceReferences: []string{"REF-1"},
		}, TypeStatusProposalReactivate, start, pack)
		e3cAssertIssue(t, err, pointer, reasonNotAllowed)
	}

	parsed, err := parseSuspensionTerms(TypeStatusProposalRequest{
		ReasonCode: e3bStringPtr(SuspensionReasonSeasonalHalt),
		EndDate:    e3bStringPtr("2027-01-01"), EvidenceReferences: []string{" REF-1 ", "REF-1"},
	}, suspended, start, pack)
	if err != nil || parsed.ReasonCode != SuspensionReasonSeasonalHalt || parsed.EndDate != "2027-01-01" ||
		len(parsed.EvidenceReferences) != 1 || parsed.EvidenceReferences[0] != "REF-1" {
		t.Fatalf("parsed suspension terms = %+v err=%v", parsed, err)
	}
	if plain, err := parseSuspensionTerms(TypeStatusProposalRequest{}, suspended, start, pack); err != nil ||
		plain.ReasonCode != "" || plain.EndDate != "" || plain.EvidenceReferences != nil {
		t.Fatalf("reason-only suspension terms = %+v err=%v", plain, err)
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
	assertStatus(t, e3bProposeSuspension(t, fx, fx.vat, "already suspended", nil), http.StatusConflict)

	e3cAssertExtensionErrors(t, fx, c)
	e3cAssertQueueAndMonitorErrors(ctx, t, fx, c)
	e3cAssertClosedStoreErrors(ctx, t, fx, c)
}

func e3cAssertExtensionErrors(t *testing.T, fx *e3bFixture, c SuspensionCase) {
	t.Helper()
	body := map[string]any{
		"revision": c.Revision + 5, "end_date": e3cDay(90), "evidence_references": []string{"EVIDENCE-E3C-3"},
	}
	assertStatus(t, e3cExtend(t, fx, c.Reference, body), http.StatusConflict)
	delete(body, "revision")
	assertStatus(t, e3cExtend(t, fx, "missing-case", body), http.StatusNotFound)
	assertStatus(t, e3bDecide(t, fx, tokenMakerA, c.Reference, "extensions", mustJSON(t, body)), http.StatusForbidden)
	requireEqual(t, "end date after refusals", e3hCaseEndDate(t, fx, c.Reference), e3cDay(60))
}

func e3cAssertQueueAndMonitorErrors(ctx context.Context, t *testing.T, fx *e3bFixture, c SuspensionCase) {
	t.Helper()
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
	c := e3bOpenCaseFor(t, fx, fx.vat, "withdraw me", e3cLeaveTerms(SuspensionReasonStudyLeave, e3cDay(60)))
	assertStatus(t, e3bDecide(t, fx, e3bFinalToken, c.Reference, "withdraw", e3fReasonBody(t, "withdrawn")), http.StatusOK)
	assertStatus(t, e3cExtend(t, fx, c.Reference, map[string]any{
		"end_date": e3cDay(90), "evidence_references": []string{"EVIDENCE-E3C-5"},
	}), http.StatusConflict)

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
	assertStatus(t, e3cExtend(t, fx2, executed.Reference, map[string]any{
		"end_date": e3cDay(120), "evidence_references": []string{"EVIDENCE-E3C-4"},
	}), http.StatusConflict)
}
