package filing_test

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"

	"github.com/mtjikuzu/civiclevy/internal/domain"
	"github.com/mtjikuzu/civiclevy/internal/filing"
	"github.com/mtjikuzu/civiclevy/internal/simulated/accounting"
	"github.com/mtjikuzu/civiclevy/internal/store"
	"github.com/mtjikuzu/civiclevy/internal/store/storetest"
)

const (
	f5fReason     = "Filed against the repealed schedule"
	f5fJournal3   = "JRN-000003"
	f5fV2Reverse  = "/v2/reverse/1"
	f5fV1Repost   = "/v1/post/2"
	f5fChannel    = "api"
	f5fAmountZero = "0.00"
)

type f5fFixture struct {
	returns    http.Handler
	requests   http.Handler
	verify     http.Handler
	filing     *store.Store
	accounting *store.Store
	receiver   *accounting.Receiver
	inbox      *filing.Inbox
}

func newF5fFixture(t *testing.T) f5fFixture {
	t.Helper()
	_, accountingStore, filingStore, returns := f2jStores(t)
	pack := f1iPack(t)
	clk := f1iClock()
	return f5fFixture{
		returns:  returns,
		requests: filing.NewRequestHandler(filingStore, pack, clk),
		verify:   filing.NewReceiptVerificationHandler(filingStore, pack, clk),
		filing:   filingStore, accounting: accountingStore,
		receiver: accounting.NewReceiver(accountingStore, clk),
		inbox: filing.NewInbox(filingStore, clk,
			filing.WithInboxApply(filing.NewHandoffAcknowledgements(pack).Apply)),
	}
}

func f5fPropose(t *testing.T, handler http.Handler, returnRef string) filing.RequestView {
	t.Helper()
	rec := f2fCall(t, handler, f2gMakerA(), http.MethodPost,
		f5eCancellationPath(returnRef), `{"reason":"`+f5fReason+`"}`)
	return decodeF2fView(t, rec, http.StatusCreated)
}

func f5fDecide(t *testing.T, handler http.Handler, requestRef, body string) filing.RequestView {
	t.Helper()
	rec := f2fCall(t, handler, f1eCheckerA(), http.MethodPost,
		"/api/v1/filing-requests/"+requestRef+"/decision", body)
	return decodeF2fView(t, rec, http.StatusOK)
}

func f5fApprove(t *testing.T, f f5fFixture, requestRef string) filing.RequestView {
	t.Helper()
	return f5fDecide(t, f.requests, requestRef, `{"decision":"approve","revision":1}`)
}

func f5fSupersededPostedReturn(t *testing.T, f f5fFixture) (string, string, string) {
	t.Helper()
	opened := f1sSeedAndOpen(t, f.returns, f.filing, f2jFields42500)
	f1lDecodeVersion(t, f1lSubmit(t, f.returns, f1eOwner1(), opened.Reference,
		`{}`, "f5f-v1"), http.StatusCreated)
	handoffOne := f2jPostFirstVersion(t, f.accounting, f.filing, f.receiver, f.inbox)
	versionOneBefore := f2iVersionRow(t, f.filing, opened.Reference, 1)
	f2jSubmitAmendment(t, f.returns, f.filing, opened.Reference, versionOneBefore)
	handoffTwo, _, rawTwo := f2jOutboxHandoff(t, f.filing)
	replyTwo := f2jDeliverSupersede(t, f.accounting, f.receiver, opened.Reference,
		handoffOne, handoffTwo, rawTwo)
	f2jAcknowledge(t, f.inbox, "f5f-ack-2", replyTwo)
	return opened.Reference, handoffOne, handoffTwo
}

func f5fReceiptRef(t *testing.T, st *store.Store, returnRef string, version int) string {
	t.Helper()
	var reference string
	if err := st.QueryRow(t.Context(),
		`SELECT reference FROM filing_receipt WHERE "return" = $1 AND version_no = $2`,
		returnRef, version).Scan(&reference); err != nil {
		t.Fatalf("read receipt for %s/v%d: %v", returnRef, version, err)
	}
	return reference
}

func f5fVerifyReceipt(t *testing.T, f f5fFixture, reference string) filing.ReceiptVerificationView {
	t.Helper()
	return f2rDecode(t, f2rVerify(t, f.verify, http.MethodGet, "", reference))
}

