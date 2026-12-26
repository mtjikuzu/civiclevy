package filing_test

import (
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/filing"
	"github.com/mtjikuzu/civiclevy/internal/simulated/accounting"
	"github.com/mtjikuzu/civiclevy/internal/store"
)

const (
	f6hFields18000 = `{"box_01_std_sales":"180000.00","box_02_output_vat":"18000.00",` +
		`"box_03_input_vat":"0.00","box_04_import_vat":"0.00",` +
		`"box_05_net_tax_due":"18000.00"}`
	f6hAmount18000 = "18000.00"
	f6hAmount50000 = "50000.00"
	f6hDayActual   = "2027-05-22"
	f6hDayLate120  = "2027-06-20"
)

type f6hFixture struct {
	*f6gFixture
	inbox    *filing.Inbox
	receiver *accounting.Receiver
}

func newF6hFixture(t *testing.T) *f6hFixture {
	t.Helper()
	f := newF6gFixture(t)
	return &f6hFixture{
		f6gFixture: f,
		inbox: filing.NewInbox(f.st, f.clock,
			filing.WithInboxApply(filing.NewHandoffAcknowledgements(f.pack).Apply)),
		receiver: accounting.NewReceiver(f.accounting, f.clock),
	}
}

func (f *f6hFixture) approveDeemedAndPost() string {
	f.t.Helper()
	proposed := f.proposeDeemed()
	approved := decodeF2fView(f.t, f.decide(f6eManagerA(), proposed.Reference,
		`{"decision":"approve","revision":2}`), http.StatusOK)
	if approved.State != filing.RequestStateApproved {
		f.t.Fatalf("approved deemed state = %q, want approved", approved.State)
	}
	handoffRef, payload, raw := f2jOutboxHandoff(f.t, f.st)
	if payload.Cause != filing.HandoffCauseFirstPosting ||
		payload.Entries[0].Amount != f6hAmount50000 {
		f.t.Fatalf("deemed first handoff = %+v", payload)
	}
	reply := f.deliver(f.t, raw)
	if got := f2jJournalNet(f.t, f.accounting, payload.ReturnReference); got != f6hAmount50000 {
		f.t.Fatalf("journal net after deemed = %s, want %s", got, f6hAmount50000)
	}
	f2jAcknowledge(f.t, f.inbox, "f6h-ack-deemed", reply)
	return handoffRef
}

func (f *f6hFixture) deliver(t *testing.T, raw []byte) accounting.Reply {
	t.Helper()
	reply, err := f.receiver.Apply(t.Context(), filing.Source, raw)
	if err != nil || reply.Outcome != accounting.OutcomeAcknowledged ||
		reply.AcknowledgedAt == nil {
		t.Fatalf("deliver handoff = %+v, %v", reply, err)
	}
	return reply
}

func (f *f6hFixture) submitActual(t *testing.T, fields, key string) filing.ReturnVersionView {
	t.Helper()
	opened := f1iDecodeReturn(t, f1iRequest(t, f.returns, f1eOwner1(), http.MethodPost,
		"/api/v1/obligations/ob-jan/returns", ""), http.StatusCreated)
	f1iDecodeReturn(t, f1iRequest(t, f.returns, f1eOwner1(), http.MethodPut,
		f1iDraftPath(opened.Reference), `{"revision":1,"fields":`+fields+`}`), http.StatusOK)
	return f1lDecodeVersion(t, f1lSubmit(t, f.returns, f1eOwner1(), opened.Reference,
		`{}`, key), http.StatusCreated)
}

func f6hVersionRow(t *testing.T, st *store.Store, returnRef string, versionNo int) f6fVersionRow {
	t.Helper()
	var row f6fVersionRow
	err := st.QueryRow(t.Context(),
		`SELECT tr.reference, v.version_no, v.kind, v.prior_version, v.state, v.channel,
		        v.definition_code, v.definition_version, v.content_digest, v.nil,
		        v.submitted_by, v.on_behalf_of, v.filed_at, v.filed_on, v.revision,
		        (v.content->'fields'->>'box_05_net_tax_due')::bigint
		 FROM return_version v JOIN tax_return tr ON tr.reference = v."return"
		 WHERE v."return" = $1 AND v.version_no = $2`, returnRef, versionNo).
		Scan(&row.ReturnRef, &row.VersionNo, &row.Kind, &row.PriorVersion,
			&row.State, &row.Channel, &row.DefCode, &row.DefVersion, &row.Digest,
			&row.Nil, &row.SubmittedBy, &row.OnBehalfOf, &row.FiledAt, &row.FiledOn,
			&row.Revision, &row.TaxDueMinor)
	if err != nil {
		t.Fatalf("read version %s/v%d: %v", returnRef, versionNo, err)
	}
	return row
}

