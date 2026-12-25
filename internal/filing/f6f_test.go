package filing_test

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/mtjikuzu/civiclevy/internal/auth"
	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/domain"
	"github.com/mtjikuzu/civiclevy/internal/filing"
	"github.com/mtjikuzu/civiclevy/internal/filing/canon"
	"github.com/mtjikuzu/civiclevy/internal/simulated/accounting"
	"github.com/mtjikuzu/civiclevy/internal/store"
)

const (
	f6fAmount50000 = "50000.00"
	f6fAmount60000 = "60000.00"
	f6fJournalOne  = "JRN-000001"
)

type f6fFixture struct {
	t          *testing.T
	st         *store.Store
	accounting *store.Store
	pack       *countrypack.Pack
	clock      *dailyTestClock
	deemed     http.Handler
	requests   http.Handler
}

type f6fEventMarker struct {
	SchemaID      string `json:"schema_id"`
	SchemaVersion int    `json:"schema_version"`
}

type f6fVersionRow struct {
	ReturnRef    string
	VersionNo    int
	Kind         string
	PriorVersion int
	State        string
	Channel      string
	DefCode      string
	DefVersion   int
	Digest       string
	Nil          bool
	SubmittedBy  string
	OnBehalfOf   string
	FiledAt      time.Time
	FiledOn      string
	Revision     int
	TaxDueMinor  int64
}

func f6fManagerB() auth.Principal {
	return auth.Principal{
		ID: "principal-enforcement-manager-b", Roles: []auth.Role{auth.RoleEnforcementManager},
		Office: "B", Offices: []auth.Office{"B"}, Segments: []string{"small"},
	}
}

func newF6fFixture(t *testing.T) *f6fFixture {
	t.Helper()
	base, st := f1sOpenStore(t)
	accountingStore, err := store.New(t.Context(), base,
		store.WithSchema(accounting.Schema),
		store.WithRuntimeRole(accounting.RuntimeRole),
		store.WithVersionTable(accounting.VersionTable),
		store.WithMigrations(accounting.Migrations()),
		store.WithSchemaBootstrap(accounting.Schema),
	)
	if err != nil {
		t.Fatalf("open accounting store: %v", err)
	}
	t.Cleanup(accountingStore.Close)
	if err := accountingStore.Init(t.Context()); err != nil {
		t.Fatalf("apply accounting migrations: %v", err)
	}
	c := newDailyTestClock(f6eDay)
	pack, err := countrypack.Default(c)
	if err != nil {
		t.Fatalf("load reference pack: %v", err)
	}
	return &f6fFixture{
		t: t, st: st, accounting: accountingStore, pack: pack, clock: c,
		deemed:   filing.NewDeemedAssessmentHandler(st, pack, c),
		requests: filing.NewRequestHandler(st, pack, c),
	}
}

func (f *f6fFixture) seedEscalatedWithPostedPrior() {
	f.t.Helper()
	e := &f6eFixture{t: f.t, st: f.st, pack: f.pack, clock: f.clock, handler: f.deemed}
	e.seedEscalatedCurrent()
	e.seedPostedPrior()
}

func (f *f6fFixture) call(actor auth.Principal, method, target, body string) *httptest.ResponseRecorder {
	f.t.Helper()
	handler := f.requests
	if strings.Contains(target, "/deemed-assessments") ||
		strings.Contains(target, "/deemed-baseline") {
		handler = f.deemed
	}
	return f2fCall(f.t, handler, actor, method, target, body)
}

func (f *f6fFixture) createDeemed(fields map[string]any) filing.DeemedAssessmentView {
	f.t.Helper()
	body, err := json.Marshal(fields)
	if err != nil {
		f.t.Fatalf("encode deemed create body: %v", err)
	}
	rec := f.call(f6eOfficerA(), http.MethodPost, filing.DeemedAssessmentsPath, string(body))
	return decodeF6eView(f.t, rec, http.StatusCreated)
}

func (f *f6fFixture) updateDeemed(ref string, fields map[string]any) filing.DeemedAssessmentView {
	f.t.Helper()
	body, err := json.Marshal(fields)
	if err != nil {
		f.t.Fatalf("encode deemed update body: %v", err)
	}
	rec := f.call(f6eOfficerA(), http.MethodPut,
		"/api/v1/deemed-assessments/"+ref, string(body))
	return decodeF6eView(f.t, rec, http.StatusOK)
}

func (f *f6fFixture) submitDeemed(ref string) filing.DeemedAssessmentView {
	f.t.Helper()
	rec := f.call(f6eOfficerA(), http.MethodPost,
		"/api/v1/deemed-assessments/"+ref+"/submission", "")
	return decodeF6eView(f.t, rec, http.StatusOK)
}

func (f *f6fFixture) proposeDeemed() filing.DeemedAssessmentView {
	f.t.Helper()
	draft := f.createDeemed(map[string]any{
		"obligation": "ob-jan", "amount": f6fAmount50000,
		"basis": filing.DeemedBasisPriorPeriod,
	})
	return f.submitDeemed(draft.Reference)
}

