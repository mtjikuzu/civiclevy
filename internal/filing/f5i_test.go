package filing_test

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/mtjikuzu/civiclevy/internal/auth"
	"github.com/mtjikuzu/civiclevy/internal/domain"
	"github.com/mtjikuzu/civiclevy/internal/filing"
	"github.com/mtjikuzu/civiclevy/internal/store"
)

const (
	f5iSourcePeriod = "2026-07-01"
	f5iTargetPeriod = "2026-06-01"
	f5iReason       = "The return belongs to the previous period"
)

func f5iPath(returnRef string) string {
	return "/api/v1/returns/" + returnRef + "/reattribution-requests"
}

func f5iFixture(t *testing.T) (f5fFixture, string, string) {
	t.Helper()
	f := newF5fFixture(t)
	f1iSeedRegistration(t, f.filing, f1sRegistration)
	insertFilingObligation(t, f.filing, f1eObligation{
		ref: "ob-jul", registration: f1sRegistration, periodStart: f5iSourcePeriod,
		opensOn: "2026-07-01", statutory: "2027-01-20", effective: "2027-02-20",
		state: "open",
	})
	insertFilingObligation(t, f.filing, f1eObligation{
		ref: "ob-jun", registration: f1sRegistration, periodStart: f5iTargetPeriod,
		opensOn: "2026-06-01", statutory: "2027-01-20", effective: "2027-02-20",
		state: "open",
	})
	opened := f1iOpenReturn(t, f.returns, "ob-jul")
	f1sSaveDraft(t, f.returns, opened.Reference, f2jFields42500)
	f1lDecodeVersion(t, f1lSubmit(t, f.returns, f1eOwner1(), opened.Reference,
		`{}`, "f5i-v1"), http.StatusCreated)
	handoffOne := f2jPostFirstVersion(t, f.accounting, f.filing, f.receiver, f.inbox)
	return f, opened.Reference, handoffOne
}

func f5iBody(target, reason string) string {
	body, _ := json.Marshal(map[string]string{
		"target_obligation": target, "reason": reason,
	})
	return string(body)
}

func f5iPropose(t *testing.T, f f5fFixture, returnRef string) filing.RequestView {
	t.Helper()
	rec := f2fCall(t, f.requests, f2gMakerA(), http.MethodPost,
		f5iPath(returnRef), f5iBody("ob-jun", f5iReason))
	return decodeF2fView(t, rec, http.StatusCreated)
}

func f5iApproveRaw(t *testing.T, f f5fFixture, requestRef string) *httptest.ResponseRecorder {
	t.Helper()
	return f2fCall(t, f.requests, f1eCheckerA(), http.MethodPost,
		"/api/v1/filing-requests/"+requestRef+"/decision",
		`{"decision":"approve","revision":1}`)
}

func f5iHandoffRaws(t *testing.T, st *store.Store) [][]byte {
	t.Helper()
	rows, err := st.Query(t.Context(),
		`SELECT data FROM outbox WHERE event_type = $1 ORDER BY id`,
		filing.EventType(filing.ActionLiabilityHandoffRequested))
	if err != nil {
		t.Fatalf("read handoff outbox events: %v", err)
	}
	defer rows.Close()
	var out [][]byte
	for rows.Next() {
		var raw []byte
		if err := rows.Scan(&raw); err != nil {
			t.Fatalf("scan handoff outbox event: %v", err)
		}
		out = append(out, raw)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("iterate handoff outbox events: %v", err)
	}
	return out
}

func f5iDecodeHandoff(t *testing.T, raw []byte) filing.LiabilityHandoffRequested {
	t.Helper()
	payload, err := filing.ReadLiabilityHandoffRequested(raw)
	if err != nil {
		t.Fatalf("decode handoff event: %v; body=%s", err, raw)
	}
	return payload
}

type f5iVersion struct {
	kind           string
	state          string
	priorVersion   int
	channel        string
	definition     string
	defVersion     int
	content        string
	digest         string
	nilReturn      bool
	reason         string
	submittedBy    string
	onBehalfOf     string
	filedAt        time.Time
	filedOn        string
	acknowledged   string
	revision       int
	receiptRevoked bool
}

