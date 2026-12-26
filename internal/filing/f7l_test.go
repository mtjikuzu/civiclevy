package filing_test

import (
	"net/http"
	"slices"
	"testing"

	"github.com/mtjikuzu/civiclevy/internal/auth"
	"github.com/mtjikuzu/civiclevy/internal/filing"
	"github.com/mtjikuzu/civiclevy/internal/store"
)

const (
	f7lReturn  = "captured-vat"
	f7lCapture = "principal-capture"
	f7lReject  = `{"decision":"reject","reason":"Missing declarations"}`
)

func f7lCaptured(t *testing.T, fields string) (http.Handler, *store.Store, string) {
	t.Helper()
	pack := f1iPack(t)
	handler, st := f2mHandlers(t, pack)
	f1iSeedRegistration(t, st, f1sRegistration)
	insertFilingObligation(t, st, f1eObligation{
		ref: "ob-1", registration: f1sRegistration, periodStart: f1sPeriodStart, opensOn: f1sPeriodEnd,
		statutory: f1sStatutoryDue, effective: f1sDueDate, state: "filed", filedReturn: f7lReturn,
	})
	f6iSeedReturn(t, st, f7lReturn, f1sRegistration, "ob-1")
	if _, err := st.Exec(t.Context(), `INSERT INTO return_version
  ("return", version_no, kind, channel, definition_code, definition_version,
   content, content_digest, submitted_by, filed_at, filed_on)
  VALUES ($1,1,'original','counter','vat_monthly',1,jsonb_build_object('fields',$2::jsonb),
   repeat('a',64),$3,$4,$5)`, f7lReturn, fields, f7lCapture, f1iInstant, f1sFiledOn); err != nil {
		t.Fatal(err)
	}
	svc := filing.NewAssessmentService(st, pack, f1iClock())
	for range 2 {
		svc.AfterSubmission(t.Context(), f7lReturn, 1)
	}
	if got := f1pCount(t, st, `SELECT count(*) FROM request`); got != 1 {
		t.Fatalf("reviews after repeated assessment = %d", got)
	}
	items, err := filing.NewRequestService(st, pack, f1iClock()).ListWork(t.Context(), f1eCheckerA(), filing.RequestKindRejectionReview)
	if err != nil || len(items) != 1 || !items[0].MayDecide {
		t.Fatalf("review work = %+v, %v", items, err)
	}
	path := f2mRequestPathPrefix + items[0].Reference
	view := decodeF2fView(t, f2fCall(t, handler, f1eCheckerA(), http.MethodGet, path, ""), http.StatusOK)
	assessment := f7lAssessment(t, handler)
	if view.ProposedBy != f7lCapture || view.Version != 1 || view.VersionRevision != 2 || !slices.Equal(view.Issues, assessment.Issues) ||
		assessment.Outcome != filing.AssessmentOutcomeFailed || f1pCount(t, st, `SELECT count(*) FROM liability_handoff`) != 0 {
		t.Fatalf("review = %+v, assessment = %+v", view, assessment)
	}
	return handler, st, path + "/decision"
}

func f7lAssessment(t *testing.T, h http.Handler) filing.AssessmentView {
	t.Helper()
	return f1pDecodeAssessment(t, f1iRequest(t, h, f1eOwner1(), http.MethodGet, f1pAssessmentPath(f7lReturn, 1), ""))
}

func TestF7lRejectOnlyByIndependentChecker(t *testing.T) {
	t.Parallel()
	h, st, path := f7lCaptured(t, `{}`)
	before := f2mSnapshot(t, st) + f1pSnapshot(t, st)
	for _, tc := range []struct {
		actor           auth.Principal
		body            string
		status          int
		pointer, reason string
	}{
		{auth.Principal{ID: f7lCapture, Roles: []auth.Role{"capture_officer"}}, f7lReject, http.StatusForbidden, "/decider", "separation_of_duties"},
		{auth.Principal{ID: "other", Roles: []auth.Role{"capture_officer"}}, f7lReject, http.StatusForbidden, "/roles", "role_missing"},
		{f1eCheckerA(), `{"decision":"approve"}`, http.StatusUnprocessableEntity, "/decision", "unknown_code"},
		{f1eCheckerA(), `{"decision":"send_back"}`, http.StatusUnprocessableEntity, "/reason", "reason_required"},
	} {
		decodeF2fProblem(t, f2fCall(t, h, tc.actor, http.MethodPost, path, tc.body), tc.status, tc.pointer, tc.reason)
		if f2mSnapshot(t, st)+f1pSnapshot(t, st) != before {
			t.Fatalf("refusal %s changed the review", tc.reason)
		}
	}
	rejected := decodeF2fView(t, f2fCall(t, h, f1eCheckerA(), http.MethodPost, path, f7lReject), http.StatusOK)
	notice := f2mRejectionNoticeEvent(t, st)
	if rejected.State != filing.RequestStateRejected || len(notice.Issues) != 4 || !slices.Equal(notice.Issues, f7lAssessment(t, h).Issues) {
		t.Fatalf("rejection = %+v, notice = %+v", rejected, notice)
	}
	if f1pCount(t, st, `SELECT count(*) FROM obligation WHERE state='open' AND filed_return=''`) != 1 {
		t.Fatal("rejected capture did not reopen the obligation")
	}
}