func f5fCancelHandoff(t *testing.T, st *store.Store) (string, filing.LiabilityHandoffRequested, []byte) {
	t.Helper()
	reference, payload, raw := f2jOutboxHandoff(t, st)
	if payload.Cause != filing.HandoffCauseCancel {
		t.Fatalf("latest handoff cause = %q, want cancel", payload.Cause)
	}
	return reference, payload, raw
}

func f5fAssertHandoffRow(t *testing.T, st *store.Store, handoffRef, cause, state,
	journal string,
) {
	t.Helper()
	var gotCause, gotState, gotJournal string
	var revision int
	if err := st.QueryRow(t.Context(),
		`SELECT cause, state, journal_reference, revision FROM liability_handoff
		 WHERE reference = $1`, handoffRef).
		Scan(&gotCause, &gotState, &gotJournal, &revision); err != nil {
		t.Fatalf("read handoff %s: %v", handoffRef, err)
	}
	wantRevision := 1
	if state == filing.HandoffStateAcknowledged {
		wantRevision = 2
	}
	if gotCause != cause || gotState != state || gotJournal != journal ||
		revision != wantRevision {
		t.Fatalf("handoff %s = cause %s state %s journal %q revision %d",
			handoffRef, gotCause, gotState, gotJournal, revision)
	}
}

func f5fStandingRow(t *testing.T, st *store.Store, returnRef string) (int, *int, string, string) {
	t.Helper()
	var sequence int
	var versionNo *int
	var cause, handoff string
	if err := st.QueryRow(t.Context(),
		`SELECT sequence, version_no, cause, handoff FROM return_standing
		 WHERE "return" = $1 ORDER BY sequence DESC LIMIT 1`, returnRef).
		Scan(&sequence, &versionNo, &cause, &handoff); err != nil {
		t.Fatalf("read latest standing row for %s: %v", returnRef, err)
	}
	return sequence, versionNo, cause, handoff
}

func f5fStandingPointer(t *testing.T, st *store.Store, returnRef string) int {
	t.Helper()
	var standing int
	if err := st.QueryRow(t.Context(),
		`SELECT standing_version FROM tax_return WHERE reference = $1`,
		returnRef).Scan(&standing); err != nil {
		t.Fatalf("read standing pointer for %s: %v", returnRef, err)
	}
	return standing
}

func f5fEntryRows(t *testing.T, st *store.Store, handoffRef string) []f2jEntryRow {
	t.Helper()
	rows, err := st.Query(t.Context(), `SELECT sequence, kind, business_reference,
		version_no, amount, currency, reverses
		FROM liability_handoff_entry WHERE handoff = $1 ORDER BY sequence`, handoffRef)
	if err != nil {
		t.Fatalf("read handoff entries: %v", err)
	}
	defer rows.Close()
	var entries []f2jEntryRow
	for rows.Next() {
		var entry f2jEntryRow
		if err := rows.Scan(&entry.sequence, &entry.kind, &entry.business,
			&entry.versionNo, &entry.amount, &entry.currency, &entry.reverses); err != nil {
			t.Fatalf("scan handoff entry: %v", err)
		}
		entries = append(entries, entry)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("iterate handoff entries: %v", err)
	}
	return entries
}

func f5fEventCount(t *testing.T, st *store.Store, action string) int64 {
	t.Helper()
	return f2jCount(t, st, `SELECT count(*) FROM outbox WHERE event_type = $1`,
		filing.EventType(action))
}

func f5fOutboxData(t *testing.T, st *store.Store, action, returnRef string) []byte {
	t.Helper()
	var raw []byte
	if err := st.QueryRow(t.Context(),
		`SELECT data FROM outbox WHERE event_type = $1 AND data->>'return' = $2
		 ORDER BY id DESC LIMIT 1`,
		filing.EventType(action), returnRef).Scan(&raw); err != nil {
		t.Fatalf("read %s event for %s: %v", action, returnRef, err)
	}
	return raw
}