func f5iReadVersion(t *testing.T, st *store.Store, returnRef string) f5iVersion {
	t.Helper()
	var got f5iVersion
	var revoked *time.Time
	err := st.QueryRow(t.Context(),
		`SELECT v.kind, v.state, v.prior_version, v.channel, v.definition_code,
		        v.definition_version, v.content::text, v.content_digest, v.nil, v.reason,
		        v.submitted_by, v.on_behalf_of, v.filed_at, v.filed_on,
		        v.acknowledged_warnings::text, v.revision, rc.revoked_at
		 FROM return_version v
		 LEFT JOIN filing_receipt rc
		   ON rc."return" = v."return" AND rc.version_no = v.version_no
		 WHERE v."return" = $1 AND v.version_no = 1`,
		returnRef).Scan(
		&got.kind, &got.state, &got.priorVersion, &got.channel, &got.definition,
		&got.defVersion, &got.content, &got.digest, &got.nilReturn, &got.reason,
		&got.submittedBy, &got.onBehalfOf, &got.filedAt, &got.filedOn,
		&got.acknowledged, &got.revision, &revoked)
	if err != nil {
		t.Fatalf("read version %s/v1: %v", returnRef, err)
	}
	got.filedAt = got.filedAt.UTC()
	got.receiptRevoked = revoked != nil
	return got
}

func (v f5iVersion) contentFacts() f5iVersion {
	v.receiptRevoked = false
	return v
}

func f5iSnapshot(t *testing.T, st *store.Store) string {
	t.Helper()
	var snapshot string
	if err := st.QueryRow(t.Context(), `SELECT
		COALESCE((SELECT string_agg(to_jsonb(rv)::text, ',' ORDER BY rv.registration_reference)
		          FROM registration_view rv), '') || '|' ||
		COALESCE((SELECT string_agg(to_jsonb(o)::text, ',' ORDER BY o.reference)
		          FROM obligation o), '') || '|' ||
		COALESCE((SELECT string_agg(to_jsonb(oh)::text, ',' ORDER BY oh.id)
		          FROM obligation_history oh), '') || '|' ||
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
		COALESCE((SELECT string_agg(to_jsonb(vh)::text, ',' ORDER BY vh.id)
		          FROM return_version_history vh), '') || '|' ||
		COALESCE((SELECT string_agg(to_jsonb(s)::text, ',' ORDER BY s."return", s.sequence)
		          FROM return_standing s), '') || '|' ||
		COALESCE((SELECT string_agg(to_jsonb(a)::text, ',' ORDER BY a."return", a.version_no)
		          FROM assessment a), '') || '|' ||
		COALESCE((SELECT string_agg(to_jsonb(h)::text, ',' ORDER BY h.reference)
		          FROM liability_handoff h), '') || '|' ||
		COALESCE((SELECT string_agg(to_jsonb(e)::text, ',' ORDER BY e.handoff, e.sequence)
		          FROM liability_handoff_entry e), '') || '|' ||
		COALESCE((SELECT string_agg(to_jsonb(rc)::text, ',' ORDER BY rc.reference)
		          FROM filing_receipt rc), '') || '|' ||
		COALESCE((SELECT string_agg(ob.event_id || ':' || ob.event_type, ',' ORDER BY ob.event_id)
		          FROM outbox ob), '')`).Scan(&snapshot); err != nil {
		t.Fatalf("read F5i snapshot: %v", err)
	}
	return snapshot
}