func f6hReadHandoff(t *testing.T, st *store.Store, ref string) (string, string, string) {
	t.Helper()
	var cause, state, journal string
	if err := st.QueryRow(t.Context(),
		`SELECT cause, state, journal_reference FROM liability_handoff
		 WHERE reference = $1`, ref).Scan(&cause, &state, &journal); err != nil {
		t.Fatalf("read handoff %s: %v", ref, err)
	}
	return cause, state, journal
}

func f6hAssertReplacementPayload(t *testing.T, payload filing.LiabilityHandoffRequested,
	returnRef, deemedReverse, actualPost string, daysLate int,
) {
	t.Helper()
	if payload.Cause != filing.HandoffCauseDeemedReplacement ||
		len(payload.Entries) != 2 || payload.ReturnReference != returnRef ||
		payload.FiledOn != f6hDayActual || payload.FirstFiledOn != f6hDayActual ||
		payload.Lateness.DaysLate != daysLate || payload.Lateness.Deemed ||
		payload.Lateness.Nil || payload.Lateness.LateFilingsInLookback != 0 {
		t.Fatalf("deemed replacement payload = %+v", payload)
	}
	reverse, post := payload.Entries[0], payload.Entries[1]
	if reverse.Kind != filing.HandoffEntryReverse ||
		reverse.BusinessReference != deemedReverse || reverse.VersionNo != 1 ||
		reverse.Amount != f6hAmount50000 || reverse.Currency != "example" ||
		reverse.Reverses != returnRef+"/v1/post/1" ||
		post.Kind != filing.HandoffEntryPost || post.BusinessReference != actualPost ||
		post.VersionNo != 2 || post.Amount != f6hAmount18000 ||
		post.Currency != "example" || post.Reverses != "" {
		t.Fatalf("deemed replacement entries = %+v", payload.Entries)
	}
}

func f6hAssertReplacementStored(t *testing.T, f *f6hFixture, returnRef, handoffRef,
	deemedReverse, actualPost string,
) {
	t.Helper()
	cause, state, journal := f6hReadHandoff(t, f.st, handoffRef)
	if cause != filing.HandoffCauseDeemedReplacement ||
		state != filing.HandoffStateRequested || journal != "" {
		t.Fatalf("replacement handoff = cause %s state %s journal %s",
			cause, state, journal)
	}
	want := []f2jEntryRow{
		{1, filing.HandoffEntryReverse, deemedReverse, 1, 5000000, "example",
			returnRef + "/v1/post/1"},
		{2, filing.HandoffEntryPost, actualPost, 2, 1800000, "example", ""},
	}
	rows := f6hEntryRows(t, f.st, handoffRef)
	if fmt.Sprint(rows) != fmt.Sprint(want) {
		t.Fatalf("stored replacement entries = %+v, want %+v", rows, want)
	}
}

func f6hEntryRows(t *testing.T, st *store.Store, handoffRef string) []f2jEntryRow {
	t.Helper()
	rows, err := st.Query(t.Context(), `SELECT sequence, kind, business_reference,
		version_no, amount, currency, reverses
		FROM liability_handoff_entry WHERE handoff = $1 ORDER BY sequence`, handoffRef)
	if err != nil {
		t.Fatalf("read replacement entries: %v", err)
	}
	defer rows.Close()
	var entries []f2jEntryRow
	for rows.Next() {
		var entry f2jEntryRow
		if err := rows.Scan(&entry.sequence, &entry.kind, &entry.business,
			&entry.versionNo, &entry.amount, &entry.currency, &entry.reverses); err != nil {
			t.Fatalf("scan replacement entry: %v", err)
		}
		entries = append(entries, entry)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("iterate replacement entries: %v", err)
	}
	return entries
}