func f5fAssertCancelledEvents(t *testing.T, st *store.Store, returnRef string,
	cancelled, restored int,
) {
	t.Helper()
	var cancelledPayload filing.ReturnCancelledPayload
	if err := json.Unmarshal(f5fOutboxData(t, st, filing.ActionReturnCancelled, returnRef),
		&cancelledPayload); err != nil {
		t.Fatalf("decode return_cancelled: %v", err)
	}
	wantCancelled := filing.ReturnCancelledPayload{
		SchemaID: filing.SchemaReturnCancelled, SchemaVersion: 1,
		Return: returnRef, CancelledVersion: cancelled, RestoredVersion: restored,
	}
	if cancelledPayload != wantCancelled {
		t.Fatalf("return_cancelled payload = %+v, want %+v", cancelledPayload, wantCancelled)
	}
	var notice filing.CancellationNoticePayload
	if err := json.Unmarshal(f5fOutboxData(t, st,
		filing.ActionFilingCancellationNotice, returnRef), &notice); err != nil {
		t.Fatalf("decode filing_cancellation_notice: %v", err)
	}
	if !strings.HasPrefix(notice.NoticeNumber, "notice-") ||
		notice.RegistrationReference != f1sRegistration ||
		notice.Obligation != "ob-1" || notice.ReturnType != "vat_monthly" ||
		notice.PeriodStart != "2026-12-01" || notice.PeriodEnd != "2027-01-01" ||
		notice.Return != returnRef || notice.Version != cancelled ||
		notice.TaxpayerReference != "taxpayer-000000001" {
		t.Fatalf("filing_cancellation_notice payload = %+v", notice)
	}
	if got := f5fEventCount(t, st, filing.ActionReturnCancelled); got != 1 {
		t.Fatalf("return_cancelled events = %d, want 1", got)
	}
	if got := f5fEventCount(t, st, filing.ActionFilingCancellationNotice); got != 1 {
		t.Fatalf("filing_cancellation_notice events = %d, want 1", got)
	}
}

func f5fAssertVersionsUnchanged(t *testing.T, st *store.Store, returnRef string,
	before map[int]string,
) {
	t.Helper()
	for version, row := range before {
		if got := f2iVersionRow(t, st, returnRef, version); got != row {
			t.Fatalf("version %d changed on cancellation:\nbefore=%s\nafter=%s",
				version, row, got)
		}
	}
}

func f5fJournalRows(t *testing.T, returnRef, handoffOne, handoffTwo,
	cancelRef string,
) string {
	t.Helper()
	rows := []string{
		"post|" + returnRef + f2jV1PostRef + "|" + handoffOne + "|" +
			returnRef + "|1|" + f2jAmount42500 + "|" + f2jCurrency + "|",
		"reverse|" + returnRef + f2jV1ReverseRef + "|" + handoffTwo + "|" +
			returnRef + "|1|" + f2jAmount42500 + "|" + f2jCurrency + "|" +
			returnRef + f2jV1PostRef,
		"post|" + returnRef + f2jV2PostRef + "|" + handoffTwo + "|" +
			returnRef + "|2|" + f2jAmount38000 + "|" + f2jCurrency + "|",
		"reverse|" + returnRef + f5fV2Reverse + "|" + cancelRef + "|" +
			returnRef + "|2|" + f2jAmount38000 + "|" + f2jCurrency + "|" +
			returnRef + f2jV2PostRef,
		"post|" + returnRef + f5fV1Repost + "|" + cancelRef + "|" +
			returnRef + "|1|" + f2jAmount42500 + "|" + f2jCurrency + "|",
	}
	return strings.Join(rows, "\n")
}