func f5iAssertAssignments(t *testing.T, f f5fFixture, sourceRef, sourceHandoff, targetRef string) {
	t.Helper()
	events := f5iHandoffRaws(t, f.filing)
	if len(events) != 3 {
		t.Fatalf("handoff events = %d, want 3", len(events))
	}
	cancelRaw, targetRaw := events[1], events[2]
	cancel := f5iDecodeHandoff(t, cancelRaw)
	target := f5iDecodeHandoff(t, targetRaw)
	if cancel.Cause != filing.HandoffCauseCancel ||
		cancel.ReturnReference != sourceRef ||
		len(cancel.Entries) != 1 ||
		cancel.Entries[0].Kind != filing.HandoffEntryReverse ||
		cancel.Entries[0].BusinessReference != sourceRef+f2jV1ReverseRef ||
		cancel.Entries[0].VersionNo != 1 ||
		cancel.Entries[0].Reverses != sourceRef+f2jV1PostRef {
		t.Fatalf("cancel handoff = %+v", cancel)
	}
	if target.Cause != filing.HandoffCauseFirstPosting ||
		target.ReturnReference != targetRef ||
		target.PeriodStart != f5iTargetPeriod || target.PeriodEnd != "2026-07-01" ||
		target.FiledAt != f1iInstant.UTC() || target.FiledOn != "2027-01-05" ||
		target.FirstFiledOn != "2027-01-05" ||
		len(target.Entries) != 1 ||
		target.Entries[0].Kind != filing.HandoffEntryPost ||
		target.Entries[0].BusinessReference != targetRef+f2jV1PostRef ||
		target.Entries[0].Amount != f2jAmount42500 {
		t.Fatalf("target handoff = %+v", target)
	}
	replyCancel, err := f.receiver.Apply(t.Context(), filing.Source, cancelRaw)
	if err != nil || replyCancel.Outcome != "acknowledged" ||
		replyCancel.JournalReference != "JRN-000002" {
		t.Fatalf("cancel delivery = %+v, %v", replyCancel, err)
	}
	replyTarget, err := f.receiver.Apply(t.Context(), filing.Source, targetRaw)
	if err != nil || replyTarget.Outcome != "acknowledged" ||
		replyTarget.JournalReference != "JRN-000003" {
		t.Fatalf("target delivery = %+v, %v", replyTarget, err)
	}
	f2jAcknowledge(t, f.inbox, "f5i-ack-cancel", replyCancel)
	f2jAcknowledge(t, f.inbox, "f5i-ack-target", replyTarget)
	wantRows := strings.Join([]string{
		"post|" + sourceRef + f2jV1PostRef + "|" + sourceHandoff + "|" +
			sourceRef + "|1|" + f2jAmount42500 + "|" + f2jCurrency + "|",
		"reverse|" + sourceRef + f2jV1ReverseRef + "|" + cancel.HandoffReference + "|" +
			sourceRef + "|1|" + f2jAmount42500 + "|" + f2jCurrency + "|" +
			sourceRef + f2jV1PostRef,
		"post|" + targetRef + f2jV1PostRef + "|" + target.HandoffReference + "|" +
			targetRef + "|1|" + f2jAmount42500 + "|" + f2jCurrency + "|",
	}, "\n")
	if got := f2jJournalRows(t, f.accounting); got != wantRows {
		t.Fatalf("journal after reattribution = %s, want %s", got, wantRows)
	}
	if got := f2jJournalNet(t, f.accounting, sourceRef); got != f5fAmountZero {
		t.Fatalf("source journal net = %s, want %s", got, f5fAmountZero)
	}
	if got := f2jJournalNet(t, f.accounting, targetRef); got != f2jAmount42500 {
		t.Fatalf("target journal net = %s, want %s", got, f2jAmount42500)
	}
}

func TestF5iApprovedReattributionMovesCopyAndPostsTarget(t *testing.T) {
	t.Parallel()
	f, sourceRef, sourceHandoff := f5iFixture(t)
	sourceBefore := f5iReadVersion(t, f.filing, sourceRef)
	request := f5iPropose(t, f, sourceRef)
	if request.Kind != filing.RequestKindReattribution ||
		request.SubjectKind != filing.RequestSubjectReturn ||
		request.SubjectReference != sourceRef ||
		request.State != filing.RequestStateProposed ||
		request.ProposedBy != "principal-maker-a" || request.Office != "A" ||
		request.Reason != f5iReason || request.Revision != 1 ||
		len(request.History) != 1 {
		t.Fatalf("proposed reattribution = %+v", request)
	}
	if got := f5fStandingPointer(t, f.filing, sourceRef); got != 1 {
		t.Fatalf("source standing after proposal = %d, want 1", got)
	}
	if got := f2jCount(t, f.filing,
		`SELECT count(*) FROM tax_return WHERE obligation = 'ob-jun'`); got != 0 {
		t.Fatalf("target returns after proposal = %d, want 0", got)
	}

	approved := decodeF2fView(t, f5iApproveRaw(t, f, request.Reference), http.StatusOK)
	if approved.State != filing.RequestStateApproved || approved.Revision != 2 {
		t.Fatalf("approved reattribution = %+v", approved)
	}
	if got := f5fStandingPointer(t, f.filing, sourceRef); got != 0 {
		t.Fatalf("source standing after approval = %d, want 0", got)
	}
	sourceAfter := f5iReadVersion(t, f.filing, sourceRef)
	if sourceAfter.contentFacts() != sourceBefore.contentFacts() {
		t.Fatalf("source version changed after reattribution:\nbefore=%+v\nafter=%+v",
			sourceBefore, sourceAfter)
	}
	if !sourceAfter.receiptRevoked {
		t.Fatal("source receipt is not marked revoked after approval")
	}
	f5iAssertSourceObligationReturnedToClock(t, f, "ob-jul")
	targetRef := f5iAssertTargetFiledAndCopy(t, f, sourceBefore)
	f5iAssertAssignments(t, f, sourceRef, sourceHandoff, targetRef)
	if got := f5iReadVersion(t, f.filing, targetRef); got.state != filing.ReturnStatePosted {
		t.Fatalf("target copy state after acknowledgement = %q, want posted", got.state)
	}
	f5iAssertExactEvents(t, f)
}