func (f *f6fFixture) decide(actor auth.Principal, ref, body string) *httptest.ResponseRecorder {
	f.t.Helper()
	return f.call(actor, http.MethodPost,
		"/api/v1/filing-requests/"+ref+"/decision", body)
}

func f6fSnapshot(t *testing.T, st *store.Store) string {
	t.Helper()
	var noticeSequence string
	if err := st.QueryRow(t.Context(),
		`SELECT last_value::text || ':' || is_called::text
		 FROM filing_notice_number_seq`).Scan(&noticeSequence); err != nil {
		t.Fatalf("read filing notice sequence: %v", err)
	}
	return f6eSnapshot(t, st) + "|" + f2gSnapshot(t, st) + "|" +
		f1sSnapshot(t, st) + "|" + noticeSequence
}

func assertF6fUnchanged(t *testing.T, st *store.Store, before string) {
	t.Helper()
	if after := f6fSnapshot(t, st); after != before {
		t.Fatalf("refusal changed stored state:\nbefore=%s\nafter=%s", before, after)
	}
}

func f6fExpectedDigest(t *testing.T) string {
	t.Helper()
	digest, err := canon.Digest(map[string]any{
		"fields": map[string]any{
			"box_01_std_sales":   f1lMustMoney(t, 50000000),
			"box_02_output_vat":  f1lMustMoney(t, 5000000),
			"box_03_input_vat":   f1lMustMoney(t, 0),
			"box_04_import_vat":  f1lMustMoney(t, 0),
			"box_05_net_tax_due": f1lMustMoney(t, 5000000),
		},
		"nil": false,
	})
	if err != nil {
		t.Fatalf("digest expected deemed content: %v", err)
	}
	return digest
}

func f6fReadVersion(t *testing.T, st *store.Store, obligationRef string) f6fVersionRow {
	t.Helper()
	var row f6fVersionRow
	err := st.QueryRow(t.Context(),
		`SELECT tr.reference, v.version_no, v.kind, v.prior_version, v.state, v.channel,
		        v.definition_code, v.definition_version, v.content_digest, v.nil,
		        v.submitted_by, v.on_behalf_of, v.filed_at, v.filed_on, v.revision,
		        (v.content->'fields'->>'box_05_net_tax_due')::bigint
		 FROM return_version v JOIN tax_return tr ON tr.reference = v."return"
		 WHERE tr.obligation = $1 ORDER BY v.version_no DESC LIMIT 1`, obligationRef).
		Scan(&row.ReturnRef, &row.VersionNo, &row.Kind, &row.PriorVersion,
			&row.State, &row.Channel, &row.DefCode, &row.DefVersion, &row.Digest,
			&row.Nil, &row.SubmittedBy, &row.OnBehalfOf, &row.FiledAt, &row.FiledOn,
			&row.Revision, &row.TaxDueMinor)
	if err != nil {
		t.Fatalf("read deemed version for %s: %v", obligationRef, err)
	}
	return row
}

func f6fReadOutboxEvent(t *testing.T, st *store.Store, action string) (string, []byte) {
	t.Helper()
	var subject string
	var raw []byte
	if err := st.QueryRow(t.Context(),
		`SELECT subject, data FROM outbox WHERE event_type = $1 ORDER BY id DESC LIMIT 1`,
		filing.EventType(action)).Scan(&subject, &raw); err != nil {
		t.Fatalf("read %s event: %v", action, err)
	}
	return subject, raw
}

func f6fDecodeMarker(t *testing.T, raw []byte) f6fEventMarker {
	t.Helper()
	var marker f6fEventMarker
	if err := json.Unmarshal(raw, &marker); err != nil {
		t.Fatalf("decode schema marker: %v; body=%s", err, raw)
	}
	return marker
}