func f6hAssertReplacedEvent(t *testing.T, st *store.Store) {
	t.Helper()
	subject, raw := f6fReadOutboxEvent(t, st, filing.ActionDeemedAssessmentReplaced)
	if subject != "typereg-a" {
		t.Fatalf("deemed_assessment_replaced subject = %q, want typereg-a", subject)
	}
	var payload filing.DeemedAssessmentReplacedPayload
	if err := json.Unmarshal(raw, &payload); err != nil {
		t.Fatalf("decode deemed_assessment_replaced: %v; body=%s", err, raw)
	}
	marker := f6fDecodeMarker(t, raw)
	if payload.Obligation != "ob-jan" || payload.DeemedVersion != 1 ||
		payload.ActualVersion != 2 ||
		marker.SchemaID != filing.SchemaDeemedAssessmentReplaced ||
		marker.SchemaVersion != 1 {
		t.Fatalf("deemed_assessment_replaced payload = %+v marker=%+v", payload, marker)
	}
	if got := f2jCount(t, st, `SELECT count(*) FROM outbox WHERE event_type = $1`,
		filing.EventType(filing.ActionDeemedAssessmentReplaced)); got != 1 {
		t.Fatalf("deemed_assessment_replaced events = %d, want 1", got)
	}
	if got := f2jCount(t, st, `SELECT count(*) FROM outbox WHERE event_type = $1`,
		filing.EventType(filing.ActionReturnVersionSuperseded)); got != 0 {
		t.Fatalf("return_version_superseded events on deemed replacement = %d, want 0", got)
	}
}

func f6hAssertStandingAndObligation(t *testing.T, f *f6hFixture, returnRef,
	handoffOne, handoffTwo string,
) {
	t.Helper()
	var standing, latest int
	if err := f.st.QueryRow(t.Context(),
		`SELECT standing_version, latest_version_no FROM tax_return WHERE reference = $1`,
		returnRef).Scan(&standing, &latest); err != nil {
		t.Fatalf("read return standing: %v", err)
	}
	if standing != 2 || latest != 2 {
		t.Fatalf("return standing/latest = %d/%d, want 2/2", standing, latest)
	}
	var count int64
	if err := f.st.QueryRow(t.Context(),
		`SELECT count(*) FROM return_standing WHERE "return" = $1`,
		returnRef).Scan(&count); err != nil {
		t.Fatalf("count return standing: %v", err)
	}
	if count != 2 {
		t.Fatalf("return_standing rows = %d, want 2", count)
	}
	var versionNo int
	var cause, handoff string
	if err := f.st.QueryRow(t.Context(),
		`SELECT version_no, cause, handoff FROM return_standing
		 WHERE "return" = $1 AND sequence = 1`, returnRef).
		Scan(&versionNo, &cause, &handoff); err != nil {
		t.Fatalf("read first standing row: %v", err)
	}
	if versionNo != 1 || cause != "first" || handoff != handoffOne {
		t.Fatalf("first standing row = v%d %s %s, want v1 first %s",
			versionNo, cause, handoff, handoffOne)
	}
	if err := f.st.QueryRow(t.Context(),
		`SELECT version_no, cause, handoff FROM return_standing
		 WHERE "return" = $1 AND sequence = 2`, returnRef).
		Scan(&versionNo, &cause, &handoff); err != nil {
		t.Fatalf("read replacement standing row: %v", err)
	}
	if versionNo != 2 || cause != "supersede" || handoff != handoffTwo {
		t.Fatalf("replacement standing row = v%d %s %s, want v2 supersede %s",
			versionNo, cause, handoff, handoffTwo)
	}
	var state, filedReturn, firstFiledOn string
	if err := f.st.QueryRow(t.Context(),
		`SELECT state, filed_return, first_filed_on FROM obligation
		 WHERE reference = 'ob-jan'`).Scan(&state, &filedReturn, &firstFiledOn); err != nil {
		t.Fatalf("read filed obligation: %v", err)
	}
	if state != "filed" || filedReturn != returnRef || firstFiledOn != f6hDayActual {
		t.Fatalf("obligation after replacement = %s filed=%q first=%q",
			state, filedReturn, firstFiledOn)
	}
}

