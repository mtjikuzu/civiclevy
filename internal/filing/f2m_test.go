package filing_test

import (
	"encoding/json"
	"net/http"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/filing"
	"github.com/mtjikuzu/civiclevy/internal/store"
)

const (
	f2mReason         = "Claim a larger input VAT deduction"
	f2mRejectReason   = "Input VAT unsupported"
	f2mDecreaseFields = `{"box_01_std_sales":"600000.00","box_02_output_vat":"60000.00",` +
		`"box_03_input_vat":"27000.00","box_04_import_vat":"2500.00",` +
		`"box_05_net_tax_due":"30500.00"}`
	f2mRaiseFields = `{"box_01_std_sales":"600000.00","box_02_output_vat":"60000.00",` +
		`"box_03_input_vat":"13000.00","box_04_import_vat":"2500.00",` +
		`"box_05_net_tax_due":"44500.00"}`
	f2mCreditFields = `{"box_01_std_sales":"100000.00","box_02_output_vat":"10000.00",` +
		`"box_03_input_vat":"0.00","box_04_import_vat":"22000.00",` +
		`"box_05_net_tax_due":"-12000.00"}`
	f2mRequestPathPrefix = "/api/v1/filing-requests/"
)

func f2mPack(t *testing.T, mutate func(*countrypack.FilingAmendmentReview)) *countrypack.Pack {
	t.Helper()
	base := f1iPack(t)
	copied := *base
	review := copied.Filing.Amendments.Review
	mutate(&review)
	copied.Filing.Amendments.Review = review
	return &copied
}

func f2mHandlers(t *testing.T, pack *countrypack.Pack) (http.Handler, *store.Store) {
	t.Helper()
	st := openFilingTestStore(t)
	returns := filing.NewReturnHandler(st, pack, f1iClock(), f1oTestOptions()...)
	requests := filing.NewRequestHandler(st, pack, f1iClock())
	dispatch := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasPrefix(r.URL.Path, f2mRequestPathPrefix) {
			requests.ServeHTTP(w, r)
			return
		}
		returns.ServeHTTP(w, r)
	})
	return dispatch, st
}

func f2mPostedReturn(t *testing.T, pack *countrypack.Pack) (http.Handler, *store.Store, string) {
	t.Helper()
	handler, st := f2mHandlers(t, pack)
	opened := f1sSeedAndOpen(t, handler, st, f2jFields42500)
	f1lDecodeVersion(t, f1lSubmit(t, handler, f1eOwner1(), opened.Reference,
		`{}`, "f2m-first"), http.StatusCreated)
	handoffRef, businessRef := f1uHandoff(t, st)
	ackAt := f1iInstant.Add(5 * time.Second)
	ack := f1uAcknowledgement(t, handoffRef, []string{businessRef},
		f1uJournalReference, ackAt)
	event := f1uAcknowledgementEvent(t, "f2m-ack", ack, ackAt)
	inbox := filing.NewInbox(st, f1iClock(),
		filing.WithInboxApply(filing.NewHandoffAcknowledgements(pack).Apply))
	if err := inbox.Receive(t.Context(), filing.Destination, event); err != nil {
		t.Fatalf("post first return version: %v", err)
	}
	return handler, st, opened.Reference
}

func f2mAmendDraft(t *testing.T, handler http.Handler, ref, fields string) {
	t.Helper()
	f1iDecodeReturn(t, f1iRequest(t, handler, f1eOwner1(), http.MethodPost,
		f2iAmendPath(ref), `{"reason":"`+f2mReason+`"}`), http.StatusCreated)
	f1iDecodeReturn(t, f1iRequest(t, handler, f1eOwner1(), http.MethodPut,
		f1iDraftPath(ref), `{"revision":1,"fields":`+fields+`}`), http.StatusOK)
}

