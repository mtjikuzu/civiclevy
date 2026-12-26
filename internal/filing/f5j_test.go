package filing_test

import (
	"net/http"
	"testing"
	"time"

	"github.com/mtjikuzu/civiclevy/internal/filing"
	"github.com/mtjikuzu/civiclevy/internal/store"
)

const f5jReason = "Counter return received under the wrong TIN"

func f5jCaptureRightReturn(t *testing.T, f f5fFixture) string {
	t.Helper()
	opened := f1iDecodeReturn(t, f1iRequest(t, f.returns, f1eOwner2(), http.MethodPost,
		"/api/v1/obligations/ob-right/returns", ""), http.StatusCreated)
	f1iDecodeReturn(t, f1iRequest(t, f.returns, f1eOwner2(), http.MethodPut,
		f1iDraftPath(opened.Reference),
		`{"revision":1,"fields":`+f2jFields38000+`}`), http.StatusOK)
	f1lDecodeVersion(t, f1lSubmit(t, f.returns, f1eOwner2(), opened.Reference,
		`{}`, "f5j-right"), http.StatusCreated)
	handoffRef, payload, raw := f2jOutboxHandoff(t, f.filing)
	if payload.ReturnReference != opened.Reference ||
		payload.Cause != filing.HandoffCauseFirstPosting {
		t.Fatalf("right taxpayer handoff = %+v, want first posting for %s",
			payload, opened.Reference)
	}
	reply, err := f.receiver.Apply(t.Context(), filing.Source, raw)
	if err != nil || reply.Outcome != "acknowledged" ||
		reply.HandoffReference != handoffRef {
		t.Fatalf("right taxpayer delivery = %+v, %v", reply, err)
	}
	f2jAcknowledge(t, f.inbox, "f5j-right-ack", reply)
	return opened.Reference
}

func f5jSeedRightTaxpayer(t *testing.T, st *store.Store) {
	t.Helper()
	insertFilingView(t, st, "typereg-right", "000000002", "principal-owner2", "A", "vat")
	insertFilingObligation(t, st, f1eObligation{
		ref: "ob-right", registration: "typereg-right",
		periodStart: f1sPeriodStart, opensOn: "2026-12-01",
		statutory: f1sStatutoryDue, effective: f1sDueDate, state: "open",
	})
}

func f5jReturnLink(t *testing.T, st *store.Store, ref string) (string, string) {
	t.Helper()
	var flag, linked string
	if err := st.QueryRow(t.Context(),
		`SELECT review_flag, linked_return FROM tax_return WHERE reference = $1`,
		ref).Scan(&flag, &linked); err != nil {
		t.Fatalf("read return %s link: %v", ref, err)
	}
	return flag, linked
}

func f5jProposeWrongTaxpayer(t *testing.T, f f5fFixture,
	wrongRef string,
) filing.RequestView {
	t.Helper()
	proposed := decodeF2fView(t, f2fCall(t, f.requests, f2gMakerA(),
		http.MethodPost, f5eCancellationPath(wrongRef),
		`{"reason":"`+f5jReason+`","category":"wrong_taxpayer"}`), http.StatusCreated)
	if proposed.Kind != filing.RequestKindCancellation ||
		proposed.ReasonCategory != filing.CancellationReasonCategoryWrongTaxpayer ||
		proposed.State != filing.RequestStateProposed ||
		proposed.Reason != f5jReason {
		t.Fatalf("proposed wrong-taxpayer cancellation = %+v", proposed)
	}
	read := decodeF2fView(t, f2fCall(t, f.requests, f1eCheckerA(),
		http.MethodGet, "/api/v1/filing-requests/"+proposed.Reference, ""),
		http.StatusOK)
	if read.ReasonCategory != filing.CancellationReasonCategoryWrongTaxpayer {
		t.Fatalf("read cancellation reason category = %q, want wrong_taxpayer",
			read.ReasonCategory)
	}
	if flag, _ := f5jReturnLink(t, f.filing, wrongRef); flag != "" {
		t.Fatalf("wrong return flag before approval = %q, want empty", flag)
	}
	if got := f2jCount(t, f.filing,
		`SELECT count(*) FROM tax_return WHERE registration_reference = 'typereg-right'`); got != 0 {
		t.Fatalf("right taxpayer returns before approval = %d, want 0", got)
	}
	return proposed
}

func f5jApproveWrongTaxpayer(t *testing.T, f f5fFixture, requestRef string) {
	t.Helper()
	approved := decodeF2fView(t, f2fCall(t, f.requests, f1eCheckerA(),
		http.MethodPost, "/api/v1/filing-requests/"+requestRef+"/decision",
		`{"decision":"approve","revision":1}`), http.StatusOK)
	if approved.State != filing.RequestStateApproved ||
		approved.ReasonCategory != filing.CancellationReasonCategoryWrongTaxpayer {
		t.Fatalf("approved wrong-taxpayer cancellation = %+v", approved)
	}
}

