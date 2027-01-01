package registration

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/mtjikuzu/civiclevy/internal/outbox"
)

func e3hWarningCount(t *testing.T, fx *e3bFixture, caseRef string) int64 {
	t.Helper()
	return scalarInt(t, fx.s.store,
		`SELECT count(*) FROM domain_events_outbox
		 WHERE event_type = $1 AND data->>'request_reference' = $2 AND data->>'recipient' = 'principal-owner'`,
		outbox.EventType(outbox.ActionSuspensionReactivationNotice), caseRef)
}

// e3hQueue reads the officer expiry review queue through its route.
func e3hQueue(t *testing.T, fx *e3bFixture) []SuspensionCase {
	t.Helper()
	rec := fx.s.request(t, e3bFinalToken, http.MethodGet, "/api/v1/suspension-cases/review-queue", "", "")
	assertStatus(t, rec, http.StatusOK)
	var queue []SuspensionCase
	if err := decodeJSONForTest(rec, &queue); err != nil {
		t.Fatalf("decode suspension review queue: %v", err)
	}
	return queue
}

// e3hRefer posts an officer referral through the referral route.
func e3hRefer(t *testing.T, fx *e3bFixture, token, reference string, body map[string]any) *httptest.ResponseRecorder {
	t.Helper()
	return e3bDecide(t, fx, token, reference, "referrals", mustJSON(t, body))
}

func e3hHasOptions(options []string) bool {
	want := map[string]bool{SuspensionReferralReactivation: false, SuspensionReferralClosure: false}
	for _, option := range options {
		if _, ok := want[option]; ok {
			want[option] = true
		}
	}
	return want[SuspensionReferralReactivation] && want[SuspensionReferralClosure]
}

func e3hCaseEndDate(t *testing.T, fx *e3bFixture, reference string) string {
	t.Helper()
	return e3bStoredCase(t, fx, reference).EndDate
}

// Case 1 — 36-month study leave, 30-day lead.
func TestE3hCase1MonitorExactDateNoticeAndOfficerQueue(t *testing.T) {
	t.Parallel()
	fx := newE3bFixture(t, "000001001", "Nora", "Nova")
	clk := useMutableClock(t, fx.s)
	c := e3cApprovedLeave(t, fx, SuspensionReasonStudyLeave, "2027-08-01")

	clk.Set(time.Date(2027, 7, 1, 12, 0, 0, 0, time.UTC))
	result := e3aRunDaily(t, fx.s.svc, "req-e3h-jul-1")
	if result.SuspensionWarningsSent != 0 || result.SuspensionReviewTasksCreated != 0 ||
		result.SuspensionReviewFlagsRaised != 0 {
		t.Fatalf("1 July result = %+v, want no expiry work", result)
	}
	if got := e3hWarningCount(t, fx, c.Reference); got != 0 {
		t.Fatalf("owner notices on 1 July = %d, want 0", got)
	}
	if got := e3cReviewTaskCount(t, fx); got != 0 {
		t.Fatalf("officer tasks on 1 July = %d, want 0", got)
	}
	if queue := e3hQueue(t, fx); len(queue) != 0 {
		t.Fatalf("officer queue on 1 July = %+v, want empty", queue)
	}

	clk.Set(time.Date(2027, 7, 2, 12, 0, 0, 0, time.UTC))
	result = e3aRunDaily(t, fx.s.svc, "req-e3h-jul-2")
	if result.SuspensionWarningsSent != 1 || result.SuspensionReviewTasksCreated != 1 {
		t.Fatalf("2 July result = %+v, want 1 notice and 1 queue task", result)
	}
	if got := e3hWarningCount(t, fx, c.Reference); got != 1 {
		t.Fatalf("owner reactivation notices on 2 July = %d, want 1", got)
	}
	queue := e3hQueue(t, fx)
	if len(queue) != 1 || queue[0].Reference != c.Reference ||
		!e3hHasOptions(queue[0].ReferralOptions) {
		t.Fatalf("officer queue on 2 July = %+v, want case with both referral options", queue)
	}

	// Re-running the monitor for the same window must not duplicate notices or
	// queue entries.
	repeat := e3aRunDaily(t, fx.s.svc, "req-e3h-jul-2-repeat")
	if repeat.SuspensionWarningsSent != 0 || repeat.SuspensionReviewTasksCreated != 0 {
		t.Fatalf("repeat result = %+v, want no duplicates", repeat)
	}
	if got := e3hWarningCount(t, fx, c.Reference); got != 1 {
		t.Fatalf("owner notices after repeat = %d, want 1", got)
	}
	if queue = e3hQueue(t, fx); len(queue) != 1 {
		t.Fatalf("officer queue after repeat = %+v, want 1 case", queue)
	}
	if got := e3bCaseState(t, fx, c.Reference); got != SuspensionCaseStateExecuted {
		t.Fatalf("case state after monitor = %q, want executed and not auto-finalised", got)
	}
}