func TestF5fCancelStandingVersionRestoresPreviousAndRevokesReceipt(t *testing.T) {
	t.Parallel()
	f := newF5fFixture(t)
	returnRef, handoffOne, handoffTwo := f5fSupersededPostedReturn(t, f)
	receiptOne := f5fReceiptRef(t, f.filing, returnRef, 1)
	receiptTwo := f5fReceiptRef(t, f.filing, returnRef, 2)
	before := map[int]string{
		1: f2iVersionRow(t, f.filing, returnRef, 1),
		2: f2iVersionRow(t, f.filing, returnRef, 2),
	}
	request := f5fPropose(t, f.requests, returnRef)
	approved := f5fApprove(t, f, request.Reference)
	if approved.State != filing.RequestStateApproved || approved.Revision != 2 {
		t.Fatalf("approved cancellation request = %+v", approved)
	}
	if got := f5fStandingPointer(t, f.filing, returnRef); got != 1 {
		t.Fatalf("standing pointer = %d, want 1", got)
	}
	f5fAssertVersionsUnchanged(t, f.filing, returnRef, before)
	cancelRef, payload, raw := f5fCancelHandoff(t, f.filing)
	f5fAssertRestorePayload(t, returnRef, payload)
	f5fAssertRestoreStored(t, f, returnRef, cancelRef)
	f5fAssertCancelledEvents(t, f.filing, returnRef, 2, 1)
	reply := f5fDeliverCancel(t, f, returnRef, cancelRef, handoffOne, handoffTwo, raw)
	f2jAssertRepeatedDelivery(t, f.accounting, f.receiver, raw, reply)
	f2jAcknowledge(t, f.inbox, "f5f-ack-3", reply)
	f5fAssertRestoreAcknowledged(t, f, cancelRef)
	if got := f5fVerifyReceipt(t, f, receiptTwo).Status; got != filing.ReceiptStatusRevoked {
		t.Fatalf("version 2 receipt status = %q, want revoked", got)
	}
	if got := f5fVerifyReceipt(t, f, receiptOne).Status; got != filing.ReceiptStatusValid {
		t.Fatalf("version 1 receipt status = %q, want valid", got)
	}
}

func f5fAssertRestorePayload(t *testing.T, returnRef string, payload filing.LiabilityHandoffRequested) {
	t.Helper()
	want := []filing.LiabilityHandoffEntry{
		{
			Kind: filing.HandoffEntryReverse, BusinessReference: returnRef + f5fV2Reverse,
			VersionNo: 2, Amount: f2jAmount38000, Currency: f2jCurrency,
			Reverses: returnRef + f2jV2PostRef,
		},
		{
			Kind: filing.HandoffEntryPost, BusinessReference: returnRef + f5fV1Repost,
			VersionNo: 1, Amount: f2jAmount42500, Currency: f2jCurrency,
		},
	}
	if payload.Cause != filing.HandoffCauseCancel || !reflect.DeepEqual(payload.Entries, want) {
		t.Fatalf("cancel handoff = %+v, want entries %+v", payload, want)
	}
}

func f5fAssertRestoreStored(t *testing.T, f f5fFixture, returnRef, cancelRef string) {
	t.Helper()
	f5fAssertHandoffRow(t, f.filing, cancelRef, filing.HandoffCauseCancel,
		filing.HandoffStateRequested, "")
	want := []f2jEntryRow{
		{1, filing.HandoffEntryReverse, returnRef + f5fV2Reverse, 2, 3800000,
			f2jCurrency, returnRef + f2jV2PostRef},
		{2, filing.HandoffEntryPost, returnRef + f5fV1Repost, 1, 4250000,
			f2jCurrency, ""},
	}
	if got := f5fEntryRows(t, f.filing, cancelRef); !reflect.DeepEqual(got, want) {
		t.Fatalf("cancel entries = %+v, want %+v", got, want)
	}
	sequence, versionNo, cause, handoff := f5fStandingRow(t, f.filing, returnRef)
	if sequence != 3 || versionNo == nil || *versionNo != 1 ||
		cause != "cancel" || handoff != cancelRef {
		t.Fatalf("cancel standing row = seq %d version=%v cause=%s handoff=%s",
			sequence, versionNo, cause, handoff)
	}
	if got := f2jCount(t, f.filing, `SELECT count(*) FROM return_standing WHERE "return" = $1`,
		returnRef); got != 3 {
		t.Fatalf("standing rows = %d, want 3", got)
	}
}