func f6hAssertPostedActual(t *testing.T, f *f6hFixture, returnRef, handoffTwo,
	journalTwo string,
) {
	t.Helper()
	deemed := f6hVersionRow(t, f.st, returnRef, 1)
	if deemed.State != filing.ReturnStatePosted || deemed.Kind != filing.ReturnKindDeemed {
		t.Fatalf("stored deemed version = %+v, want posted deemed", deemed)
	}
	actual := f6hVersionRow(t, f.st, returnRef, 2)
	if actual.State != filing.ReturnStatePosted || actual.Kind != filing.ReturnKindOriginal ||
		actual.FiledOn != f6hDayActual || actual.TaxDueMinor != 1800000 {
		t.Fatalf("actual version = %+v, want posted original 18000.00", actual)
	}
	read := f1lDecodeVersion(t, f1lRequest(t, f.returns, f1eOwner1(), http.MethodGet,
		f1lVersionPath(returnRef, 1), "", ""), http.StatusOK)
	if read.State != filing.ReturnStateReplaced {
		t.Fatalf("deemed version read state = %q, want replaced", read.State)
	}
	cause, state, journal := f6hReadHandoff(t, f.st, handoffTwo)
	if cause != filing.HandoffCauseDeemedReplacement ||
		state != filing.HandoffStateAcknowledged || journal != journalTwo {
		t.Fatalf("replacement handoff after ack = %s %s %s", cause, state, journal)
	}
	if got := f2jJournalNet(t, f.accounting, returnRef); got != f6hAmount18000 {
		t.Fatalf("journal net after replacement = %s, want %s", got, f6hAmount18000)
	}
	counts := map[string]int64{
		filing.ActionReturnAssessed:               2,
		filing.ActionLiabilityHandoffRequested:    2,
		filing.ActionLiabilityPosted:              2,
		filing.ActionDeemedAssessmentReplaced:     1,
		filing.ActionFilingDeemedAssessmentNotice: 1,
		filing.ActionFilingAssessmentNotice:       1,
		filing.ActionDeemedAssessmentApproved:     1,
		filing.ActionReturnVersionSuperseded:      0,
	}
	for action, want := range counts {
		if got := f2jCount(t, f.st, `SELECT count(*) FROM outbox WHERE event_type = $1`,
			filing.EventType(action)); got != want {
			t.Fatalf("%s events = %d, want %d", action, got, want)
		}
	}
}

func TestF6hActualReturnReplacesPostedDeemedAssessment(t *testing.T) {
	t.Parallel()
	f := newF6hFixture(t)
	f.seedEscalatedWithPostedPrior()
	handoffOne := f.approveDeemedAndPost()
	_, firstPayload, _ := f2jOutboxHandoff(t, f.st)
	returnRef := firstPayload.ReturnReference

	submitted := f.submitActual(t, f6hFields18000, "f6h-actual")
	if submitted.Return != returnRef || submitted.Version != 2 ||
		submitted.Kind != filing.ReturnKindOriginal {
		t.Fatalf("submitted actual version = %+v", submitted)
	}
	handoffTwo, payloadTwo, rawTwo := f2jOutboxHandoff(t, f.st)
	deemedReverse := returnRef + "/v1/reverse/1"
	actualPost := returnRef + "/v2/post/1"
	f6hAssertReplacementPayload(t, payloadTwo, returnRef, deemedReverse, actualPost, 91)
	f6hAssertReplacementStored(t, f, returnRef, handoffTwo, deemedReverse, actualPost)
	f6hAssertReplacedEvent(t, f.st)
	f6hAssertStandingAndObligation(t, f, returnRef, handoffOne, handoffTwo)

	replyTwo := f.deliver(t, rawTwo)
	if replyTwo.JournalReference != "JRN-000002" {
		t.Fatalf("replacement journal = %q, want JRN-000002", replyTwo.JournalReference)
	}
	wantRefs := []string{deemedReverse, actualPost}
	if fmt.Sprint(replyTwo.BusinessReferences) != fmt.Sprint(wantRefs) {
		t.Fatalf("replacement references = %v, want %v",
			replyTwo.BusinessReferences, wantRefs)
	}
	before := f2jJournalRows(t, f.accounting)
	f2jAcknowledge(t, f.inbox, "f6h-ack-actual", replyTwo)
	if after := f2jJournalRows(t, f.accounting); after != before {
		t.Fatalf("acknowledgement changed journal: before=%s after=%s", before, after)
	}
	f6hAssertPostedActual(t, f, returnRef, handoffTwo, replyTwo.JournalReference)
	f6hAssertJournalRows(t, f.accounting, returnRef, handoffOne, handoffTwo)
}

