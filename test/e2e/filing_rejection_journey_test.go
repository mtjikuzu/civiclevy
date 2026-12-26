package e2e

import (
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/mtjikuzu/civiclevy/internal/filing"
	"github.com/mtjikuzu/civiclevy/internal/filing/paper"
)

const (
	j28Reject = `{"decision":"reject","reason":"Check the missing boxes"}`
	j28Notice = `SELECT count(*) FROM owner_notice WHERE family = 'filing_rejection_notice'`
)

func TestFilingJ28RejectionAndCorrectionThroughHTTP(t *testing.T) {
	t.Parallel()
	a := startAppWithSteppedDelivery(t, newTestDatabase(t, "filingj28").url)
	fx := registerAndApproveTaxpayer(t, a, registrationSetup{})
	vat := activateVAT(t, a, fx, "", "")
	a.dispatchPass(t)
	clk := newFilingClock(t, a)
	clk.toDay("2027-01-05")
	ref, path := j28Review(t, a, clk, vat.Reference, fx.TIN)
	for _, officer := range []string{filingJ40CaptureA, filingJ40CaptureB} {
		j28Refusal(t, a, ref, path, officer, j28Reject, j14Problem{http.StatusForbidden, "/decider", "separation_of_duties"})
	}
	clk.atLocal("2027-01-21", "09:00:00")
	j28Decide(t, a, path, j28Reject, filing.RequestStateRejected)
	j28Refusal(t, a, ref, path, testTokenCheckerA2, j28Reject, j14Problem{http.StatusConflict, "/request", "invalid_state"})
	j28Rejected(t, a, ref)
	j28FailedAssessment(t, a, ref)
	clk.toDay("2027-02-05")
	ref, path = j28Review(t, a, clk, vat.Reference, fx.TIN)
	j28Decide(t, a, path, `{"decision":"send_back","reason":"Complete both boxes"}`, filing.RequestStateSentBack)
	resp := journeyCall(t, a, "read returned draft", http.MethodGet, filingJ19ReturnPath(ref), testTokenApplicant1, "")
	draft := journeyDecodeResponse[filing.ReturnView](t, "returned draft", resp, http.StatusOK)
	if draft.Reason != "Complete both boxes" || draft.Revision != 1 || len(draft.Fields) != 2 {
		t.Fatalf("returned draft = %+v", draft)
	}
	filingJ30SaveDraft(t, a, ref, "6000.00")
	version := filingJ19SubmitVersion(t, a, ref, "j28-correct", http.StatusCreated)
	if version.Version != 2 || version.PriorVersion != 1 || version.State != filing.ReturnStateSubmitted {
		t.Fatalf("corrected submission = %+v", version)
	}
	filingJ30DispatchUntil(t, a, "corrected version posts", func() bool { return filingJ30VersionState(t, a, ref, 2) == filing.ReturnStatePosted })
	filingJ30AssertAccounting(t, a, ref)
	if filingJ30VersionState(t, a, ref, 1) != filing.ReturnStateReplaced || readJSONCount(t, a.store, j28Notice) != 1 {
		t.Fatal("expected the failed version to be replaced without another rejection notice")
	}
}

func j28Capture(t *testing.T, a *app, reg, tin, day string) paper.DocumentView {
	t.Helper()
	o := filingOpenObligation(t, a, testTokenApplicant1, reg)
	body := journeyBody(t, "counter", map[string]any{
		"tin": tin, "return_type": o.ReturnType, "period_start": o.PeriodStart, "stamp_date": day, "office": "A",
	})
	receipt := a.filingSubmitCall(t, "counter", http.MethodPost, "/api/v1/paper-receipts", filingJ40Intake, body, "capture-"+day)
	doc := journeyDecodeResponse[paper.DocumentView](t, "receipt", receipt, http.StatusCreated)
	assembly := journeyCall(t, a, "assemble", http.MethodPost, "/api/v1/paper-batches", filingJ40DispatchA, "")
	batches := journeyDecodeResponse[paper.BatchAssemblyView](t, "assemble", assembly, http.StatusCreated).Batches
	if len(batches) != 1 {
		t.Fatalf("batches = %+v", batches)
	}
	filingJ40Receive(t, a, "receive", batches[0].Reference)
	filingJ40Allocate(t, a, "allocate")
	path := "/api/v1/paper-documents/" + doc.Reference + "/capture-attempts"
	for i, actor := range []string{filingJ40CaptureA, filingJ40CaptureB} {
		resp := journeyCall(t, a, "incomplete capture", http.MethodPost, path, actor,
			`{"fields":{"box_01_std_sales":"150000.00","box_02_output_vat":"15000.00"}}`)
		saved := journeyDecodeResponse[paper.CaptureAttemptView](t, actor, resp, http.StatusOK)
		if saved.PassNo != i+1 || !saved.Completed || len(saved.Fields) != 2 || (i == 1 && saved.DocumentState != "captured") {
			t.Fatalf("capture pass = %+v", saved)
		}
	}
	return doc
}