func f5fDeliverCancel(t *testing.T, f f5fFixture, returnRef, cancelRef, handoffOne,
	handoffTwo string, raw []byte,
) accounting.Reply {
	t.Helper()
	reply, err := f.receiver.Apply(t.Context(), filing.Source, raw)
	if err != nil || reply.Outcome != accounting.OutcomeAcknowledged ||
		reply.JournalReference != f5fJournal3 {
		t.Fatalf("cancel delivery = %+v, %v", reply, err)
	}
	wantRefs := []string{returnRef + f5fV2Reverse, returnRef + f5fV1Repost}
	if !reflect.DeepEqual(reply.BusinessReferences, wantRefs) {
		t.Fatalf("cancel references = %v, want %v", reply.BusinessReferences, wantRefs)
	}
	if got := f2jJournalRows(t, f.accounting); got != f5fJournalRows(t,
		returnRef, handoffOne, handoffTwo, cancelRef) {
		t.Fatalf("journal after cancel = %s", got)
	}
	if got := f2jJournalNet(t, f.accounting, returnRef); got != f2jAmount42500 {
		t.Fatalf("journal net after cancel = %s, want %s", got, f2jAmount42500)
	}
	return reply
}

func f5fAssertRestoreAcknowledged(t *testing.T, f f5fFixture, cancelRef string) {
	t.Helper()
	f5fAssertHandoffRow(t, f.filing, cancelRef, filing.HandoffCauseCancel,
		filing.HandoffStateAcknowledged, f5fJournal3)
	if got := f5fEventCount(t, f.filing, filing.ActionLiabilityPosted); got != 2 {
		t.Fatalf("liability_posted events = %d, want 2", got)
	}
	if got := f5fEventCount(t, f.filing, filing.ActionFilingAssessmentNotice); got != 2 {
		t.Fatalf("assessment notices = %d, want 2", got)
	}
}

func f5fSeedOverdueReturn(t *testing.T, f f5fFixture) filing.ReturnView {
	t.Helper()
	f1iSeedRegistration(t, f.filing, f1sRegistration)
	insertFilingObligation(t, f.filing, f1eObligation{
		ref: "ob-1", registration: f1sRegistration, periodStart: "2026-12-01",
		opensOn: "2026-12-01", statutory: "2027-01-04", effective: "2027-01-04",
		state: "open",
	})
	opened := f1iOpenReturn(t, f.returns, "ob-1")
	f1sSaveDraft(t, f.returns, opened.Reference, f2jFields42500)
	return opened
}

func TestF5fCancelOnlyVersionClearsPointerAndReturnsObligationToOverdue(t *testing.T) {
	t.Parallel()
	f := newF5fFixture(t)
	opened := f5fSeedOverdueReturn(t, f)
	submitted := f1lDecodeVersion(t, f1lSubmit(t, f.returns, f1eOwner1(),
		opened.Reference, `{}`, "f5f-only"), http.StatusCreated)
	if submitted.Receipt == nil {
		t.Fatal("submitted version has no receipt")
	}
	handoffOne := f2jPostFirstVersion(t, f.accounting, f.filing, f.receiver, f.inbox)
	request := f5fPropose(t, f.requests, opened.Reference)
	approved := f5fApprove(t, f, request.Reference)
	if approved.State != filing.RequestStateApproved {
		t.Fatalf("approved cancellation = %+v", approved)
	}
	f5fAssertSingleCancelStored(t, f, opened.Reference)
	cancelRef, payload, raw := f5fCancelHandoff(t, f.filing)
	f5fAssertSingleCancelPayload(t, opened.Reference, payload)
	f5fAssertCancelledEvents(t, f.filing, opened.Reference, 1, 0)
	reply := f5fDeliverSingleCancel(t, f, opened.Reference, cancelRef, handoffOne, raw)
	f2jAssertRepeatedDelivery(t, f.accounting, f.receiver, raw, reply)
	f2jAcknowledge(t, f.inbox, "f5f-ack-only", reply)
	f5fAssertSingleCancelAcknowledged(t, f, cancelRef)
	if got := f5fVerifyReceipt(t, f, submitted.Receipt.Reference).Status; got != filing.ReceiptStatusRevoked {
		t.Fatalf("only version receipt status = %q, want revoked", got)
	}
}