func f6hAssertJournalRows(t *testing.T, st *store.Store, returnRef, handoffOne,
	handoffTwo string,
) {
	t.Helper()
	want := []string{
		"post|" + returnRef + "/v1/post/1|" + handoffOne + "|" +
			returnRef + "|1|50000.00|example|",
		"reverse|" + returnRef + "/v1/reverse/1|" + handoffTwo + "|" +
			returnRef + "|1|50000.00|example|" + returnRef + "/v1/post/1",
		"post|" + returnRef + "/v2/post/1|" + handoffTwo + "|" +
			returnRef + "|2|18000.00|example|",
	}
	if got := f2jJournalRows(t, st); got != strings.Join(want, "\n") {
		t.Fatalf("journal rows after replacement =\n%s\nwant\n%s", got, strings.Join(want, "\n"))
	}
}

func TestF6hLatenessFactsUseActualFilingDay(t *testing.T) {
	t.Parallel()
	f := newF6hFixture(t)
	f.seedEscalatedWithPostedPrior()
	f.approveDeemedAndPost()
	_, firstPayload, _ := f2jOutboxHandoff(t, f.st)
	returnRef := firstPayload.ReturnReference
	f.clock.Set(time.Date(2027, time.June, 20, 12, 0, 0, 0, time.UTC))

	submitted := f.submitActual(t, f6hFields18000, "f6h-late120")
	if submitted.FiledOn != f6hDayLate120 || submitted.Version != 2 {
		t.Fatalf("late actual version = %+v, want filed %s", submitted, f6hDayLate120)
	}
	_, payloadTwo, _ := f2jOutboxHandoff(t, f.st)
	if payloadTwo.Cause != filing.HandoffCauseDeemedReplacement ||
		payloadTwo.Lateness.DaysLate != 120 || payloadTwo.Lateness.Deemed ||
		payloadTwo.FiledOn != f6hDayLate120 || payloadTwo.FirstFiledOn != f6hDayLate120 {
		t.Fatalf("120-day replacement payload = %+v", payloadTwo)
	}
	var daysLate int
	var lateness string
	var filedOn string
	if err := f.st.QueryRow(t.Context(),
		`SELECT filed_on, days_late, lateness::text FROM assessment
		 WHERE "return" = $1 AND version_no = 2`, returnRef).
		Scan(&filedOn, &daysLate, &lateness); err != nil {
		t.Fatalf("read late assessment: %v", err)
	}
	var facts filing.LiabilityHandoffLateness
	if err := json.Unmarshal([]byte(lateness), &facts); err != nil {
		t.Fatalf("decode late lateness: %v; %s", err, lateness)
	}
	if filedOn != f6hDayLate120 || daysLate != 120 || facts.DaysLate != 120 ||
		facts.Deemed || facts.Nil {
		t.Fatalf("late assessment lateness = %s %d %+v", filedOn, daysLate, facts)
	}
	_, _, firstFiledOn := f6hObligationFacts(t, f.st)
	if firstFiledOn != f6hDayLate120 {
		t.Fatalf("obligation first_filed_on = %q, want %s", firstFiledOn, f6hDayLate120)
	}
}

func f6hObligationFacts(t *testing.T, st *store.Store) (string, string, string) {
	t.Helper()
	var state, filedReturn, firstFiledOn string
	if err := st.QueryRow(t.Context(),
		`SELECT state, filed_return, first_filed_on FROM obligation
		 WHERE reference = 'ob-jan'`).Scan(&state, &filedReturn, &firstFiledOn); err != nil {
		t.Fatalf("read obligation facts: %v", err)
	}
	return state, filedReturn, firstFiledOn
}