func TestF7lSendBackAboveToleranceAndReassess(t *testing.T) {
	t.Parallel()
	h, st, path := f7lCaptured(t, `{"box_01_std_sales":25000000,"box_02_output_vat":2500000,
 "box_03_input_vat":900000,"box_04_import_vat":100000,"box_05_net_tax_due":1499899}`)
	view := decodeF2fView(t, f2fCall(t, h, f1eCheckerA(), http.MethodPost, path, `{"decision":"send_back","reason":"Correct the total"}`), http.StatusOK)
	want := filing.AssessmentIssue{Rule: "equals_computed", Pointer: f5gAutoRulePointer, Reason: f5gAutoRuleReason}
	if view.State != filing.RequestStateSentBack || len(view.Issues) != 1 || view.Issues[0] != want {
		t.Fatalf("returned review = %+v", view)
	}
	before := f2mSnapshot(t, st) + f1pSnapshot(t, st)
	invalid := f1lSubmit(t, h, f1eOwner1(), f7lReturn, f2jV2Body, "f7l-invalid")
	f1iAssertProblem(t, invalid, http.StatusUnprocessableEntity, f5gAutoRulePointer, f5gAutoRuleReason)
	if f2mSnapshot(t, st)+f1pSnapshot(t, st) != before {
		t.Fatal("invalid correction changed the sent-back review")
	}
	f1sSaveDraft(t, h, f7lReturn, f1sCleanDraft42500)
	corrected := f1lDecodeVersion(t, f1lSubmit(t, h, f1eOwner1(), f7lReturn, f2jV2Body, "f7l-correct"), http.StatusCreated)
	if corrected.PriorVersion != 1 || corrected.Version != 2 || f1pCount(t, st, `SELECT count(*) FROM request WHERE state='withdrawn'`) != 1 ||
		f1pCount(t, st, `SELECT count(*) FROM assessment WHERE outcome='passed' AND version_no=2`) != 1 ||
		f1pCount(t, st, `SELECT count(*) FROM liability_handoff`) != 1 {
		t.Fatalf("corrected version = %+v", corrected)
	}
}

func f7lStandingReview(t *testing.T) (http.Handler, *store.Store, string, string) {
	t.Helper()
	pack := f1iPack(t)
	h, st, ref := f2mPostedReturn(t, pack)
	if _, err := st.Exec(t.Context(), `WITH changed AS (
    UPDATE tax_return SET latest_version_no=2, revision=revision+1 WHERE reference=$1 RETURNING reference
  )
  INSERT INTO return_version
    ("return", version_no, prior_version, kind, channel, definition_code, definition_version,
     content, content_digest, submitted_by, filed_at, filed_on)
  SELECT reference,2,1,'officer_revision','counter','vat_monthly',1,'{"fields":{}}',
         repeat('a',64),$2,$3,$4 FROM changed`, ref, f7lCapture, f1iInstant, f1sFiledOn); err != nil {
		t.Fatal(err)
	}
	filing.NewAssessmentService(st, pack, f1iClock()).AfterSubmission(t.Context(), ref, 2)
	var request string
	if err := st.QueryRow(t.Context(), `SELECT reference FROM request WHERE kind=$1 AND subject_reference=$2`,
		filing.RequestKindRejectionReview, ref).Scan(&request); err != nil {
		t.Fatal(err)
	}
	return h, st, ref, f2mRequestPathPrefix + request + "/decision"
}

func TestF7lAuthorityCaptureRejectedPreservesStanding(t *testing.T) {
	t.Parallel()
	h, st, ref, path := f7lStandingReview(t)
	decodeF2fView(t, f2fCall(t, h, f1eCheckerA(), http.MethodPost, path, f7lReject), http.StatusOK)
	if f1pCount(t, st, `SELECT count(*) FROM outbox WHERE event_type=$1`, filing.EventType(filing.ActionFilingRejectionNotice)) != 0 ||
		f1pCount(t, st, `SELECT count(*) FROM return_version WHERE state='rejected' AND version_no=2`) != 1 ||
		f1pCount(t, st, `SELECT count(*) FROM obligation WHERE state='filed' AND filed_return=$1`, ref) != 1 ||
		f1pCount(t, st, `SELECT count(*) FROM tax_return WHERE standing_version=1`) != 1 {
		t.Fatal("authority version should end without an owner notice or change to the standing filing")
	}
}

func TestF7lCorrectionReviewsDecreaseAgainstStanding(t *testing.T) {
	t.Parallel()
	h, st, ref, path := f7lStandingReview(t)
	body := `{"decision":"send_back","reason":"Correct the missing boxes"}`
	decodeF2fView(t, f2fCall(t, h, f1eCheckerA(), http.MethodPost, path, body), http.StatusOK)
	f1sSaveDraft(t, h, ref, f2mDecreaseFields)
	version := f1lDecodeVersion(t, f1lSubmit(t, h, f1eOwner1(), ref, f2jV2Body, "f7l-decrease"), http.StatusCreated)
	if version.Version != 3 || version.PriorVersion != 1 || version.State != filing.ReturnStateAwaitingApproval ||
		f1pCount(t, st, `SELECT count(*) FROM request WHERE kind=$1 AND state='proposed'`, filing.RequestKindAmendmentReview) != 1 {
		t.Fatalf("correction bypassed amendment review: %+v", version)
	}
}