func f5iAssertSourceObligationReturnedToClock(t *testing.T, f f5fFixture, ref string) {
	t.Helper()
	var state, filedReturn, firstFiledOn string
	if err := f.filing.QueryRow(t.Context(),
		`SELECT state, filed_return, first_filed_on FROM obligation WHERE reference = $1`,
		ref).Scan(&state, &filedReturn, &firstFiledOn); err != nil {
		t.Fatalf("read source obligation: %v", err)
	}
	if state != "open" || filedReturn != "" || firstFiledOn != "" {
		t.Fatalf("source obligation after reattribution = state %s filed_return %q first_filed_on %q",
			state, filedReturn, firstFiledOn)
	}
}

func f5iAssertTargetFiledAndCopy(t *testing.T, f f5fFixture,
	source f5iVersion,
) string {
	t.Helper()
	var targetRef, state, filedReturn, firstFiledOn string
	var standing, latest int
	if err := f.filing.QueryRow(t.Context(),
		`SELECT tr.reference, tr.standing_version, tr.latest_version_no,
		        o.state, o.filed_return, o.first_filed_on
		 FROM tax_return tr JOIN obligation o ON o.reference = tr.obligation
		 WHERE tr.obligation = 'ob-jun'`).
		Scan(&targetRef, &standing, &latest, &state, &filedReturn, &firstFiledOn); err != nil {
		t.Fatalf("read target return and obligation: %v", err)
	}
	if standing != 1 || latest != 1 {
		t.Fatalf("target return counters = standing %d latest %d, want 1/1",
			standing, latest)
	}
	if state != "filed" || filedReturn != targetRef ||
		firstFiledOn != source.filedOn {
		t.Fatalf("target obligation = state %s filed_return %q first_filed_on %q, want filed/%s/%s",
			state, filedReturn, firstFiledOn, targetRef, source.filedOn)
	}
	copyVersion := f5iReadVersion(t, f.filing, targetRef)
	if copyVersion.kind != filing.ReturnKindCopy ||
		copyVersion.state != filing.ReturnStateHandedOver ||
		copyVersion.priorVersion != 0 ||
		copyVersion.channel != source.channel ||
		copyVersion.definition != source.definition ||
		copyVersion.defVersion != source.defVersion ||
		copyVersion.content != source.content ||
		copyVersion.digest != source.digest ||
		copyVersion.nilReturn != source.nilReturn ||
		!copyVersion.filedAt.Equal(source.filedAt) ||
		copyVersion.filedOn != source.filedOn {
		t.Fatalf("target copy = %+v, want same content and filing day as source %+v",
			copyVersion, source)
	}
	if copyVersion.reason != f5iReason {
		t.Fatalf("target copy reason = %q, want %q", copyVersion.reason, f5iReason)
	}
	return targetRef
}

func f5iAssertExactEvents(t *testing.T, f f5fFixture) {
	t.Helper()
	counts := map[string]int64{
		filing.ActionReturnCancelled:           1,
		filing.ActionFilingCancellationNotice:  1,
		filing.ActionReturnAssessed:            2,
		filing.ActionReturnSubmitted:           1,
		filing.ActionLiabilityHandoffRequested: 3,
		filing.ActionLiabilityPosted:           2,
		filing.ActionFilingAssessmentNotice:    2,
	}
	for action, want := range counts {
		if got := f5fEventCount(t, f.filing, action); got != want {
			t.Fatalf("%s events = %d, want %d", action, got, want)
		}
	}
}