func TestE3hMonitorExactDateBoundariesAndConvergence(t *testing.T) {
	t.Parallel()
	fx := newE3bFixture(t, "000001002", "Owen", "Orbit")
	clk := useMutableClock(t, fx.s)
	c := e3cApprovedLeave(t, fx, SuspensionReasonStudyLeave, "2027-08-01")

	clk.Set(time.Date(2027, 7, 1, 8, 0, 0, 0, time.UTC)) // 31 days before expiry
	e3aRunDaily(t, fx.s.svc, "req-e3h-boundary-before")
	if got := e3hWarningCount(t, fx, c.Reference); got != 0 {
		t.Fatalf("notices before trigger = %d, want 0", got)
	}
	if queue := e3hQueue(t, fx); len(queue) != 0 {
		t.Fatalf("queue before trigger = %+v, want empty", queue)
	}

	for _, day := range []time.Time{
		time.Date(2027, 7, 2, 8, 0, 0, 0, time.UTC),
		time.Date(2027, 7, 2, 18, 0, 0, 0, time.UTC),
		time.Date(2027, 7, 3, 8, 0, 0, 0, time.UTC),
		time.Date(2027, 7, 20, 8, 0, 0, 0, time.UTC),
	} {
		clk.Set(day)
		e3aRunDaily(t, fx.s.svc, "req-e3h-boundary-"+day.Format("20060102-15"))
		if got := e3hWarningCount(t, fx, c.Reference); got != 1 {
			t.Fatalf("notices on %s = %d, want 1", day.Format("2006-01-02"), got)
		}
		if got := e3cReviewTaskCount(t, fx); got != 1 {
			t.Fatalf("tasks on %s = %d, want 1", day.Format("2006-01-02"), got)
		}
		if queue := e3hQueue(t, fx); len(queue) != 1 {
			t.Fatalf("queue on %s = %+v, want 1 case", day.Format("2006-01-02"), queue)
		}
	}
}

// Case 2 — seasonal ceiling and fresh evidence enforcement.
func TestE3hCase2ExtensionCeilingAndEvidenceLeaveExpiryUnchanged(t *testing.T) {
	t.Parallel()
	fx := newE3bFixture(t, "000001003", "Pia", "Prism")
	originalEnd := fixedInstant.AddDate(0, 3, 0).Format("2006-01-02")
	c := e3cApprovedLeave(t, fx, SuspensionReasonSeasonalHalt, originalEnd)

	monthSeven := fixedInstant.AddDate(0, 7, 0).Format("2006-01-02")
	e3cAssertRouteIssue(t, e3cExtend(t, fx, c.Reference, map[string]any{
		"end_date": monthSeven, "evidence_references": []string{"EVIDENCE-E3H-CEILING"},
		"reason": "seasonal extension",
	}), "/end_date", SuspensionValidationDurationExceeded)
	if got := e3hCaseEndDate(t, fx, c.Reference); got != originalEnd {
		t.Fatalf("expiry after ceiling refusal = %q, want %q", got, originalEnd)
	}
	if got := scalarInt(t, fx.s.store, `SELECT count(*) FROM suspension_extension`); got != 0 {
		t.Fatalf("extension records after ceiling refusal = %d, want 0", got)
	}

	withinCeiling := fixedInstant.AddDate(0, 5, 0).Format("2006-01-02")
	e3cAssertRouteIssue(t, e3cExtend(t, fx, c.Reference, map[string]any{"end_date": withinCeiling}),
		"/evidence_references", SuspensionValidationEvidenceRequired)
	e3cAssertRouteIssue(t, e3cExtend(t, fx, c.Reference, map[string]any{
		"end_date": withinCeiling, "evidence_references": []string{"  ", ""},
	}), "/evidence_references", SuspensionValidationEvidenceRequired)
	if got := e3hCaseEndDate(t, fx, c.Reference); got != originalEnd {
		t.Fatalf("expiry after evidence refusal = %q, want %q", got, originalEnd)
	}
	if got := scalarInt(t, fx.s.store, `SELECT count(*) FROM suspension_extension`); got != 0 {
		t.Fatalf("extension records after evidence refusal = %d, want 0", got)
	}
}