func f2mAmendAndSubmit(t *testing.T, handler http.Handler, ref, fields, key string,
) filing.ReturnVersionView {
	t.Helper()
	f2mAmendDraft(t, handler, ref, fields)
	return f1lDecodeVersion(t, f1lSubmit(t, handler, f1eOwner1(), ref,
		f2jV2Body, key), http.StatusCreated)
}

func f2mRequestRef(t *testing.T, st *store.Store, returnRef string) string {
	t.Helper()
	var ref string
	if err := st.QueryRow(t.Context(),
		`SELECT reference FROM request
		 WHERE kind = $1 AND subject_kind = $2 AND subject_reference = $3`,
		filing.RequestKindAmendmentReview, filing.RequestSubjectReturn,
		returnRef).Scan(&ref); err != nil {
		t.Fatalf("read amendment review request for %s: %v", returnRef, err)
	}
	return ref
}

func f2mSnapshot(t *testing.T, st *store.Store) string {
	t.Helper()
	return f2iSnapshot(t, st) + "||" + f2gSnapshot(t, st)
}

func f2mAssertRequestView(t *testing.T, view filing.RequestView, returnRef string) {
	t.Helper()
	if !strings.HasPrefix(view.Reference, "request-") ||
		view.Kind != filing.RequestKindAmendmentReview ||
		view.SubjectKind != filing.RequestSubjectReturn ||
		view.SubjectReference != returnRef ||
		view.State != filing.RequestStateProposed ||
		view.ProposedBy != "principal-owner" || view.Office != "A" ||
		view.Reason != f2mReason || view.Version != 2 || view.PriorVersion != 1 ||
		view.VersionRevision != 2 || view.TaxDueChange != "-12000.00" ||
		len(view.Changes) != 2 || len(view.Fields) != 0 || len(view.Schedules) != 0 {
		t.Fatalf("amendment review request = %+v", view)
	}
	f2mAssertChanges(t, view.Changes)
}

func f2mAssertChanges(t *testing.T, changes []filing.ReturnChange) {
	t.Helper()
	want := []filing.ReturnChange{
		{Pointer: "/fields/box_03_input_vat", Original: json.RawMessage(`"15000.00"`),
			Revised: json.RawMessage(`"27000.00"`), Difference: "12000.00"},
		{Pointer: "/fields/box_05_net_tax_due", Original: json.RawMessage(`"42500.00"`),
			Revised: json.RawMessage(`"30500.00"`), Difference: "-12000.00"},
	}
	if len(changes) != len(want) {
		t.Fatalf("changes = %+v, want %d entries", changes, len(want))
	}
	for i := range want {
		if changes[i].Pointer != want[i].Pointer ||
			string(changes[i].Original) != string(want[i].Original) ||
			string(changes[i].Revised) != string(want[i].Revised) ||
			changes[i].Difference != want[i].Difference {
			t.Fatalf("change %d = %+v, want %+v", i, changes[i], want[i])
		}
	}
}

func f2mAssertReviewPayload(t *testing.T, st *store.Store, requestRef string) {
	t.Helper()
	var raw []byte
	if err := st.QueryRow(t.Context(),
		`SELECT payload FROM request WHERE reference = $1`, requestRef).Scan(&raw); err != nil {
		t.Fatalf("read amendment review payload: %v", err)
	}
	var payload filing.AmendmentReviewPayload
	if err := json.Unmarshal(raw, &payload); err != nil {
		t.Fatalf("decode amendment review payload: %v; body=%s", err, raw)
	}
	if payload.Version != 2 || payload.PriorVersion != 1 ||
		payload.VersionRevision != 2 ||
		payload.Trigger != countrypack.AmendmentReviewTriggerDecrease ||
		payload.TaxDueChange != "-12000.00" || len(payload.Changes) != 2 {
		t.Fatalf("amendment review payload = %+v", payload)
	}
	f2mAssertChanges(t, payload.Changes)
}