func f5iSeedRefusalScenario(t *testing.T, f f5fFixture) {
	t.Helper()
	insertFilingView(t, f.filing, "typereg-other", "000000002", "principal-other", "A", "vat")
	insertFilingObligation(t, f.filing, f1eObligation{
		ref: "ob-other", registration: "typereg-other", periodStart: f5iTargetPeriod,
		opensOn: "2026-06-01", statutory: "2027-01-20", effective: "2027-02-20",
		state: "open",
	})
	insertFilingObligation(t, f.filing, f1eObligation{
		ref: "ob-other-type", registration: f1sRegistration,
		returnType: "income_annual", periodStart: "2026-04-01",
		opensOn: "2026-04-01", statutory: "2027-01-20", effective: "2027-02-20",
		state: "open",
	})
	insertFilingObligation(t, f.filing, f1eObligation{
		ref: "ob-jun-draft", registration: f1sRegistration, periodStart: "2026-02-01",
		opensOn: "2026-02-01", statutory: "2027-01-20", effective: "2027-02-20",
		state: "open",
	})
	f1iOpenReturn(t, f.returns, "ob-jun-draft")
	insertFilingObligation(t, f.filing, f1eObligation{
		ref: "ob-scheduled", registration: f1sRegistration, periodStart: "2026-03-01",
		opensOn: "2027-03-01", statutory: "2027-04-20", effective: "2027-04-20",
		state: "scheduled",
	})
	insertFilingObligation(t, f.filing, f1eObligation{
		ref: "ob-cancelled", registration: f1sRegistration, periodStart: "2026-01-01",
		opensOn: "2026-01-01", statutory: "2027-01-20", effective: "2027-02-20",
		state: "cancelled",
	})
	target := f1iOpenReturn(t, f.returns, "ob-jun")
	f1sSaveDraft(t, f.returns, target.Reference, f2jFields38000)
	f1lDecodeVersion(t, f1lSubmit(t, f.returns, f1eOwner1(), target.Reference,
		`{}`, "f5i-target"), http.StatusCreated)
}