func TestF6fApproveDeemedAssessmentPostsLiabilityAndNotifiesOwner(t *testing.T) {
	t.Parallel()
	f := newF6fFixture(t)
	f.seedEscalatedWithPostedPrior()
	draft := f.createDeemed(map[string]any{
		"obligation": "ob-jan", "amount": f6fAmount50000,
		"basis": filing.DeemedBasisPriorPeriod,
	})
	proposed := f.submitDeemed(draft.Reference)
	if proposed.State != filing.RequestStateProposed || proposed.Revision != 2 {
		t.Fatalf("proposed deemed assessment = %+v", proposed)
	}
	before := f6fSnapshot(t, f.st)
	assertF6fDecisionRefusals(t, f, draft.Reference, proposed.Revision)
	assertF6fUnchanged(t, f.st, before)

	rec := f.decide(f6eManagerA(), draft.Reference,
		fmt.Sprintf(`{"decision":"approve","revision":%d}`, proposed.Revision))
	approved := decodeF2fView(t, rec, http.StatusOK)
	if approved.State != filing.RequestStateApproved || approved.Revision != proposed.Revision+1 {
		t.Fatalf("approved request = %+v", approved)
	}
	assertF6fApprovalHistory(t, approved)
	assertF6fApprovedVersionAndObligation(t, f)
	assertF6fApprovalHandoff(t, f)
	assertF6fDeemedApprovedEvent(t, f)

	handoffRef, payload, raw := f2jOutboxHandoff(t, f.st)
	inbox := filing.NewInbox(f.st, f.clock,
		filing.WithInboxApply(filing.NewHandoffAcknowledgements(f.pack).Apply))
	reply := f6fDeliverHandoff(t, f, raw)
	if reply.JournalReference != f6fJournalOne {
		t.Fatalf("accounting journal = %q, want %q", reply.JournalReference, f6fJournalOne)
	}
	if got := f2jJournalNet(t, f.accounting, payload.ReturnReference); got != f6fAmount50000 {
		t.Fatalf("accounting journal net = %s, want %s", got, f6fAmount50000)
	}
	f2jAcknowledge(t, inbox, "f6f-ack-1", reply)
	afterAck := f6fSnapshot(t, f.st)
	f2jAcknowledge(t, inbox, "f6f-ack-2", reply)
	assertF6fUnchanged(t, f.st, afterAck)
	f6fAssertAcknowledgedNotice(t, f, handoffRef, reply, draft.Reference)
}

func assertF6fDecisionRefusals(t *testing.T, f *f6fFixture, ref string, revision int) {
	t.Helper()
	for _, tc := range []struct {
		actor  auth.Principal
		body   string
		status int
		ptr    string
		reason string
	}{
		{f6eOfficerA(), `{"decision":"approve"}`, http.StatusForbidden,
			"/decider", string(domain.ReasonSeparationOfDuties)},
		{f6eApplicant(), `{"decision":"approve"}`, http.StatusForbidden,
			"/roles", string(domain.ReasonRoleMissing)},
		{f1eCheckerA(), `{"decision":"approve"}`, http.StatusForbidden,
			"/roles", string(domain.ReasonRoleMissing)},
		{f6fManagerB(), `{"decision":"approve"}`, http.StatusForbidden,
			"/office", string(domain.ReasonOfficeScope)},
		{f6eManagerA(), `{}`, http.StatusUnprocessableEntity, "/decision", "required"},
		{f6eManagerA(), `{"decision":"maybe"}`, http.StatusUnprocessableEntity,
			"/decision", "unknown_code"},
		{f6eManagerA(), `{"decision":"reject"}`, http.StatusUnprocessableEntity,
			"/reason", "reason_required"},
		{f6eManagerA(), fmt.Sprintf(`{"decision":"approve","revision":%d}`, revision-1),
			http.StatusConflict, "/revision", string(domain.ReasonStaleRevision)},
		{f6eManagerA(), "{", http.StatusBadRequest, "", ""},
	} {
		decodeF2fProblem(t, f.decide(tc.actor, ref, tc.body),
			tc.status, tc.ptr, tc.reason)
	}
	decodeF2fProblem(t, f.decide(f6eManagerA(), "request-missing",
		`{"decision":"approve"}`), http.StatusNotFound, "", "")
}

func assertF6fApprovalHistory(t *testing.T, view filing.RequestView) {
	t.Helper()
	if len(view.History) != 3 {
		t.Fatalf("approved history = %+v, want draft, proposed and approved", view.History)
	}
	last := view.History[2]
	if last.Sequence != 3 || last.FromState != filing.RequestStateProposed ||
		last.ToState != filing.RequestStateApproved || last.Cause != "approved" ||
		last.Actor != "principal-enforcement-manager-a" || !last.RecordedAt.Equal(f6eDay) {
		t.Fatalf("approved history row = %+v", last)
	}
}

func assertF6fApprovedVersionAndObligation(t *testing.T, f *f6fFixture) {
	t.Helper()
	wantDigest := f6fExpectedDigest(t)
	version := f6fReadVersion(t, f.st, "ob-jan")
	if version.VersionNo != 1 || version.Kind != filing.ReturnKindDeemed ||
		version.PriorVersion != 0 || version.State != filing.ReturnStateHandedOver ||
		version.Channel != filing.ReturnChannelAPI || version.DefCode != "vat_monthly" ||
		version.DefVersion != 1 || version.Digest != wantDigest || version.Nil ||
		version.SubmittedBy != "principal-enforcement-manager-a" || version.OnBehalfOf != "" ||
		!version.FiledAt.Equal(f6eDay) || version.FiledOn != "2027-05-22" ||
		version.Revision != 3 || version.TaxDueMinor != 5000000 {
		t.Fatalf("deemed version = %+v, want digest %s", version, wantDigest)
	}
	var standing, latest, returnRevision int
	if err := f.st.QueryRow(t.Context(),
		`SELECT standing_version, latest_version_no, revision FROM tax_return
		 WHERE obligation = 'ob-jan'`).Scan(&standing, &latest, &returnRevision); err != nil {
		t.Fatalf("read deemed return counters: %v", err)
	}
	if standing != 1 || latest != 1 || returnRevision != 3 {
		t.Fatalf("deemed return counters = %d/%d/%d, want 1/1/3",
			standing, latest, returnRevision)
	}
	assertF6fObligationStillEscalated(t, f.st, 1)
	var resulting int
	if err := f.st.QueryRow(t.Context(),
		`SELECT resulting_version FROM deemed_assessment WHERE obligation = 'ob-jan'`).
		Scan(&resulting); err != nil {
		t.Fatalf("read deemed result version: %v", err)
	}
	if resulting != 1 {
		t.Fatalf("deemed resulting version = %d, want 1", resulting)
	}
	f6fAssertAssessmentRow(t, f.st, version.ReturnRef)
	if got := f2jCount(t, f.st, `SELECT count(*) FROM request_vote
		WHERE request IN (SELECT reference FROM request WHERE kind = 'deemed_assessment')`); got != 1 {
		t.Fatalf("deemed request votes = %d, want 1", got)
	}
}