// TestF2mAmendmentAboveReviewThresholdWaitsForApproval proves an amendment
// lowering tax by more than the pack threshold waits in awaiting_approval with
// one amendment_review request showing only the differences, no handoff and the
// taxpayer's receipt still issued.
func TestF2mAmendmentAboveReviewThresholdWaitsForApproval(t *testing.T) {
	t.Parallel()
	handler, st, ref := f2mPostedReturn(t, f1iPack(t))
	versionOneBefore := f2iVersionRow(t, st, ref, 1)

	submitted := f2mAmendAndSubmit(t, handler, ref, f2mDecreaseFields, "f2m-review")
	if submitted.Version != 2 || submitted.PriorVersion != 1 ||
		submitted.Kind != filing.ReturnKindTaxpayerAmendment ||
		submitted.State != filing.ReturnStateAwaitingApproval ||
		submitted.Revision != 2 || len(submitted.History) != 2 ||
		submitted.Receipt == nil || submitted.Receipt.Version != 2 ||
		submitted.History[0].ToState != filing.ReturnStateSubmitted ||
		submitted.History[1].FromState != filing.ReturnStateSubmitted ||
		submitted.History[1].ToState != filing.ReturnStateAwaitingApproval {
		t.Fatalf("reviewed amendment = %+v", submitted)
	}
	if got := f2iVersionRow(t, st, ref, 1); got != versionOneBefore {
		t.Fatalf("version 1 changed:\nbefore=%s\nafter=%s", versionOneBefore, got)
	}
	requestRef := f2mRequestRef(t, st, ref)
	f2mAssertReviewPayload(t, st, requestRef)
	view := decodeF2fView(t, f1iRequest(t, handler, f1eOwner1(), http.MethodGet,
		f2mRequestPathPrefix+requestRef, ""), http.StatusOK)
	f2mAssertRequestView(t, view, ref)

	counts := []struct {
		query string
		args  []any
		want  int64
	}{
		{`SELECT count(*) FROM liability_handoff`, nil, 1},
		{`SELECT count(*) FROM assessment WHERE "return" = $1`, []any{ref}, 1},
		{`SELECT count(*) FROM return_standing WHERE "return" = $1`, []any{ref}, 1},
		{`SELECT count(*) FROM filing_receipt WHERE "return" = $1 AND version_no = 2`,
			[]any{ref}, 1},
		{`SELECT count(*) FROM request WHERE kind = $1 AND subject_reference = $2`,
			[]any{filing.RequestKindAmendmentReview, ref}, 1},
	}
	for _, count := range counts {
		if got := f1sCount(t, st, count.query, count.args...); got != count.want {
			t.Fatalf("count %q = %d, want %d", count.query, got, count.want)
		}
	}
	if standing := f2kStanding(t, st, ref); standing != 1 {
		t.Fatalf("standing version = %d, want 1", standing)
	}
	if got := f1sCount(t, st,
		`SELECT count(*) FROM outbox WHERE event_type = $1`,
		filing.EventType(filing.ActionReturnVersionRejected)); got != 0 {
		t.Fatalf("return_version_rejected events = %d, want 0", got)
	}
	if got := f1sCount(t, st,
		`SELECT count(*) FROM outbox WHERE event_type = $1`,
		filing.EventType(filing.ActionLiabilityHandoffRequested)); got != 1 {
		t.Fatalf("liability_handoff_requested events = %d, want 1", got)
	}
}