func TestF5iReattributionProposalRefusesBadTargetAndAuthorization(t *testing.T) {
	t.Parallel()
	f, sourceRef, _ := f5iFixture(t)
	f5iSeedRefusalScenario(t, f)
	before := f5iSnapshot(t, f.filing)
	for _, tc := range []struct {
		name    string
		actor   auth.Principal
		target  string
		method  string
		body    string
		status  int
		pointer string
		reason  string
	}{
		{"applicant", f1eOwner1(), f5iPath(sourceRef), http.MethodPost,
			f5iBody("ob-jun", f5iReason), http.StatusForbidden, "/roles",
			string(domain.ReasonRoleMissing)},
		{"checker", f1eCheckerA(), f5iPath(sourceRef), http.MethodPost,
			f5iBody("ob-jun", f5iReason), http.StatusForbidden, "/roles",
			string(domain.ReasonRoleMissing)},
		{"other office", f5eMakerB(), f5iPath(sourceRef), http.MethodPost,
			f5iBody("ob-jun", f5iReason), http.StatusForbidden, "/office",
			string(domain.ReasonOfficeScope)},
		{"absent reason", f2gMakerA(), f5iPath(sourceRef), http.MethodPost,
			`{"target_obligation":"ob-jun"}`, http.StatusUnprocessableEntity, "/reason",
			"reason_required"},
		{"blank reason", f2gMakerA(), f5iPath(sourceRef), http.MethodPost,
			`{"target_obligation":"ob-jun","reason":"   "}`,
			http.StatusUnprocessableEntity, "/reason", "reason_required"},
		{"long reason", f2gMakerA(), f5iPath(sourceRef), http.MethodPost,
			f5iBody("ob-jun", strings.Repeat("x", 501)),
			http.StatusUnprocessableEntity, "/reason", "too_long"},
		{"absent target", f2gMakerA(), f5iPath(sourceRef), http.MethodPost,
			`{"reason":"Move it"}`, http.StatusUnprocessableEntity,
			"/target_obligation", "required"},
		{"unknown return", f2gMakerA(), f5iPath("return-missing"), http.MethodPost,
			f5iBody("ob-jun", f5iReason), http.StatusNotFound, "", ""},
		{"malformed body", f2gMakerA(), f5iPath(sourceRef), http.MethodPost,
			`{`, http.StatusBadRequest, "", ""},
		{"wrong method", f2gMakerA(), f5iPath(sourceRef), http.MethodGet,
			"", http.StatusMethodNotAllowed, "", ""},
		{"missing target", f2gMakerA(), f5iPath(sourceRef), http.MethodPost,
			f5iBody("ob-missing", f5iReason), http.StatusConflict, "/target_obligation",
			string(domain.ReasonTargetObligationMissing)},
		{"another taxpayer", f2gMakerA(), f5iPath(sourceRef), http.MethodPost,
			f5iBody("ob-other", f5iReason), http.StatusConflict, "/target_obligation",
			string(domain.ReasonTargetNotSameTaxpayer)},
		{"different return type", f2gMakerA(), f5iPath(sourceRef), http.MethodPost,
			f5iBody("ob-other-type", f5iReason), http.StatusConflict,
			"/target_obligation", string(domain.ReasonTargetObligationMissing)},
		{"target already has a return", f2gMakerA(), f5iPath(sourceRef), http.MethodPost,
			f5iBody("ob-jun", f5iReason), http.StatusConflict, "/target_obligation",
			string(domain.ReasonReturnAlreadyFiled)},
		{"target has a draft return", f2gMakerA(), f5iPath(sourceRef), http.MethodPost,
			f5iBody("ob-jun-draft", f5iReason), http.StatusConflict, "/target_obligation",
			string(domain.ReasonReturnAlreadyFiled)},
		{"target not open", f2gMakerA(), f5iPath(sourceRef), http.MethodPost,
			f5iBody("ob-scheduled", f5iReason), http.StatusConflict, "/target_obligation",
			string(domain.ReasonObligationNotOpen)},
		{"target cancelled", f2gMakerA(), f5iPath(sourceRef), http.MethodPost,
			f5iBody("ob-cancelled", f5iReason), http.StatusConflict, "/target_obligation",
			string(domain.ReasonTargetObligationMissing)},
	} {
		rec := f2fCall(t, f.requests, tc.actor, tc.method, tc.target, tc.body)
		if tc.status == http.StatusMethodNotAllowed {
			if rec.Code != tc.status || rec.Header().Get("Allow") != http.MethodPost {
				t.Fatalf("%s: status = %d allow=%q", tc.name, rec.Code,
					rec.Header().Get("Allow"))
			}
		} else {
			decodeF2fProblem(t, rec, tc.status, tc.pointer, tc.reason)
		}
		f5iAssertSnapshotUnchanged(t, f.filing, before, tc.name)
	}
	f5iAssertVersionInFlightRefusal(t, f, sourceRef)
}

func f5iAssertVersionInFlightRefusal(t *testing.T, f f5fFixture, sourceRef string) {
	t.Helper()
	f5fInsertInFlightVersion(t, f.filing, sourceRef)
	before := f5iSnapshot(t, f.filing)
	rec := f2fCall(t, f.requests, f2gMakerA(), http.MethodPost,
		f5iPath(sourceRef), f5iBody("ob-jun", f5iReason))
	decodeF2fProblem(t, rec, http.StatusConflict, "/version",
		string(domain.ReasonVersionInFlight))
	f5iAssertSnapshotUnchanged(t, f.filing, before, "version in flight")
}

func f5iAssertSnapshotUnchanged(t *testing.T, st *store.Store, before, label string) {
	t.Helper()
	if after := f5iSnapshot(t, st); after != before {
		t.Fatalf("%s: refusal changed stored state:\nbefore=%s\nafter=%s",
			label, before, after)
	}
}