func j28Review(t *testing.T, a *app, clk *filingClock, reg, tin string) (string, string) {
	t.Helper()
	day := a.clock.Now().Format(time.DateOnly)
	doc := j28Capture(t, a, reg, tin, day)
	ref := "return-" + doc.Reference
	// F7m owns the conversion between the captured document and the
	// submitted version. Supply only that intermediate fact for this journey.
	_, err := a.filingStore.Exec(t.Context(), `
  WITH tr AS (
    INSERT INTO tax_return (reference, obligation, registration_reference, return_type, latest_version_no)
    SELECT $1, obligation, registration_reference, return_type, 1
    FROM paper_document WHERE reference=$2 AND state='captured' RETURNING reference, return_type
  ), version AS (
    INSERT INTO return_version ("return", version_no, channel, definition_code, definition_version,
                                content, content_digest, submitted_by, filed_at, filed_on)
    SELECT reference, 1, 'counter', return_type, 1,
           '{"fields":{"box_01_std_sales":15000000,"box_02_output_vat":1500000},"nil":false}',
           repeat('a',64), $3, $4, $5 FROM tr RETURNING "return"
  ), history AS (
    INSERT INTO return_version_history ("return",version_no,sequence,to_state,cause,actor,recorded_at)
    SELECT "return",1,1,'submitted','submitted',$3,$4 FROM version
  )
  UPDATE paper_document SET resulting_return=$1, resulting_version=1, revision=revision+1 WHERE reference=$2`,
		ref, doc.Reference, filingJ40PrincipalCaptureA, a.clock.Now(), doc.StampDate)
	if err != nil {
		t.Fatal(err)
	}
	clk.atLocal(day, "10:00:00")
	clk.runDailyWork()
	if state := filingJ30VersionState(t, a, ref, 1); state != filing.ReturnStateAwaitingApproval {
		t.Fatalf("captured version state = %s", state)
	}
	if readJSONCount(t, a.filingStore, `SELECT count(*) FROM liability_handoff WHERE "return"=$1`, ref) != 0 {
		t.Fatal("failed version handed over")
	}
	j28FailedAssessment(t, a, ref)
	resp := journeyCall(t, a, "list reviews", http.MethodGet,
		"/api/v1/filing-work?kind=rejection_review", testTokenCheckerA, "")
	items := journeyDecodeResponse[[]filing.WorkItem](t, "rejection work", resp, http.StatusOK)
	if len(items) != 1 || !items[0].MayDecide || items[0].SubjectReference != ref {
		t.Fatalf("rejection work = %+v", items)
	}
	return ref, "/api/v1/filing-requests/" + items[0].Reference + "/decision"
}

func j28Refusal(t *testing.T, a *app, ref, path, token, body string, want j14Problem) {
	t.Helper()
	snapshot := func() string {
		return filingJ30Snapshot(t, a, ref) + readJSONString(t, a.filingStore, `SELECT jsonb_build_array(
 (SELECT jsonb_agg(r ORDER BY reference) FROM request r),
 (SELECT jsonb_agg(h ORDER BY id) FROM request_history h),
 (SELECT jsonb_agg(v ORDER BY id) FROM request_vote v),
 (SELECT jsonb_agg(i ORDER BY sequence) FROM assessment_issue i WHERE "return"=$1),
 (SELECT to_jsonb(o) FROM obligation o JOIN tax_return tr ON tr.obligation=o.reference WHERE tr.reference=$1))::text`, ref)
	}
	before := snapshot()
	resp := journeyCall(t, a, want.reason, http.MethodPost, path, token, body)
	j9AssertProblemIssue(t, want.reason, resp, want.status, want.pointer, want.reason)
	if snapshot() != before {
		t.Fatalf("%s changed the review", want.reason)
	}
}

func j28Decide(t *testing.T, a *app, path, body, state string) {
	t.Helper()
	view := journeyDecodeResponse[filing.RequestView](t, state, journeyCall(t, a, state, http.MethodPost, path, testTokenCheckerA, body), http.StatusOK)
	if view.State != state || view.Revision != 2 || len(view.History) != 2 {
		t.Fatalf("decision = %+v", view)
	}
}

func j28Rejected(t *testing.T, a *app, ref string) {
	t.Helper()
	restored := readJSONCount(t, a.filingStore, `SELECT count(*) FROM obligation o
  JOIN tax_return tr ON tr.obligation=o.reference
  WHERE tr.reference=$1 AND o.state='overdue' AND o.filed_return='' AND o.first_filed_on='' AND tr.standing_version=0`, ref)
	if filingJ30VersionState(t, a, ref, 1) != filing.ReturnStateRejected || restored != 1 {
		t.Fatal("rejection did not restore the overdue obligation")
	}
	for _, action := range []string{filing.ActionReturnVersionRejected, filing.ActionFilingRejectionNotice} {
		if got := readJSONCount(t, a.filingStore, `SELECT count(*) FROM outbox WHERE event_type=$1`, filing.EventType(action)); got != 1 {
			t.Fatalf("%s events = %d", action, got)
		}
	}
	filingJ30DispatchUntil(t, a, "one rejection notice", func() bool { return readJSONCount(t, a.store, j28Notice) == 1 })
	body := readJSONString(t, a.store, `SELECT body FROM owner_notice WHERE family='filing_rejection_notice'`)
	for _, pointer := range []string{"/fields/box_03_input_vat", filingJ30Pointer} {
		if strings.Count(body, pointer+": required") != 1 {
			t.Fatalf("notice missing %s: %s", pointer, body)
		}
	}
}

func j28FailedAssessment(t *testing.T, a *app, ref string) {
	t.Helper()
	resp := journeyCall(t, a, "read failed assessment", http.MethodGet,
		filingJ19ReturnPath(ref)+"/versions/1/assessment", testTokenApplicant1, "")
	view := journeyDecodeResponse[filing.AssessmentView](t, "replay failed assessment", resp, http.StatusOK)
	const required = "required"
	want := []filing.AssessmentIssue{
		{Rule: required, Pointer: "/fields/box_03_input_vat", Reason: required},
		{Rule: required, Pointer: filingJ30Pointer, Reason: required},
	}
	if view.Outcome != filing.AssessmentOutcomeFailed || view.AssessedTaxDue != "" || !slices.Equal(view.Issues, want) {
		t.Fatalf("failed assessment = %+v", view)
	}
}