func f5jAssertWrongReturnCancelled(t *testing.T, f f5fFixture, wrongRef string) {
	t.Helper()
	if got := f5fStandingPointer(t, f.filing, wrongRef); got != 0 {
		t.Fatalf("wrong return standing pointer = %d, want 0", got)
	}
	var wrongState, filedReturn, firstFiledOn string
	if err := f.filing.QueryRow(t.Context(),
		`SELECT state, filed_return, first_filed_on FROM obligation WHERE reference = 'ob-1'`).
		Scan(&wrongState, &filedReturn, &firstFiledOn); err != nil {
		t.Fatalf("read wrong obligation: %v", err)
	}
	if wrongState != "open" || filedReturn != "" || firstFiledOn != "" {
		t.Fatalf("wrong obligation after cancellation = %s/%q/%q, want open//",
			wrongState, filedReturn, firstFiledOn)
	}
}

func f5jAssertFlaggedWorkItem(t *testing.T, f f5fFixture,
	wrongRef string,
) int {
	t.Helper()
	flag, linked := f5jReturnLink(t, f.filing, wrongRef)
	if flag != filing.ReviewFlagRecapturePending || linked != "" {
		t.Fatalf("wrong return flag/link = %q/%q, want recapture_pending/empty", flag, linked)
	}
	var flaggedAt time.Time
	var revision int
	if err := f.filing.QueryRow(t.Context(),
		`SELECT review_flagged_at, revision FROM tax_return WHERE reference = $1`,
		wrongRef).Scan(&flaggedAt, &revision); err != nil {
		t.Fatalf("read wrong return flag metadata: %v", err)
	}
	if !flaggedAt.UTC().Equal(f1iInstant) {
		t.Fatalf("wrong return flagged at = %v, want %v", flaggedAt.UTC(), f1iInstant)
	}
	items := f5bList(t, f.requests, f1eCheckerA(), filing.WorkKindReviewFlag)
	wantItem := filing.WorkItem{
		Reference: wrongRef, Kind: filing.WorkKindReviewFlag,
		SubjectKind: filing.ReviewClearanceSubjectReturn, SubjectReference: wrongRef,
		SubjectRevision: revision, AgeDays: 0, Office: "A",
		MayDecide: true, Reason: filing.ReviewFlagRecapturePending,
	}
	if len(items) != 1 || items[0] != wantItem {
		t.Fatalf("work list after wrong-taxpayer cancellation = %+v, want [%+v]",
			items, wantItem)
	}
	if got := f2jCount(t, f.filing,
		`SELECT count(*) FROM tax_return WHERE registration_reference = 'typereg-right'`); got != 0 {
		t.Fatalf("system copied a return across taxpayers: right returns = %d", got)
	}
	return revision
}

func f5jContentNet(t *testing.T, st *store.Store, ref string) string {
	t.Helper()
	var net string
	if err := st.QueryRow(t.Context(),
		`SELECT content->'fields'->>'box_05_net_tax_due' FROM return_version
		 WHERE "return" = $1 AND version_no = 1`, ref).Scan(&net); err != nil {
		t.Fatalf("read content for %s: %v", ref, err)
	}
	return net
}

func f5jAssertCapturedUnderRightTaxpayer(t *testing.T, f f5fFixture,
	wrongRef, rightRef string,
) {
	t.Helper()
	if got := f2jCount(t, f.filing,
		`SELECT count(*) FROM return_version WHERE "return" = $1 AND version_no = 1`,
		rightRef); got != 1 {
		t.Fatalf("right taxpayer version rows = %d, want 1", got)
	}
	rightNet := f5jContentNet(t, f.filing, rightRef)
	wrongNet := f5jContentNet(t, f.filing, wrongRef)
	if rightNet != "3800000" || wrongNet != "4250000" {
		t.Fatalf("content across taxpayers = right %q wrong %q", rightNet, wrongNet)
	}
}

func f5jClearRecaptureFlag(t *testing.T, f f5fFixture,
	wrongRef, rightRef string,
) filing.ReviewClearanceView {
	t.Helper()
	clearance := filing.NewReviewClearanceHandler(f.filing, f1iPack(t), f1iClock())
	const clearanceReason = "Captured under the right TIN"
	cleared := f5bDecodeClearance(t, f2fCall(t, clearance, f1eCheckerA(),
		http.MethodPost, f5bReturnPath(wrongRef),
		`{"reason":"`+clearanceReason+`","linked_return":"`+rightRef+`"}`))
	wantClear := filing.ReviewClearanceView{
		SubjectKind: filing.ReviewClearanceSubjectReturn, SubjectReference: wrongRef,
		Flag: filing.ReviewFlagRecapturePending, Reason: clearanceReason,
		LinkedReturn: rightRef, Actor: "principal-checker-a", RecordedAt: f1iInstant,
	}
	if cleared != wantClear {
		t.Fatalf("clearance = %+v, want %+v", cleared, wantClear)
	}
	return cleared
}