func TestF5iProposalRefusesStaleSourceOrTargetView(t *testing.T) {
	t.Parallel()
	f, sourceRef, _ := f5iFixture(t)
	insertFilingView(t, f.filing, "typereg-target", "000000001", "principal-owner", "A", "vat")
	insertFilingObligation(t, f.filing, f1eObligation{
		ref: "ob-target-view", registration: "typereg-target",
		periodStart: f5iTargetPeriod, opensOn: "2026-06-01",
		statutory: "2027-01-20", effective: "2027-02-20", state: "open",
	})
	if _, err := f.filing.Exec(t.Context(),
		`UPDATE registration_view SET view_state = $2 WHERE registration_reference = $1`,
		"typereg-target", filing.ViewStale); err != nil {
		t.Fatalf("mark target view stale: %v", err)
	}
	before := f5iSnapshot(t, f.filing)
	rec := f2fCall(t, f.requests, f2gMakerA(), http.MethodPost, f5iPath(sourceRef),
		f5iBody("ob-target-view", f5iReason))
	decodeF2fProblem(t, rec, http.StatusConflict, "/registration_reference",
		string(domain.ReasonRegistrationViewNotReady))
	f5iAssertSnapshotUnchanged(t, f.filing, before, "stale target view")

	if _, err := f.filing.Exec(t.Context(),
		`UPDATE registration_view SET view_state = $2 WHERE registration_reference = $1`,
		f1sRegistration, filing.ViewStale); err != nil {
		t.Fatalf("mark source view stale: %v", err)
	}
	before = f5iSnapshot(t, f.filing)
	rec = f2fCall(t, f.requests, f2gMakerA(), http.MethodPost, f5iPath(sourceRef),
		f5iBody("ob-jun", f5iReason))
	decodeF2fProblem(t, rec, http.StatusConflict, "/registration_reference",
		string(domain.ReasonRegistrationViewNotReady))
	f5iAssertSnapshotUnchanged(t, f.filing, before, "stale source view")
}

func TestF5iSecondReattributionWhileOpenIsRefused(t *testing.T) {
	t.Parallel()
	f, sourceRef, _ := f5iFixture(t)
	first := f5iPropose(t, f, sourceRef)
	before := f5iSnapshot(t, f.filing)
	rec := f2fCall(t, f.requests, f2gMakerA(), http.MethodPost,
		f5iPath(sourceRef), f5iBody("ob-jun", "A second request"))
	decodeF2fProblem(t, rec, http.StatusConflict, "/return",
		string(domain.ReasonRequestAlreadyOpen))
	f5iAssertSnapshotUnchanged(t, f.filing, before, "second open request")
	if got := f2jCount(t, f.filing,
		`SELECT count(*) FROM request WHERE reference = $1`, first.Reference); got != 1 {
		t.Fatalf("first reattribution request rows = %d, want 1", got)
	}
}

func TestF5iApprovalRefusesChangedTargetSourceAndProposer(t *testing.T) {
	t.Parallel()
	t.Run("target becomes filed after proposal", func(t *testing.T) {
		t.Parallel()
		f, sourceRef, _ := f5iFixture(t)
		request := f5iPropose(t, f, sourceRef)
		before := f5iSnapshot(t, f.filing)
		rec := f2fCall(t, f.requests, f2gMakerA(), http.MethodPost,
			"/api/v1/filing-requests/"+request.Reference+"/decision",
			`{"decision":"approve","revision":1}`)
		decodeF2fProblem(t, rec, http.StatusForbidden, "/decider",
			string(domain.ReasonSeparationOfDuties))
		f5iAssertSnapshotUnchanged(t, f.filing, before, "maker approval")

		target := f1iOpenReturn(t, f.returns, "ob-jun")
		f1sSaveDraft(t, f.returns, target.Reference, f2jFields38000)
		f1lDecodeVersion(t, f1lSubmit(t, f.returns, f1eOwner1(), target.Reference,
			`{}`, "f5i-target"), http.StatusCreated)
		before = f5iSnapshot(t, f.filing)
		rec = f5iApproveRaw(t, f, request.Reference)
		decodeF2fProblem(t, rec, http.StatusConflict, "/target_obligation",
			string(domain.ReasonReturnAlreadyFiled))
		f5iAssertSnapshotUnchanged(t, f.filing, before, "target filed before approval")
		if got := f5fStandingPointer(t, f.filing, sourceRef); got != 1 {
			t.Fatalf("source standing after refused approval = %d, want 1", got)
		}
	})
	t.Run("source version in flight at approval", func(t *testing.T) {
		t.Parallel()
		f, sourceRef, _ := f5iFixture(t)
		request := f5iPropose(t, f, sourceRef)
		f5fInsertInFlightVersion(t, f.filing, sourceRef)
		before := f5iSnapshot(t, f.filing)
		rec := f5iApproveRaw(t, f, request.Reference)
		decodeF2fProblem(t, rec, http.StatusConflict, "/version",
			string(domain.ReasonVersionInFlight))
		f5iAssertSnapshotUnchanged(t, f.filing, before, "source in flight at approval")
	})
}