// TestF2mCheckerApprovesAmendmentAssessesAndSupersedes proves approval releases
// the waiting version to assessment and replaces the standing version.
func TestF2mCheckerApprovesAmendmentAssessesAndSupersedes(t *testing.T) {
	t.Parallel()
	handler, st, ref := f2mPostedReturn(t, f1iPack(t))
	versionOneBefore := f2iVersionRow(t, st, ref, 1)
	submitted := f2mAmendAndSubmit(t, handler, ref, f2mDecreaseFields, "f2m-approve")
	if submitted.State != filing.ReturnStateAwaitingApproval {
		t.Fatalf("amendment before approval = %+v", submitted)
	}
	requestRef := f2mRequestRef(t, st, ref)

	approved := decodeF2fView(t, f2fCall(t, handler, f1eCheckerA(), http.MethodPost,
		f2mRequestPathPrefix+requestRef+"/decision",
		`{"decision":"approve","revision":1}`), http.StatusOK)
	if approved.State != filing.RequestStateApproved || approved.Revision != 2 ||
		len(approved.History) != 2 ||
		approved.History[1].FromState != filing.RequestStateProposed ||
		approved.History[1].ToState != filing.RequestStateApproved ||
		approved.History[1].Actor != "principal-checker-a" {
		t.Fatalf("approved request = %+v", approved)
	}
	detail := f1lDecodeVersion(t, f1iRequest(t, handler, f1eOwner1(), http.MethodGet,
		f1lVersionPath(ref, 2), ""), http.StatusOK)
	if detail.State != filing.ReturnStateHandedOver || len(detail.History) != 5 ||
		detail.History[2].FromState != filing.ReturnStateAwaitingApproval ||
		detail.History[2].ToState != filing.ReturnStateSubmitted ||
		detail.History[3].ToState != filing.ReturnStateAssessed ||
		detail.History[4].ToState != filing.ReturnStateHandedOver {
		t.Fatalf("approved amendment version = %+v", detail)
	}
	if standing := f2kStanding(t, st, ref); standing != 2 {
		t.Fatalf("standing version = %d, want 2", standing)
	}
	if got := f2iVersionRow(t, st, ref, 1); got != versionOneBefore {
		t.Fatalf("version 1 changed:\nbefore=%s\nafter=%s", versionOneBefore, got)
	}
	var declared, assessed int64
	if err := st.QueryRow(t.Context(),
		`SELECT declared_tax_due, assessed_tax_due FROM assessment
		 WHERE "return" = $1 AND version_no = 2`, ref).Scan(&declared, &assessed); err != nil {
		t.Fatalf("read amendment assessment: %v", err)
	}
	if declared != 3050000 || assessed != 3050000 {
		t.Fatalf("assessment = declared %d assessed %d, want 3050000", declared, assessed)
	}
	_, payload, _ := f2jOutboxHandoff(t, st)
	if payload.Cause != filing.HandoffCauseSupersede || len(payload.Entries) != 2 ||
		payload.Entries[0].Kind != filing.HandoffEntryReverse ||
		payload.Entries[0].VersionNo != 1 ||
		payload.Entries[1].Kind != filing.HandoffEntryPost ||
		payload.Entries[1].VersionNo != 2 || payload.Entries[1].Amount != "30500.00" {
		t.Fatalf("approved amendment handoff = %+v", payload)
	}
	if got := f1sCount(t, st,
		`SELECT count(*) FROM outbox WHERE event_type = $1`,
		filing.EventType(filing.ActionReturnAssessed)); got != 2 {
		t.Fatalf("return_assessed events = %d, want 2", got)
	}
	if got := f1sCount(t, st,
		`SELECT count(*) FROM outbox WHERE event_type = $1`,
		filing.EventType(filing.ActionReturnVersionSuperseded)); got != 1 {
		t.Fatalf("return_version_superseded events = %d, want 1", got)
	}
}