func f5fAssertSingleCancelStored(t *testing.T, f f5fFixture, returnRef string) {
	t.Helper()
	if got := f5fStandingPointer(t, f.filing, returnRef); got != 0 {
		t.Fatalf("standing pointer = %d, want 0", got)
	}
	sequence, versionNo, cause, handoff := f5fStandingRow(t, f.filing, returnRef)
	if sequence != 2 || versionNo != nil || cause != "cancel" || handoff == "" {
		t.Fatalf("single cancel standing row = seq %d version=%v cause=%s handoff=%s",
			sequence, versionNo, cause, handoff)
	}
	var state, filedReturn, firstFiledOn string
	if err := f.filing.QueryRow(t.Context(),
		`SELECT state, filed_return, first_filed_on FROM obligation WHERE reference = 'ob-1'`).
		Scan(&state, &filedReturn, &firstFiledOn); err != nil {
		t.Fatalf("read obligation after cancel: %v", err)
	}
	if state != "overdue" || filedReturn != "" || firstFiledOn != "" {
		t.Fatalf("obligation after cancel = state %s filed_return %q first_filed_on %q",
			state, filedReturn, firstFiledOn)
	}
	var fromState, toState, causeText string
	if err := f.filing.QueryRow(t.Context(),
		`SELECT from_state, to_state, cause FROM obligation_history
		 WHERE obligation = 'ob-1' ORDER BY sequence DESC LIMIT 1`).
		Scan(&fromState, &toState, &causeText); err != nil {
		t.Fatalf("read obligation history after cancel: %v", err)
	}
	if fromState != "filed" || toState != "overdue" || causeText != "cancellation" {
		t.Fatalf("obligation history after cancel = %s->%s cause %s",
			fromState, toState, causeText)
	}
}

func f5fAssertSingleCancelPayload(t *testing.T, returnRef string,
	payload filing.LiabilityHandoffRequested,
) {
	t.Helper()
	want := []filing.LiabilityHandoffEntry{{
		Kind: filing.HandoffEntryReverse, BusinessReference: returnRef + f2jV1ReverseRef,
		VersionNo: 1, Amount: f2jAmount42500, Currency: f2jCurrency,
		Reverses: returnRef + f2jV1PostRef,
	}}
	if payload.Cause != filing.HandoffCauseCancel || !reflect.DeepEqual(payload.Entries, want) {
		t.Fatalf("single cancel handoff = %+v, want entries %+v", payload, want)
	}
}

func f5fDeliverSingleCancel(t *testing.T, f f5fFixture, returnRef, cancelRef,
	handoffOne string, raw []byte,
) accounting.Reply {
	t.Helper()
	reply, err := f.receiver.Apply(t.Context(), filing.Source, raw)
	if err != nil || reply.Outcome != accounting.OutcomeAcknowledged ||
		reply.JournalReference != "JRN-000002" {
		t.Fatalf("single cancel delivery = %+v, %v", reply, err)
	}
	wantRefs := []string{returnRef + f2jV1ReverseRef}
	if !reflect.DeepEqual(reply.BusinessReferences, wantRefs) {
		t.Fatalf("single cancel references = %v, want %v", reply.BusinessReferences, wantRefs)
	}
	wantRows := strings.Join([]string{
		"post|" + returnRef + f2jV1PostRef + "|" + handoffOne + "|" +
			returnRef + "|1|" + f2jAmount42500 + "|" + f2jCurrency + "|",
		"reverse|" + returnRef + f2jV1ReverseRef + "|" + cancelRef + "|" +
			returnRef + "|1|" + f2jAmount42500 + "|" + f2jCurrency + "|" +
			returnRef + f2jV1PostRef,
	}, "\n")
	if got := f2jJournalRows(t, f.accounting); got != wantRows {
		t.Fatalf("journal after single cancel = %s, want %s", got, wantRows)
	}
	if got := f2jJournalNet(t, f.accounting, returnRef); got != f5fAmountZero {
		t.Fatalf("journal net after single cancel = %s, want %s", got, f5fAmountZero)
	}
	return reply
}

func f5fAssertSingleCancelAcknowledged(t *testing.T, f f5fFixture, cancelRef string) {
	t.Helper()
	f5fAssertHandoffRow(t, f.filing, cancelRef, filing.HandoffCauseCancel,
		filing.HandoffStateAcknowledged, "JRN-000002")
	if got := f5fEventCount(t, f.filing, filing.ActionLiabilityPosted); got != 1 {
		t.Fatalf("liability_posted events = %d, want 1", got)
	}
	if got := f5fEventCount(t, f.filing, filing.ActionFilingAssessmentNotice); got != 1 {
		t.Fatalf("assessment notices = %d, want 1", got)
	}
}