func TestE3hEvidencedExtensionPersistsAndExposesReasonAndEndDate(t *testing.T) {
	t.Parallel()
	fx := newE3bFixture(t, "000001004", "Quin", "Quartz")
	clk := useMutableClock(t, fx.s)
	c := e3cApprovedLeave(t, fx, SuspensionReasonStudyLeave, e3cDay(20))
	clk.Set(fixedInstant)
	e3aRunDaily(t, fx.s.svc, "req-e3h-ext-window")
	if queue := e3hQueue(t, fx); len(queue) != 1 {
		t.Fatalf("queue before extension = %+v, want 1 case", queue)
	}

	newEnd := e3cDay(25)
	rec := e3cExtend(t, fx, c.Reference, map[string]any{
		"revision": c.Revision, "end_date": newEnd,
		"reason": "medical grounds", "evidence_references": []string{"EVIDENCE-E3H-1"},
	})
	assertStatus(t, rec, http.StatusOK)
	extended := decodeSuspensionCaseForTest(t, rec)
	if extended.EndDate != newEnd || extended.ExtensionReason != "medical grounds" ||
		extended.ExtensionEndDate != newEnd || extended.LatestExtension == nil ||
		extended.LatestExtension.Reason != "medical grounds" || extended.LatestExtension.EndDate != newEnd {
		t.Fatalf("extended case = %+v, want reason and end date exposed", extended)
	}
	if len(extended.Extensions) != 1 || extended.Extensions[0].Reason != "medical grounds" ||
		extended.Extensions[0].EndDate != newEnd || extended.Extensions[0].RecordedBy != "principal-checker-fields" {
		t.Fatalf("extensions = %+v, want persisted reason and end date", extended.Extensions)
	}
	stored := e3cCaseReviewFlag(t, fx, c.Reference)
	if stored.EndDate != newEnd || len(stored.Extensions) != 1 ||
		stored.Extensions[0].Reason != "medical grounds" || stored.Extensions[0].EndDate != newEnd {
		t.Fatalf("stored case = %+v, want extension record exposed", stored)
	}
	if got := scalarString(t, fx.s.store,
		`SELECT reason || ':' || to_char(end_date, 'YYYY-MM-DD') FROM suspension_extension WHERE case_ref = $1`, c.Reference); got != "medical grounds:"+newEnd {
		t.Fatalf("stored extension record = %q, want reason and end date", got)
	}
	queue := e3hQueue(t, fx)
	if len(queue) != 1 || len(queue[0].Extensions) != 1 ||
		queue[0].Extensions[0].Reason != "medical grounds" || queue[0].Extensions[0].EndDate != newEnd {
		t.Fatalf("officer queue extension view = %+v", queue)
	}

	// Reusing the same evidence on a later extension is not fresh.
	laterEnd := e3cDay(28)
	e3cAssertRouteIssue(t, e3cExtend(t, fx, c.Reference, map[string]any{
		"end_date": laterEnd, "reason": "more time", "evidence_references": []string{"EVIDENCE-E3H-1"},
	}), "/evidence_references", SuspensionValidationEvidenceRequired)
	if got := e3hCaseEndDate(t, fx, c.Reference); got != newEnd {
		t.Fatalf("expiry after stale evidence refusal = %q, want %q", got, newEnd)
	}
	if got := scalarInt(t, fx.s.store, `SELECT count(*) FROM suspension_extension WHERE case_ref = $1`, c.Reference); got != 1 {
		t.Fatalf("extension records after stale evidence refusal = %d, want 1", got)
	}
}

func TestE3hReferralReactivationRecorded(t *testing.T) {
	t.Parallel()
	e3hAssertReferralRecorded(t, "000001005", SuspensionReferralReactivation)
}