// TestF2mCheckerRejectsAmendmentKeepsStandingAndNotifiesOwner proves rejection
// ends the version as rejected, leaves the standing version and handoff
// untouched, and publishes the rejection event and notice. Refusals leave state
// unchanged.
func TestF2mCheckerRejectsAmendmentKeepsStandingAndNotifiesOwner(t *testing.T) {
	t.Parallel()
	handler, st, ref := f2mPostedReturn(t, f1iPack(t))
	versionOneBefore := f2iVersionRow(t, st, ref, 1)
	submitted := f2mAmendAndSubmit(t, handler, ref, f2mDecreaseFields, "f2m-reject")
	if submitted.State != filing.ReturnStateAwaitingApproval {
		t.Fatalf("amendment before rejection = %+v", submitted)
	}
	requestRef := f2mRequestRef(t, st, ref)
	before := f2mSnapshot(t, st)

	missingReason := f2fCall(t, handler, f1eCheckerA(), http.MethodPost,
		f2mRequestPathPrefix+requestRef+"/decision", `{"decision":"reject"}`)
	decodeF2fProblem(t, missingReason, http.StatusUnprocessableEntity, "/reason",
		"reason_required")
	if got := f2mSnapshot(t, st); got != before {
		t.Fatalf("missing reason changed state:\nbefore=%s\nafter=%s", before, got)
	}
	wrongOffice := f2fCall(t, handler, f1iCheckerB(), http.MethodPost,
		f2mRequestPathPrefix+requestRef+"/decision", `{"decision":"approve"}`)
	decodeF2fProblem(t, wrongOffice, http.StatusForbidden, "/office", "office_scope")
	if got := f2mSnapshot(t, st); got != before {
		t.Fatalf("wrong office changed state:\nbefore=%s\nafter=%s", before, got)
	}

	rejected := decodeF2fView(t, f2fCall(t, handler, f1eCheckerA(), http.MethodPost,
		f2mRequestPathPrefix+requestRef+"/decision",
		`{"decision":"reject","reason":"`+f2mRejectReason+`"}`), http.StatusOK)
	if rejected.State != filing.RequestStateRejected || rejected.Revision != 2 ||
		len(rejected.History) != 2 ||
		rejected.History[1].ToState != filing.RequestStateRejected {
		t.Fatalf("rejected request = %+v", rejected)
	}
	f2mAssertRejectedVersion(t, handler, st, ref)
	f2mAssertRejectionUnchanged(t, st, ref, versionOneBefore)
	f2mAssertRejectionEvents(t, st, ref)
	if got := f2iVersionRow(t, st, ref, 1); got != versionOneBefore {
		t.Fatalf("version 1 changed after rejection:\nbefore=%s\nafter=%s", versionOneBefore, got)
	}

	afterReject := f2mSnapshot(t, st)
	again := f2fCall(t, handler, f1eCheckerA(), http.MethodPost,
		f2mRequestPathPrefix+requestRef+"/decision", `{"decision":"approve"}`)
	decodeF2fProblem(t, again, http.StatusConflict, "/request", "invalid_state")
	if got := f2mSnapshot(t, st); got != afterReject {
		t.Fatalf("second decision changed state:\nbefore=%s\nafter=%s", afterReject, got)
	}
}

func f2mAssertRejectedVersion(t *testing.T, handler http.Handler, st *store.Store, ref string) {
	t.Helper()
	detail := f1lDecodeVersion(t, f1iRequest(t, handler, f1eOwner1(), http.MethodGet,
		f1lVersionPath(ref, 2), ""), http.StatusOK)
	if detail.State != filing.ReturnStateRejected || detail.Revision != 3 ||
		len(detail.History) != 3 ||
		detail.History[2].FromState != filing.ReturnStateAwaitingApproval ||
		detail.History[2].ToState != filing.ReturnStateRejected ||
		detail.History[2].Actor != "principal-checker-a" {
		t.Fatalf("rejected version = %+v", detail)
	}
	receipt := f1iRequest(t, handler, f1eOwner1(), http.MethodGet,
		f1lVersionPath(ref, 2)+"/receipt", "")
	if receipt.Code != http.StatusOK {
		t.Fatalf("rejected version receipt status = %d, want 200; body=%s",
			receipt.Code, receipt.Body.String())
	}
	if got := f2kVersionState(t, st, ref, 2); got != filing.ReturnStateRejected {
		t.Fatalf("version 2 state = %q, want rejected", got)
	}
}