func f6fAssertAssessmentRow(t *testing.T, st *store.Store, returnRef string) {
	t.Helper()
	var outcome, currency, filedOn string
	var declared, assessed int64
	var daysLate int
	var lateness string
	if err := st.QueryRow(t.Context(),
		`SELECT outcome, declared_tax_due, assessed_tax_due, currency, filed_on,
		        COALESCE(days_late, 0), lateness::text
		 FROM assessment WHERE "return" = $1 AND version_no = 1`, returnRef).
		Scan(&outcome, &declared, &assessed, &currency, &filedOn, &daysLate,
			&lateness); err != nil {
		t.Fatalf("read deemed assessment: %v", err)
	}
	var facts filing.LiabilityHandoffLateness
	if err := json.Unmarshal([]byte(lateness), &facts); err != nil {
		t.Fatalf("decode deemed lateness: %v; value=%s", err, lateness)
	}
	if outcome != filing.AssessmentOutcomePassed || declared != 5000000 ||
		assessed != 5000000 || currency != "example" || filedOn != "2027-05-22" ||
		daysLate != 91 || !facts.Deemed || facts.Nil || facts.DaysLate != 91 {
		t.Fatalf("deemed assessment = %s %d/%d %s %s late=%d facts=%+v",
			outcome, declared, assessed, currency, filedOn, daysLate, facts)
	}
}

func assertF6fObligationStillEscalated(t *testing.T, st *store.Store, wantRevision int) {
	t.Helper()
	var state, filedReturn, firstFiledOn string
	var revision int
	if err := st.QueryRow(t.Context(),
		`SELECT state, filed_return, first_filed_on, revision FROM obligation
		 WHERE reference = 'ob-jan'`).
		Scan(&state, &filedReturn, &firstFiledOn, &revision); err != nil {
		t.Fatalf("read obligation after deemed: %v", err)
	}
	if state != filing.ObligationEscalated || filedReturn != "" ||
		firstFiledOn != "" || revision != wantRevision {
		t.Fatalf("obligation after deemed = %s filed=%q first=%q rev=%d, want escalated rev %d",
			state, filedReturn, firstFiledOn, revision, wantRevision)
	}
}

func assertF6fApprovalHandoff(t *testing.T, f *f6fFixture) {
	t.Helper()
	handoffRef, payload, _ := f2jOutboxHandoff(t, f.st)
	if payload.Cause != filing.HandoffCauseFirstPosting || len(payload.Entries) != 1 ||
		payload.Entries[0].Kind != filing.HandoffEntryPost ||
		payload.Entries[0].Amount != f6fAmount50000 ||
		payload.Entries[0].VersionNo != 1 ||
		!payload.Lateness.Deemed || payload.Lateness.DaysLate != 91 ||
		payload.Lateness.Nil || payload.Lateness.LateFilingsInLookback != 0 {
		t.Fatalf("deemed handoff payload = %+v", payload)
	}
	returnRef := payload.ReturnReference
	if !strings.HasPrefix(returnRef, "return-") {
		t.Fatalf("deemed handoff return reference = %q", returnRef)
	}
	var cause, state string
	if err := f.st.QueryRow(t.Context(),
		`SELECT cause, state FROM liability_handoff WHERE reference = $1`, handoffRef).
		Scan(&cause, &state); err != nil {
		t.Fatalf("read deemed handoff: %v", err)
	}
	if cause != filing.HandoffCauseFirstPosting || state != filing.HandoffStateRequested {
		t.Fatalf("deemed handoff row = %s %s", cause, state)
	}
	if got := f2jCount(t, f.st, `SELECT count(*) FROM liability_handoff`); got != 1 {
		t.Fatalf("liability handoffs = %d, want 1", got)
	}
	if got := f2jCount(t, f.st,
		`SELECT count(*) FROM liability_handoff_entry WHERE handoff = $1 AND kind = 'post'
		   AND amount = 5000000 AND currency = 'example' AND version_no = 1`, handoffRef); got != 1 {
		t.Fatalf("deemed posting entries = %d, want 1", got)
	}
	if got := f2jCount(t, f.st,
		`SELECT count(*) FROM return_standing WHERE "return" = $1 AND sequence = 1
		   AND version_no = 1 AND cause = 'first' AND handoff = $2`, returnRef, handoffRef); got != 1 {
		t.Fatalf("deemed standing rows = %d, want 1", got)
	}
	f6fAssertApprovalEvents(t, f.st)
}