func f5fSnapshot(t *testing.T, st *store.Store) string {
	t.Helper()
	var snapshot string
	if err := st.QueryRow(t.Context(), `SELECT
		COALESCE((SELECT string_agg(to_jsonb(r)::text, ',' ORDER BY r.reference)
		          FROM request r), '') || '|' ||
		COALESCE((SELECT string_agg(to_jsonb(v)::text, ',' ORDER BY v.request, v.voter)
		          FROM request_vote v), '') || '|' ||
		COALESCE((SELECT string_agg(to_jsonb(h)::text, ',' ORDER BY h.request, h.sequence)
		          FROM request_history h), '') || '|' ||
		COALESCE((SELECT string_agg(to_jsonb(tr)::text, ',' ORDER BY tr.reference)
		          FROM tax_return tr), '') || '|' ||
		COALESCE((SELECT string_agg(to_jsonb(v)::text, ',' ORDER BY v."return", v.version_no)
		          FROM return_version v), '') || '|' ||
		COALESCE((SELECT string_agg(to_jsonb(s)::text, ',' ORDER BY s."return", s.sequence)
		          FROM return_standing s), '') || '|' ||
		COALESCE((SELECT string_agg(to_jsonb(o)::text, ',' ORDER BY o.reference)
		          FROM obligation o), '') || '|' ||
		COALESCE((SELECT string_agg(to_jsonb(oh)::text, ',' ORDER BY oh.id)
		          FROM obligation_history oh), '') || '|' ||
		COALESCE((SELECT string_agg(to_jsonb(h)::text, ',' ORDER BY h.reference)
		          FROM liability_handoff h), '') || '|' ||
		COALESCE((SELECT string_agg(to_jsonb(e)::text, ',' ORDER BY e.handoff, e.sequence)
		          FROM liability_handoff_entry e), '') || '|' ||
		COALESCE((SELECT string_agg(to_jsonb(rc)::text, ',' ORDER BY rc.reference)
		          FROM filing_receipt rc), '') || '|' ||
		COALESCE((SELECT string_agg(ob.event_id || ':' || ob.event_type, ',' ORDER BY ob.event_id)
		          FROM outbox ob), '')`).Scan(&snapshot); err != nil {
		t.Fatalf("read F5f snapshot: %v", err)
	}
	return snapshot
}

func f5fInsertInFlightVersion(t *testing.T, st *store.Store, returnRef string) {
	t.Helper()
	if _, err := st.Exec(t.Context(),
		`INSERT INTO return_version
		 ("return", version_no, kind, prior_version, state, channel, definition_code,
		  definition_version, content, content_digest, nil, reason,
		  acknowledged_warnings, submitted_by, on_behalf_of, filed_at, filed_on, revision)
		 VALUES ($1, 2, 'taxpayer_amendment', 1, 'submitted', $2, 'vat_monthly', 1,
		         '{"fields":{},"nil":false}'::jsonb, $3, false, '', '[]'::jsonb,
		         'principal-owner', '', '2027-01-05T09:00:00Z', '2027-01-05', 1)`,
		returnRef, f5fChannel, strings.Repeat("b", 64)); err != nil {
		t.Fatalf("seed in-flight version: %v", err)
	}
}

func f5fPostedReturn(t *testing.T, f f5fFixture) string {
	t.Helper()
	opened := f1sSeedAndOpen(t, f.returns, f.filing, f2jFields42500)
	f1lDecodeVersion(t, f1lSubmit(t, f.returns, f1eOwner1(), opened.Reference,
		`{}`, "f5f-posted"), http.StatusCreated)
	f2jPostFirstVersion(t, f.accounting, f.filing, f.receiver, f.inbox)
	return opened.Reference
}