func f2mAssertRejectionUnchanged(t *testing.T, st *store.Store, ref, versionOneBefore string) {
	t.Helper()
	if standing := f2kStanding(t, st, ref); standing != 1 {
		t.Fatalf("standing version after rejection = %d, want 1", standing)
	}
	if got := f2iVersionRow(t, st, ref, 1); got != versionOneBefore {
		t.Fatalf("version 1 changed on rejection:\nbefore=%s\nafter=%s", versionOneBefore, got)
	}
	counts := map[string]int64{
		`SELECT count(*) FROM assessment WHERE "return" = $1`:                        1,
		`SELECT count(*) FROM liability_handoff WHERE "return" = $1`:                 1,
		`SELECT count(*) FROM return_standing WHERE "return" = $1`:                   1,
		`SELECT count(*) FROM filing_receipt WHERE "return" = $1 AND version_no = 2`: 1,
	}
	for query, want := range counts {
		if got := f1sCount(t, st, query, ref); got != want {
			t.Fatalf("count %q = %d, want %d", query, got, want)
		}
	}
}

func f2mAssertRejectionEvents(t *testing.T, st *store.Store, returnRef string) {
	t.Helper()
	payload := f2mRejectedEvent(t, st, returnRef)
	want := filing.ReturnVersionRejectedPayload{
		SchemaID: filing.SchemaReturnVersionRejected, SchemaVersion: 1,
		Return: returnRef, Version: 2, Reason: f2mRejectReason,
	}
	if payload != want {
		t.Fatalf("return_version_rejected payload = %+v, want %+v", payload, want)
	}
	notice := f2mRejectionNoticeEvent(t, st)
	wantNotice := filing.RejectionNoticePayload{
		NoticeNumber:          "notice-000004",
		TaxpayerReference:     "taxpayer-000000001",
		RegistrationReference: f1sRegistration,
		Obligation:            "ob-1",
		ReturnType:            "vat_monthly",
		PeriodStart:           f1sPeriodStart,
		PeriodEnd:             f1sPeriodEnd,
		Return:                returnRef,
		Version:               2,
		Reason:                f2mRejectReason,
	}
	if !reflect.DeepEqual(notice, wantNotice) {
		t.Fatalf("filing_rejection_notice payload = %+v, want %+v", notice, wantNotice)
	}
	var last int64
	var called bool
	if err := st.QueryRow(t.Context(),
		`SELECT last_value, is_called FROM filing_notice_number_seq`).Scan(&last, &called); err != nil {
		t.Fatalf("read notice sequence: %v", err)
	}
	if last != 4 || !called {
		t.Fatalf("notice sequence = %d called=%v, want 4 called", last, called)
	}
}

func f2mRejectedEvent(t *testing.T, st *store.Store, returnRef string) filing.ReturnVersionRejectedPayload {
	t.Helper()
	var raw []byte
	if err := st.QueryRow(t.Context(),
		`SELECT data FROM outbox WHERE event_type = $1`,
		filing.EventType(filing.ActionReturnVersionRejected)).Scan(&raw); err != nil {
		t.Fatalf("read return_version_rejected event: %v", err)
	}
	var payload filing.ReturnVersionRejectedPayload
	if err := json.Unmarshal(raw, &payload); err != nil {
		t.Fatalf("decode return_version_rejected: %v; body=%s", err, raw)
	}
	if payload.Return != returnRef {
		t.Fatalf("rejected event return = %q, want %q", payload.Return, returnRef)
	}
	return payload
}

func f2mRejectionNoticeEvent(t *testing.T, st *store.Store) filing.RejectionNoticePayload {
	t.Helper()
	var raw []byte
	if err := st.QueryRow(t.Context(),
		`SELECT data FROM outbox WHERE event_type = $1`,
		filing.EventType(filing.ActionFilingRejectionNotice)).Scan(&raw); err != nil {
		t.Fatalf("read filing_rejection_notice event: %v", err)
	}
	var payload filing.RejectionNoticePayload
	if err := json.Unmarshal(raw, &payload); err != nil {
		t.Fatalf("decode filing_rejection_notice: %v; body=%s", err, raw)
	}
	return payload
}