func f6fAssertApprovalEvents(t *testing.T, st *store.Store) {
	t.Helper()
	counts := map[string]int64{
		filing.ActionDeemedAssessmentApproved:     1,
		filing.ActionReturnAssessed:               1,
		filing.ActionLiabilityHandoffRequested:    1,
		filing.ActionReturnSubmitted:              0,
		filing.ActionFilingAssessmentNotice:       0,
		filing.ActionFilingDeemedAssessmentNotice: 0,
	}
	for action, want := range counts {
		if got := f2jCount(t, st, `SELECT count(*) FROM outbox WHERE event_type = $1`,
			filing.EventType(action)); got != want {
			t.Fatalf("%s events = %d, want %d", action, got, want)
		}
	}
}

func assertF6fDeemedApprovedEvent(t *testing.T, f *f6fFixture) {
	t.Helper()
	subject, raw := f6fReadOutboxEvent(t, f.st, filing.ActionDeemedAssessmentApproved)
	if subject != "typereg-a" {
		t.Fatalf("deemed_assessment_approved subject = %q, want typereg-a", subject)
	}
	var payload filing.DeemedAssessmentApprovedPayload
	if err := json.Unmarshal(raw, &payload); err != nil {
		t.Fatalf("decode deemed_assessment_approved: %v; body=%s", err, raw)
	}
	marker := f6fDecodeMarker(t, raw)
	if payload.Obligation != "ob-jan" || payload.DeemedVersion != 1 ||
		payload.ActualVersion != 0 ||
		marker.SchemaID != filing.SchemaDeemedAssessmentApproved || marker.SchemaVersion != 1 {
		t.Fatalf("deemed_assessment_approved payload = %+v marker=%+v", payload, marker)
	}
}

func f6fDeliverHandoff(t *testing.T, f *f6fFixture, raw []byte) accounting.Reply {
	t.Helper()
	receiver := accounting.NewReceiver(f.accounting, f.clock)
	reply, err := receiver.Apply(t.Context(), filing.Source, raw)
	if err != nil || reply.Outcome != accounting.OutcomeAcknowledged ||
		reply.AcknowledgedAt == nil {
		t.Fatalf("deliver deemed handoff = %+v, %v", reply, err)
	}
	if got := f2jCount(t, f.accounting, `SELECT count(*) FROM accounting.journal`); got != 1 {
		t.Fatalf("accounting journal rows after deem posting = %d, want 1", got)
	}
	return reply
}

func f6fAssertAcknowledgedNotice(t *testing.T, f *f6fFixture, handoffRef string,
	reply accounting.Reply, requestRef string,
) {
	t.Helper()
	version := f6fReadVersion(t, f.st, "ob-jan")
	if version.State != filing.ReturnStatePosted || version.Revision != 4 {
		t.Fatalf("deemed version after acknowledgement = %+v, want posted rev 4", version)
	}
	var handoffState, journal string
	if err := f.st.QueryRow(t.Context(),
		`SELECT state, journal_reference FROM liability_handoff WHERE reference = $1`,
		handoffRef).Scan(&handoffState, &journal); err != nil {
		t.Fatalf("read acknowledged deemed handoff: %v", err)
	}
	if handoffState != filing.HandoffStateAcknowledged || journal != reply.JournalReference {
		t.Fatalf("deemed handoff after acknowledgement = %s/%s", handoffState, journal)
	}
	assertF6fObligationStillEscalated(t, f.st, 1)
	if got := f2jJournalNet(t, f.accounting, version.ReturnRef); got != f6fAmount50000 {
		t.Fatalf("accounting journal net after acknowledgement = %s, want %s",
			got, f6fAmount50000)
	}
	counts := map[string]int64{
		filing.ActionLiabilityPosted:              1,
		filing.ActionFilingDeemedAssessmentNotice: 1,
		filing.ActionFilingAssessmentNotice:       0,
		filing.ActionDeemedAssessmentApproved:     1,
		filing.ActionReturnAssessed:               1,
		filing.ActionLiabilityHandoffRequested:    1,
	}
	for action, want := range counts {
		if got := f2jCount(t, f.st, `SELECT count(*) FROM outbox WHERE event_type = $1`,
			filing.EventType(action)); got != want {
			t.Fatalf("%s events after acknowledgement = %d, want %d", action, got, want)
		}
	}
	subject, raw := f6fReadOutboxEvent(t, f.st,
		filing.ActionFilingDeemedAssessmentNotice)
	if subject != "typereg-a" {
		t.Fatalf("deemed notice subject = %q, want typereg-a", subject)
	}
	var notice filing.DeemedAssessmentNoticePayload
	if err := json.Unmarshal(raw, &notice); err != nil {
		t.Fatalf("decode deemed notice: %v; body=%s", err, raw)
	}
	marker := f6fDecodeMarker(t, raw)
	if notice.NoticeNumber != "notice-000001" ||
		notice.TaxpayerReference != "taxpayer-000000001" ||
		notice.RegistrationReference != "typereg-a" || notice.Obligation != "ob-jan" ||
		notice.ReturnType != "vat_monthly" || notice.PeriodStart != "2027-01-01" ||
		notice.PeriodEnd != "2027-02-01" || notice.Return != version.ReturnRef ||
		notice.Version != 1 || notice.AssessedTaxDue != f6fAmount50000 ||
		notice.Currency != "example" || notice.DueDate != "2027-02-20" ||
		marker.SchemaID != filing.SchemaFilingDeemedAssessmentNotice || marker.SchemaVersion != 1 {
		t.Fatalf("deemed notice payload = %+v marker=%+v", notice, marker)
	}
	var requestState string
	if err := f.st.QueryRow(t.Context(),
		`SELECT state FROM request WHERE reference = $1`, requestRef).
		Scan(&requestState); err != nil || requestState != filing.RequestStateApproved {
		t.Fatalf("deemed request after acknowledgement = %q, %v", requestState, err)
	}
}