func TestE3hReferralClosureRecorded(t *testing.T) {
	t.Parallel()
	e3hAssertReferralRecorded(t, "000001006", SuspensionReferralClosure)
}

func e3hAssertReferralRecorded(t *testing.T, number, target string) {
	t.Helper()
	fx := newE3bFixture(t, number, "Rami", "Ridge")
	clk := useMutableClock(t, fx.s)
	c := e3cApprovedLeave(t, fx, SuspensionReasonStudyLeave, e3cDay(20))
	clk.Set(fixedInstant)
	e3aRunDaily(t, fx.s.svc, "req-e3h-referral-window-"+target)
	rec := e3hRefer(t, fx, e3bFinalToken, c.Reference, map[string]any{
		"revision": c.Revision, "referral": target, "reason": "officer " + target + " recommendation",
	})
	assertStatus(t, rec, http.StatusOK)
	referred := decodeSuspensionCaseForTest(t, rec)
	if referred.Referral != target || referred.ReferralReason != "officer "+target+" recommendation" ||
		referred.ReferralRecordedBy != "principal-checker-fields" || referred.ReferralRecordedAt == nil {
		t.Fatalf("referral result = %+v, want recorded %s", referred, target)
	}
	if len(referred.Referrals) != 1 || referred.Referrals[0].Target != target {
		t.Fatalf("referral history = %+v, want one %s referral", referred.Referrals, target)
	}
	if got := scalarInt(t, fx.s.store,
		`SELECT count(*) FROM suspension_referral WHERE case_ref = $1 AND target = $2`,
		c.Reference, target); got != 1 {
		t.Fatalf("persisted referrals = %d, want 1", got)
	}
	if got := scalarInt(t, fx.s.store,
		`SELECT count(*) FROM history_record WHERE target = $1 AND action = $2`,
		fx.vat.Reference, ActionTypeSuspensionReferred); got != 1 {
		t.Fatalf("referral audit history rows = %d, want 1", got)
	}
	queue := e3hQueue(t, fx)
	if len(queue) != 1 || queue[0].Referral != target ||
		queue[0].ReferralReason != "officer "+target+" recommendation" ||
		!e3hHasOptions(queue[0].ReferralOptions) {
		t.Fatalf("queue after referral = %+v, want visible %s referral and options", queue, target)
	}
	if got := e3bCaseState(t, fx, c.Reference); got != SuspensionCaseStateExecuted {
		t.Fatalf("case state after referral = %q, want executed without auto-decision", got)
	}
}

func TestE3hReferralValidationAndErrors(t *testing.T) {
	t.Parallel()
	fx := newE3bFixture(t, "000001007", "Sami", "Spark")
	clk := useMutableClock(t, fx.s)
	c := e3cApprovedLeave(t, fx, SuspensionReasonStudyLeave, e3cDay(20))
	clk.Set(fixedInstant)
	e3aRunDaily(t, fx.s.svc, "req-e3h-referral-errors")

	e3cAssertRouteIssue(t, e3hRefer(t, fx, e3bFinalToken, c.Reference, map[string]any{}), "/referral", reasonMissing)
	e3cAssertRouteIssue(t, e3hRefer(t, fx, e3bFinalToken, c.Reference, map[string]any{"target": "deregister"}),
		"/referral", reasonNotAllowed)
	for _, tc := range []struct {
		name, token, reference string
		body                   map[string]any
		status                 int
	}{
		{"stale revision", e3bFinalToken, c.Reference,
			map[string]any{"revision": c.Revision + 3, "target": SuspensionReferralClosure}, http.StatusConflict},
		{"missing case", e3bFinalToken, "suspcase-missing",
			map[string]any{"target": SuspensionReferralClosure}, http.StatusNotFound},
		{"maker", tokenMakerA, c.Reference, map[string]any{"target": SuspensionReferralClosure}, http.StatusForbidden},
	} {
		if rec := e3hRefer(t, fx, tc.token, tc.reference, tc.body); rec.Code != tc.status {
			t.Fatalf("%s referral status = %d (%s), want %d", tc.name, rec.Code, rec.Body.String(), tc.status)
		}
	}
	if got := scalarInt(t, fx.s.store, `SELECT count(*) FROM suspension_referral`); got != 0 {
		t.Fatalf("referral rows after rejected requests = %d, want 0", got)
	}
}