func f5jAssertMutualLinksAndHistory(t *testing.T, f f5fFixture,
	wrongRef, rightRef string, cleared filing.ReviewClearanceView,
) {
	t.Helper()
	if flag, linked := f5jReturnLink(t, f.filing, wrongRef); flag != "" || linked != rightRef {
		t.Fatalf("wrong return after clearance = flag %q link %q, want empty/%s",
			flag, linked, rightRef)
	}
	if flag, linked := f5jReturnLink(t, f.filing, rightRef); flag != "" || linked != wrongRef {
		t.Fatalf("right return after clearance = flag %q link %q, want empty/%s",
			flag, linked, wrongRef)
	}
	if got := f5bList(t, f.requests, f1eCheckerA(), filing.WorkKindReviewFlag); len(got) != 0 {
		t.Fatalf("work list after recapture clearance = %+v, want empty", got)
	}
	wantRows := []filing.ReviewClearanceView{cleared, {
		SubjectKind: filing.ReviewClearanceSubjectReturn, SubjectReference: rightRef,
		Flag: filing.ReviewFlagRecapturePending, Reason: cleared.Reason,
		LinkedReturn: wrongRef, Actor: cleared.Actor, RecordedAt: cleared.RecordedAt,
	}}
	rows := f5bClearanceRows(t, f.filing)
	if len(rows) != 2 || rows[0] != wantRows[0] || rows[1] != wantRows[1] {
		t.Fatalf("recapture clearance histories = %+v, want %+v", rows, wantRows)
	}
}

func TestF5jWrongTaxpayerCancellationFlagsForRecaptureAndClearNamesReplacement(t *testing.T) {
	t.Parallel()
	f := newF5fFixture(t)
	wrongRef := f5fPostedReturn(t, f)
	f5jSeedRightTaxpayer(t, f.filing)
	proposed := f5jProposeWrongTaxpayer(t, f, wrongRef)
	f5jApproveWrongTaxpayer(t, f, proposed.Reference)
	f5jAssertWrongReturnCancelled(t, f, wrongRef)
	f5jAssertFlaggedWorkItem(t, f, wrongRef)
	rightRef := f5jCaptureRightReturn(t, f)
	f5jAssertCapturedUnderRightTaxpayer(t, f, wrongRef, rightRef)
	cleared := f5jClearRecaptureFlag(t, f, wrongRef, rightRef)
	f5jAssertMutualLinksAndHistory(t, f, wrongRef, rightRef, cleared)
}

func TestF5jCancellationRejectsUnknownCategoryWithoutWriting(t *testing.T) {
	t.Parallel()
	f := newF5fFixture(t)
	wrongRef := f5fPostedReturn(t, f)
	before := f5fSnapshot(t, f.filing)
	for _, tc := range []struct {
		name    string
		body    string
		pointer string
		reason  string
	}{
		{"unknown category", `{"reason":"Wrong TIN","category":"wrong_period"}`,
			"/category", "not_a_choice"},
		{"unknown alias", `{"reason":"Wrong TIN","reason_category":"wrong_period"}`,
			"/reason_category", "not_a_choice"},
		{"conflicting aliases",
			`{"reason":"Wrong TIN","category":"wrong_taxpayer","reason_category":"wrong_period"}`,
			"/reason_category", "mismatch"},
		{"missing reason with category", `{"category":"wrong_taxpayer"}`,
			"/reason", "reason_required"},
	} {
		rec := f2fCall(t, f.requests, f2gMakerA(), http.MethodPost,
			f5eCancellationPath(wrongRef), tc.body)
		decodeF2fProblem(t, rec, http.StatusUnprocessableEntity, tc.pointer, tc.reason)
		f5fAssertSnapshotUnchanged(t, f.filing, before)
	}
	if flag, _ := f5jReturnLink(t, f.filing, wrongRef); flag != "" {
		t.Fatalf("refused category changed return flag to %q", flag)
	}
	accepted := decodeF2fView(t, f2fCall(t, f.requests, f2gMakerA(),
		http.MethodPost, f5eCancellationPath(wrongRef),
		`{"reason":"Wrong TIN","reason_category":"wrong_taxpayer"}`), http.StatusCreated)
	if accepted.ReasonCategory != filing.CancellationReasonCategoryWrongTaxpayer {
		t.Fatalf("reason_category alias proposed = %+v", accepted)
	}
	if flag, _ := f5jReturnLink(t, f.filing, wrongRef); flag != "" {
		t.Fatalf("proposing alias changed return flag to %q", flag)
	}
}