func TestF6fSendBackAndResendClearsEarlierVotes(t *testing.T) {
	t.Parallel()
	f := newF6fFixture(t)
	f.seedEscalatedWithPostedPrior()
	proposed := f.proposeDeemed()
	sentBack := decodeF2fView(t, f.decide(f6eManagerA(), proposed.Reference,
		`{"decision":"send_back","reason":"Raise the estimate","revision":2}`),
		http.StatusOK)
	if sentBack.State != filing.RequestStateSentBack || sentBack.Revision != 3 ||
		len(sentBack.History) != 3 {
		t.Fatalf("sent back deemed assessment = %+v", sentBack)
	}
	f6fAssertVote(t, f.st, proposed.Reference, 1, 1, "send_back", "Raise the estimate")
	before := f6fSnapshot(t, f.st)
	decodeF2fProblem(t, f.decide(f6eManagerA(), proposed.Reference,
		`{"decision":"approve"}`), http.StatusConflict, "/request",
		string(domain.ReasonInvalidState))
	assertF6fUnchanged(t, f.st, before)
	if got := f2jCount(t, f.st, `SELECT count(*) FROM outbox`); got != 0 {
		t.Fatalf("outbox events after send back = %d, want 0", got)
	}

	updated := f.updateDeemed(proposed.Reference, map[string]any{
		"revision": 3, "amount": f6fAmount60000, "basis": filing.DeemedBasisPriorPeriod,
		"fields": map[string]any{
			"box_01_std_sales": "600000.00", "box_02_output_vat": "60000.00",
			"box_03_input_vat": "0.00", "box_04_import_vat": "0.00",
		},
	})
	if updated.State != filing.RequestStateSentBack || updated.Revision != 4 ||
		updated.Amount != f6fAmount60000 {
		t.Fatalf("resend draft = %+v", updated)
	}
	resent := f.submitDeemed(proposed.Reference)
	if resent.State != filing.RequestStateProposed || resent.Revision != 5 ||
		len(resent.History) != 4 || resent.History[3].FromState != filing.RequestStateSentBack ||
		resent.History[3].ToState != filing.RequestStateProposed {
		t.Fatalf("resent deemed assessment = %+v", resent)
	}
	if got := f6fScalarInt(t, f.st,
		`SELECT vote_round FROM request WHERE reference = $1`, proposed.Reference); got != 2 {
		t.Fatalf("request vote round after resend = %d, want 2", got)
	}
	approved := decodeF2fView(t, f.decide(f6eManagerA(), proposed.Reference,
		`{"decision":"approve","revision":5}`), http.StatusOK)
	if approved.State != filing.RequestStateApproved || approved.Revision != 6 ||
		len(approved.History) != 5 {
		t.Fatalf("approved resent deemed assessment = %+v", approved)
	}
	f6fAssertVote(t, f.st, proposed.Reference, 2, 1, "approve", "")
	if got := f2jCount(t, f.st,
		`SELECT count(*) FROM request_vote WHERE request = $1`, proposed.Reference); got != 2 {
		t.Fatalf("deemed request vote rows = %d, want 2", got)
	}
	_, payload, _ := f2jOutboxHandoff(t, f.st)
	if payload.Entries[0].Amount != f6fAmount60000 {
		t.Fatalf("resent deemed handoff amount = %s, want %s",
			payload.Entries[0].Amount, f6fAmount60000)
	}
}