func TestF6hActualWaitingBehindDeemedReplacesOnAcknowledgement(t *testing.T) {
	t.Parallel()
	f := newF6hFixture(t)
	f.seedEscalatedWithPostedPrior()
	proposed := f.proposeDeemed()
	decodeF2fView(t, f.decide(f6eManagerA(), proposed.Reference,
		`{"decision":"approve","revision":2}`), http.StatusOK)
	handoffOne, firstPayload, rawOne := f2jOutboxHandoff(t, f.st)
	returnRef := firstPayload.ReturnReference

	submitted := f.submitActual(t, f6hFields18000, "f6h-waiting")
	if submitted.Version != 2 || submitted.State != filing.ReturnStateAwaitingPrior {
		t.Fatalf("actual behind in-flight deemed = %+v", submitted)
	}
	if got := f2jCount(t, f.st,
		`SELECT count(*) FROM liability_handoff`); got != 1 {
		t.Fatalf("handoffs before deemed acknowledgement = %d, want 1", got)
	}
	replyOne := f.deliver(t, rawOne)
	f2jAcknowledge(t, f.inbox, "f6h-ack-deemed-inflight", replyOne)
	handoffTwo, payloadTwo, rawTwo := f2jOutboxHandoff(t, f.st)
	if handoffTwo == handoffOne {
		t.Fatalf("replacement handoff reused %s", handoffTwo)
	}
	deemedReverse := returnRef + "/v1/reverse/1"
	actualPost := returnRef + "/v2/post/1"
	f6hAssertReplacementPayload(t, payloadTwo, returnRef, deemedReverse, actualPost, 91)
	f6hAssertReplacementStored(t, f, returnRef, handoffTwo, deemedReverse, actualPost)
	replyTwo := f.deliver(t, rawTwo)
	f2jAcknowledge(t, f.inbox, "f6h-ack-actual-inflight", replyTwo)
	f6hAssertPostedActual(t, f, returnRef, handoffTwo, replyTwo.JournalReference)
	f6hAssertJournalRows(t, f.accounting, returnRef, handoffOne, handoffTwo)
}

func TestF6hAmendmentReplacingDeemedReturnMovesObligationToFiled(t *testing.T) {
	t.Parallel()
	f := newF6hFixture(t)
	f.pack.Filing.Amendments.Review = countrypack.FilingAmendmentReview{}
	f.seedEscalatedWithPostedPrior()
	handoffOne := f.approveDeemedAndPost()
	_, firstPayload, _ := f2jOutboxHandoff(t, f.st)
	returnRef := firstPayload.ReturnReference

	f1iDecodeReturn(t, f1iRequest(t, f.returns, f1eOwner1(),
		http.MethodPost, f2iAmendPath(returnRef),
		`{"reason":"Replace the estimate with the actual return"}`), http.StatusCreated)
	f1iDecodeReturn(t, f1iRequest(t, f.returns, f1eOwner1(), http.MethodPut,
		f1iDraftPath(returnRef), `{"revision":1,"fields":`+f6hFields18000+`}`),
		http.StatusOK)
	submitted := f1lDecodeVersion(t, f1lSubmit(t, f.returns, f1eOwner1(),
		returnRef, f2jV2Body, "f6h-amend-actual"), http.StatusCreated)
	if submitted.Version != 2 || submitted.Kind != filing.ReturnKindTaxpayerAmendment ||
		submitted.PriorVersion != 1 {
		t.Fatalf("amended actual version = %+v", submitted)
	}
	handoffTwo, payloadTwo, _ := f2jOutboxHandoff(t, f.st)
	if payloadTwo.Cause != filing.HandoffCauseDeemedReplacement ||
		len(payloadTwo.Entries) != 2 || payloadTwo.Lateness.Deemed ||
		payloadTwo.Lateness.DaysLate != 91 {
		t.Fatalf("amendment replacement payload = %+v", payloadTwo)
	}
	f6hAssertStandingAndObligation(t, f, returnRef, handoffOne, handoffTwo)
}

func TestF6hNilActualReturnReplacesPostedDeemedAssessment(t *testing.T) {
	t.Parallel()
	f := newF6hFixture(t)
	f.seedEscalatedWithPostedPrior()
	handoffOne := f.approveDeemedAndPost()
	_, firstPayload, _ := f2jOutboxHandoff(t, f.st)
	returnRef := firstPayload.ReturnReference

	version := f1lDecodeVersion(t, f1lRequest(t, f.returns, f1eOwner1(),
		http.MethodPost, "/api/v1/obligations/ob-jan/nil-return", "", "f6h-nil-actual"),
		http.StatusCreated)
	if version.Return != returnRef || version.Version != 2 || !version.Nil ||
		version.Kind != filing.ReturnKindOriginal {
		t.Fatalf("nil actual version = %+v", version)
	}
	handoffTwo, payloadTwo, _ := f2jOutboxHandoff(t, f.st)
	if payloadTwo.Cause != filing.HandoffCauseDeemedReplacement ||
		len(payloadTwo.Entries) != 2 || payloadTwo.Entries[1].Amount != "0.00" ||
		!payloadTwo.Lateness.Nil || payloadTwo.Lateness.Deemed {
		t.Fatalf("nil replacement payload = %+v", payloadTwo)
	}
	f6hAssertStandingAndObligation(t, f, returnRef, handoffOne, handoffTwo)
}