// TestF2mAmendmentThatRaisesTaxGoesStraightThrough proves an amendment the
// pack rule does not catch is assessed and handed over without review.
func TestF2mAmendmentThatRaisesTaxGoesStraightThrough(t *testing.T) {
	t.Parallel()
	handler, st, ref := f2mPostedReturn(t, f1iPack(t))
	submitted := f2mAmendAndSubmit(t, handler, ref, f2mRaiseFields, "f2m-raise")
	if submitted.State != filing.ReturnStateSubmitted || submitted.Revision != 1 ||
		len(submitted.History) != 1 || submitted.Receipt == nil {
		t.Fatalf("raising amendment submission = %+v", submitted)
	}
	if got := f2kVersionState(t, st, ref, 2); got != filing.ReturnStateHandedOver {
		t.Fatalf("version 2 state = %q, want handed_over", got)
	}
	if standing := f2kStanding(t, st, ref); standing != 2 {
		t.Fatalf("standing version = %d, want 2", standing)
	}
	if got := f1sCount(t, st,
		`SELECT count(*) FROM request WHERE kind = $1`,
		filing.RequestKindAmendmentReview); got != 0 {
		t.Fatalf("amendment_review requests = %d, want 0", got)
	}
	if got := f1sCount(t, st, `SELECT count(*) FROM assessment WHERE "return" = $1`,
		ref); got != 2 {
		t.Fatalf("assessments = %d, want 2", got)
	}
	if got := f1sCount(t, st, `SELECT count(*) FROM liability_handoff WHERE "return" = $1`,
		ref); got != 2 {
		t.Fatalf("liability handoffs = %d, want 2", got)
	}
}

// TestF2mCreditAboveThresholdWaitsForApproval proves the credit threshold
// sends an amendment resulting in a large credit to review.
func TestF2mCreditAboveThresholdWaitsForApproval(t *testing.T) {
	t.Parallel()
	pack := f2mPack(t, func(review *countrypack.FilingAmendmentReview) {
		review.DecreaseAbove = nil
	})
	handler, st, ref := f2mPostedReturn(t, pack)
	submitted := f2mAmendAndSubmit(t, handler, ref, f2mCreditFields, "f2m-credit")
	if submitted.State != filing.ReturnStateAwaitingApproval || submitted.Revision != 2 {
		t.Fatalf("credit amendment = %+v, want awaiting_approval", submitted)
	}
	requestRef := f2mRequestRef(t, st, ref)
	var raw []byte
	if err := st.QueryRow(t.Context(),
		`SELECT payload FROM request WHERE reference = $1`, requestRef).Scan(&raw); err != nil {
		t.Fatalf("read credit review payload: %v", err)
	}
	var payload filing.AmendmentReviewPayload
	if err := json.Unmarshal(raw, &payload); err != nil {
		t.Fatalf("decode credit review payload: %v; body=%s", err, raw)
	}
	if payload.Trigger != countrypack.AmendmentReviewTriggerCredit ||
		payload.TaxDueChange != "-54500.00" {
		t.Fatalf("credit review payload = %+v", payload)
	}
}

func TestF2mAmendmentReviewRequiresAConfiguredApprovalChain(t *testing.T) {
	t.Parallel()
	pack := f1iPack(t)
	copied := *pack
	approvals := make(map[string]countrypack.ApprovalSchedule, len(pack.Filing.Approvals))
	for kind, schedule := range pack.Filing.Approvals {
		approvals[kind] = schedule
	}
	delete(approvals, filing.RequestKindAmendmentReview)
	copied.Filing.Approvals = approvals
	handler, st, ref := f2mPostedReturn(t, &copied)
	f2mAmendDraft(t, handler, ref, f2mDecreaseFields)
	before := f2mSnapshot(t, st)
	rec := f1lSubmit(t, handler, f1eOwner1(), ref, f2jV2Body, "f2m-no-chain")
	f1iAssertProblem(t, rec, http.StatusInternalServerError, "", "")
	if got := f2mSnapshot(t, st); got != before {
		t.Fatalf("failed review submission changed state:\nbefore=%s\nafter=%s", before, got)
	}
}