func f6fAssertVote(t *testing.T, st *store.Store, requestRef string, round, level int,
	decision, reason string,
) {
	t.Helper()
	var gotRound, gotLevel int
	var voter, gotDecision, gotReason string
	if err := st.QueryRow(t.Context(),
		`SELECT vote_round, level, voter, decision, reason FROM request_vote
		 WHERE request = $1 AND vote_round = $2 ORDER BY id DESC LIMIT 1`,
		requestRef, round).
		Scan(&gotRound, &gotLevel, &voter, &gotDecision, &gotReason); err != nil {
		t.Fatalf("read vote round %d for %s: %v", round, requestRef, err)
	}
	if gotRound != round || gotLevel != level || voter != "principal-enforcement-manager-a" ||
		gotDecision != decision || gotReason != reason {
		t.Fatalf("vote = round %d level %d %s %s %q, want %d/%d/%s/%q",
			gotRound, gotLevel, voter, gotDecision, gotReason, round, level, decision, reason)
	}
}

func f6fScalarInt(t *testing.T, st *store.Store, query string, args ...any) int {
	t.Helper()
	var value int
	if err := st.QueryRow(t.Context(), query, args...).Scan(&value); err != nil {
		t.Fatalf("scalar %q: %v", query, err)
	}
	return value
}

func TestF6fRejectClosesWithoutEffectAndRefusesChangedSubject(t *testing.T) {
	t.Parallel()
	t.Run("reject closes the request", func(t *testing.T) {
		t.Parallel()
		f := newF6fFixture(t)
		f.seedEscalatedWithPostedPrior()
		proposed := f.proposeDeemed()
		rejected := decodeF2fView(t, f.decide(f6eManagerA(), proposed.Reference,
			`{"decision":"reject","reason":"Insufficient evidence"}`), http.StatusOK)
		if rejected.State != filing.RequestStateRejected || rejected.Revision != 3 ||
			len(rejected.History) != 3 || rejected.History[2].ToState != filing.RequestStateRejected {
			t.Fatalf("rejected deemed assessment = %+v", rejected)
		}
		f6fAssertVote(t, f.st, proposed.Reference, 1, 1, "reject",
			"Insufficient evidence")
		for query, want := range map[string]int64{
			`SELECT count(*) FROM tax_return WHERE obligation = 'ob-jan'`: 0,
			`SELECT count(*) FROM return_version v JOIN tax_return tr
			 ON tr.reference = v."return" WHERE tr.obligation = 'ob-jan'`: 0,
			`SELECT count(*) FROM liability_handoff`: 0,
			`SELECT count(*) FROM outbox`:            0,
		} {
			if got := f2jCount(t, f.st, query); got != want {
				t.Fatalf("count %q after reject = %d, want %d", query, got, want)
			}
		}
		assertF6fObligationStillEscalated(t, f.st, 1)
		before := f6fSnapshot(t, f.st)
		decodeF2fProblem(t, f.decide(f6eManagerA(), proposed.Reference,
			`{"decision":"approve"}`), http.StatusConflict, "/request",
			string(domain.ReasonInvalidState))
		assertF6fUnchanged(t, f.st, before)
	})
	t.Run("approval refuses a changed subject", func(t *testing.T) {
		t.Parallel()
		f := newF6fFixture(t)
		f.seedEscalatedWithPostedPrior()
		proposed := f.proposeDeemed()
		if _, err := f.st.Exec(t.Context(),
			`UPDATE obligation SET state = 'filed', filed_return = 'return-actual',
			 revision = revision + 1 WHERE reference = 'ob-jan'`); err != nil {
			t.Fatalf("mark obligation filed: %v", err)
		}
		before := f6fSnapshot(t, f.st)
		decodeF2fProblem(t, f.decide(f6eManagerA(), proposed.Reference,
			`{"decision":"approve"}`), http.StatusConflict, "/obligation",
			string(domain.ReasonRequestChanged))
		assertF6fUnchanged(t, f.st, before)
	})
	t.Run("approval refuses an ineligible return type", func(t *testing.T) {
		t.Parallel()
		f := newF6fFixture(t)
		f.seedEscalatedWithPostedPrior()
		proposed := f.proposeDeemed()
		for i := range f.pack.Filing.ReturnTypes {
			if f.pack.Filing.ReturnTypes[i].Code == "vat_monthly" {
				f.pack.Filing.ReturnTypes[i].DeemedEligible = false
			}
		}
		before := f6fSnapshot(t, f.st)
		decodeF2fProblem(t, f.decide(f6eManagerA(), proposed.Reference,
			`{"decision":"approve"}`), http.StatusConflict, "/obligation",
			string(domain.ReasonDeemedNotEligible))
		assertF6fUnchanged(t, f.st, before)
	})
	t.Run("approval refuses an estimate already turned into a version", func(t *testing.T) {
		t.Parallel()
		f := newF6fFixture(t)
		f.seedEscalatedWithPostedPrior()
		proposed := f.proposeDeemed()
		if _, err := f.st.Exec(t.Context(),
			`UPDATE deemed_assessment SET resulting_version = 1 WHERE request = $1`,
			proposed.Reference); err != nil {
			t.Fatalf("mark deemed result: %v", err)
		}
		before := f6fSnapshot(t, f.st)
		decodeF2fProblem(t, f.decide(f6eManagerA(), proposed.Reference,
			`{"decision":"approve"}`), http.StatusConflict, "/request",
			string(domain.ReasonInvalidState))
		assertF6fUnchanged(t, f.st, before)
	})
	t.Run("approval refuses a stale registration view", func(t *testing.T) {
		t.Parallel()
		f := newF6fFixture(t)
		f.seedEscalatedWithPostedPrior()
		proposed := f.proposeDeemed()
		if _, err := f.st.Exec(t.Context(),
			`UPDATE registration_view SET view_state = 'stale' WHERE registration_reference = 'typereg-a'`); err != nil {
			t.Fatalf("mark view stale: %v", err)
		}
		before := f6fSnapshot(t, f.st)
		decodeF2fProblem(t, f.decide(f6eManagerA(), proposed.Reference,
			`{"decision":"approve"}`), http.StatusConflict, "/registration_reference",
			string(domain.ReasonRegistrationViewNotReady))
		assertF6fUnchanged(t, f.st, before)
	})
	t.Run("approval refuses a non-clock revision change", func(t *testing.T) {
		t.Parallel()
		f := newF6fFixture(t)
		f.seedEscalatedWithPostedPrior()
		proposed := f.proposeDeemed()
		if _, err := f.st.Exec(t.Context(),
			`UPDATE obligation SET revision = revision + 1 WHERE reference = 'ob-jan'`); err != nil {
			t.Fatalf("bump obligation revision: %v", err)
		}
		before := f6fSnapshot(t, f.st)
		decodeF2fProblem(t, f.decide(f6eManagerA(), proposed.Reference,
			`{"decision":"approve"}`), http.StatusConflict, "/obligation",
			string(domain.ReasonRequestChanged))
		assertF6fUnchanged(t, f.st, before)
	})
	t.Run("approval fails cleanly without a return definition", func(t *testing.T) {
		t.Parallel()
		f := newF6fFixture(t)
		f.seedEscalatedWithPostedPrior()
		proposed := f.proposeDeemed()
		filtered := f.pack.Filing.Definitions[:0]
		for _, definition := range f.pack.Filing.Definitions {
			if definition.ReturnType != "vat_monthly" {
				filtered = append(filtered, definition)
			}
		}
		f.pack.Filing.Definitions = filtered
		before := f6fSnapshot(t, f.st)
		rec := f.decide(f6eManagerA(), proposed.Reference, `{"decision":"approve"}`)
		if rec.Code != http.StatusInternalServerError {
			t.Fatalf("approval without definition = %d body=%s, want 500",
				rec.Code, rec.Body.String())
		}
		assertF6fUnchanged(t, f.st, before)
	})
}