func TestF5fApprovalRefusesChangedInFlightOrAuthoritySubject(t *testing.T) {
	t.Parallel()
	t.Run("subject changed", func(t *testing.T) {
		t.Parallel()
		f := newF5fFixture(t)
		returnRef := f5fPostedReturn(t, f)
		request := f5fPropose(t, f.requests, returnRef)
		versionOneBefore := f2iVersionRow(t, f.filing, returnRef, 1)
		f2jSubmitAmendment(t, f.returns, f.filing, returnRef, versionOneBefore)
		before := f5fSnapshot(t, f.filing)
		rec := f2fCall(t, f.requests, f1eCheckerA(), http.MethodPost,
			"/api/v1/filing-requests/"+request.Reference+"/decision",
			`{"decision":"approve","revision":1}`)
		decodeF2fProblem(t, rec, http.StatusConflict, "/version",
			string(domain.ReasonRequestChanged))
		f5fAssertSnapshotUnchanged(t, f.filing, before)
	})
	t.Run("version in flight", func(t *testing.T) {
		t.Parallel()
		f := newF5fFixture(t)
		returnRef := f5fPostedReturn(t, f)
		request := f5fPropose(t, f.requests, returnRef)
		f5fInsertInFlightVersion(t, f.filing, returnRef)
		before := f5fSnapshot(t, f.filing)
		rec := f2fCall(t, f.requests, f1eCheckerA(), http.MethodPost,
			"/api/v1/filing-requests/"+request.Reference+"/decision",
			`{"decision":"approve","revision":1}`)
		decodeF2fProblem(t, rec, http.StatusConflict, "/version",
			string(domain.ReasonVersionInFlight))
		f5fAssertSnapshotUnchanged(t, f.filing, before)
	})
	t.Run("authority initiated version", func(t *testing.T) {
		t.Parallel()
		f := newF2fFixture(t)
		f5eSeedReturn(t, f.st, "deemed", "posted", 1)
		if _, err := f.st.Exec(t.Context(),
			`INSERT INTO request
			 (reference, kind, subject_kind, subject_reference, subject_revision, state,
			  proposed_by, office, payload, schedule, reason, revision)
			 VALUES ('request-cancel-deemed', 'cancellation', 'return', 'return-1', 2,
			         'proposed', 'principal-maker-a', 'A',
			         '{"version":1,"version_revision":4}'::jsonb, '{}'::jsonb,
			         'Cancel it', 1)`); err != nil {
			t.Fatalf("seed cancellation request against deemed version: %v", err)
		}
		before := f5fSnapshot(t, f.st)
		rec := f2fCall(t, f.handler, f1eCheckerA(), http.MethodPost,
			"/api/v1/filing-requests/request-cancel-deemed/decision",
			`{"decision":"approve","revision":1}`)
		decodeF2fProblem(t, rec, http.StatusConflict, "/version",
			string(domain.ReasonAuthorityInitiatedNotCancellable))
		f5fAssertSnapshotUnchanged(t, f.st, before)
	})
}

func f5fAssertSnapshotUnchanged(t *testing.T, st *store.Store, before string) {
	t.Helper()
	if after := f5fSnapshot(t, st); after != before {
		t.Fatalf("refusal changed stored state:\nbefore=%s\nafter=%s", before, after)
	}
}

func TestCancellationApprovalRacingAmendment(t *testing.T) {
	t.Parallel()
	f := newF5fFixture(t)
	ref := f5fSeedOverdueReturn(t, f).Reference
	f1lDecodeVersion(t, f1lSubmit(t, f.returns, f1eOwner1(), ref, `{}`, "cancel-race"), http.StatusCreated)
	f2jPostFirstVersion(t, f.accounting, f.filing, f.receiver, f.inbox)
	request := f5fPropose(t, f.requests, ref)
	var approval, amendment *httptest.ResponseRecorder
	storetest.RaceOnRow(t, f.filing, `SELECT reference FROM tax_return WHERE reference=$1 FOR UPDATE`, ref,
		func() {
			approval = f2fCall(t, f.requests, f1eCheckerA(), http.MethodPost,
				"/api/v1/filing-requests/"+request.Reference+"/decision", `{"decision":"approve","revision":1}`)
		}, func() {
			amendment = f1iRequest(t, f.returns, f1eOwner1(), http.MethodPost,
				f2iAmendPath(ref), `{"reason":"Correct input VAT"}`)
		})
	decodeF2fView(t, approval, http.StatusOK)
	if amendment.Code != http.StatusConflict {
		t.Fatalf("amendment after cancellation = %d %s", amendment.Code, amendment.Body)
	}
	f5fAssertSingleCancelStored(t, f, ref)
}