func TestE3hOfficerHTTPRoutes(t *testing.T) {
	t.Parallel()
	fx := newE3bFixture(t, "000001008", "Tara", "Tide")
	clk := useMutableClock(t, fx.s)
	c := e3cApprovedLeave(t, fx, SuspensionReasonStudyLeave, e3cDay(20))
	clk.Set(fixedInstant)
	e3aRunDaily(t, fx.s.svc, "req-e3h-http-window")

	queueRec := fx.s.request(t, tokenCheckerA, http.MethodGet, "/api/v1/suspension-cases/review-queue", "", "")
	assertStatus(t, queueRec, http.StatusOK)
	var queue []SuspensionCase
	if err := decodeJSONForTest(queueRec, &queue); err != nil {
		t.Fatalf("decode queue: %v", err)
	}
	if len(queue) != 1 || queue[0].Reference != c.Reference || !e3hHasOptions(queue[0].ReferralOptions) {
		t.Fatalf("HTTP queue = %+v, want case with both referral options", queue)
	}

	extensionBody := mustJSON(t, map[string]any{
		"revision": c.Revision, "end_date": e3cDay(25), "reason": "http extension",
		"evidence_references": []string{"EVIDENCE-E3H-HTTP"},
	})
	extRec := fx.s.request(t, tokenCheckerA2, http.MethodPost,
		"/api/v1/suspension-cases/"+c.Reference+"/extensions", extensionBody, "")
	assertStatus(t, extRec, http.StatusOK)
	ext := decodeSuspensionCaseForTest(t, extRec)
	if ext.EndDate != e3cDay(25) || ext.ExtensionReason != "http extension" || len(ext.Extensions) != 1 {
		t.Fatalf("HTTP extension = %+v", ext)
	}

	referralBody := mustJSON(t, map[string]any{
		"revision": ext.Revision, "referral": SuspensionReferralClosure, "reason": "http closure",
	})
	refRec := fx.s.request(t, tokenCheckerA2, http.MethodPost,
		"/api/v1/suspension-cases/"+c.Reference+"/referrals", referralBody, "")
	assertStatus(t, refRec, http.StatusOK)
	referred := decodeSuspensionCaseForTest(t, refRec)
	if referred.Referral != SuspensionReferralClosure || referred.ReferralReason != "http closure" {
		t.Fatalf("HTTP referral = %+v", referred)
	}

	badExt := fx.s.request(t, tokenCheckerA2, http.MethodPost,
		"/api/v1/suspension-cases/"+c.Reference+"/extensions",
		mustJSON(t, map[string]any{"revision": referred.Revision, "end_date": e3cDay(28)}), "")
	assertStatus(t, badExt, http.StatusUnprocessableEntity)
	if !strings.Contains(badExt.Body.String(), SuspensionValidationEvidenceRequired) {
		t.Fatalf("HTTP missing evidence body = %s", badExt.Body.String())
	}
	unauthorised := fx.s.request(t, tokenOwner, http.MethodGet, "/api/v1/suspension-cases/review-queue", "", "")
	assertStatus(t, unauthorised, http.StatusForbidden)
}

func TestSuspensionExpiryRequiresIndependentChecker(t *testing.T) {
	t.Parallel()
	for action, fields := range map[string]map[string]any{
		"extensions": {"end_date": e3cDay(25), "evidence_references": []string{"EVIDENCE-E3H-HTTP"}},
		"referrals":  {"referral": SuspensionReferralClosure},
	} {
		t.Run(action, func(t *testing.T) {
			t.Parallel()
			fx := newE3bFixture(t, "000001009", "Tara", "Tide")
			c := e3cApprovedLeave(t, fx, SuspensionReasonStudyLeave, e3cDay(20))
			fields["revision"] = c.Revision
			fields["reason"] = "New evidence received"
			rec := e3bDecide(t, fx, tokenCheckerA, c.Reference, action, mustJSON(t, fields))
			if rec.Code != http.StatusForbidden {
				t.Errorf("initiator %s = %d, want 403", action, rec.Code)
			}
			stored := e3bStoredCase(t, fx, c.Reference)
			requireEqual(t, "revision", stored.Revision, c.Revision)
			requireEqual(t, "end date", stored.EndDate, c.EndDate)
			requireEqual(t, "referral", stored.Referral, "")
		})
	}
}