func TestF6fApprovalSurvivesClockEscalation(t *testing.T) {
	t.Parallel()
	f := newF6fFixture(t)
	insertFilingView(t, f.st, "typereg-a", "000000001", "principal-owner", "A", "vat")
	insertFilingObligation(t, f.st, f1eObligation{
		ref: "ob-jan", registration: "typereg-a", returnType: "vat_monthly",
		periodStart: "2027-01-01", opensOn: "2027-02-01",
		statutory: "2027-02-20", effective: "2027-02-20", state: filing.ObligationOverdue,
	})
	proposed := f.createDeemed(map[string]any{
		"obligation": "ob-jan", "amount": f6fAmount50000,
		"basis": filing.DeemedBasisManualEstimate, "reason": "Estimate",
		"fields": map[string]any{
			"box_01_std_sales": "500000.00", "box_02_output_vat": "50000.00",
			"box_03_input_vat": "0.00", "box_04_import_vat": "0.00",
		},
	})
	proposed = f.submitDeemed(proposed.Reference)
	if proposed.State != filing.RequestStateProposed {
		t.Fatalf("proposed overdue deemed assessment = %+v", proposed)
	}
	if _, err := f.st.Exec(t.Context(),
		`UPDATE obligation SET state = 'escalated', revision = revision + 1
		 WHERE reference = 'ob-jan'`); err != nil {
		t.Fatalf("escalate obligation: %v", err)
	}
	insertFilingHistory(t, f.st, f1eHistory{
		obligation: "ob-jan", sequence: 2, from: "overdue", to: "escalated",
		cause: "escalated", actor: "filing_scheduler", recorded: f6eDay,
	})
	// The manual estimate has no consistent fields, so only the request move is
	// asserted here; the approval must not refuse the clock-driven escalation.
	rec := f.decide(f6eManagerA(), proposed.Reference, `{"decision":"approve"}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("approval after clock escalation = %d body=%s", rec.Code, rec.Body.String())
	}
	var state string
	if err := f.st.QueryRow(t.Context(),
		`SELECT state FROM request WHERE reference = $1`, proposed.Reference).
		Scan(&state); err != nil || state != filing.RequestStateApproved {
		t.Fatalf("request after approval = %q, %v", state, err)
	}
	assertF6fObligationStillEscalated(t, f.st, 2)
}
