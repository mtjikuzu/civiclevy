package filing_test

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/auth"
	"github.com/mtjikuzu/civiclevy/internal/domain"
	"github.com/mtjikuzu/civiclevy/internal/filing"
)

const f7qWaiverPath = "/api/v1/electronic-filing-waiver-requests"

func f7qBody(tin, returnType, periodStart, reason string) string {
	return `{"tin":"` + tin + `","return_type":"` + returnType +
		`","period_start":"` + periodStart + `","reason":"` + reason + `"}`
}

func f7qValidBody(tin string) string {
	return f7qBody(tin, "vat_monthly", "2026-12-15", "  Counter filing agreed  ")
}

func f7qPost(t *testing.T, f *f2gFixture, actor auth.Principal, body string) filing.RequestView {
	t.Helper()
	rec := f2fCall(t, f.handler, actor, http.MethodPost, f7qWaiverPath, body)
	return decodeF2fView(t, rec, http.StatusCreated)
}

func f7qSnapshot(t *testing.T, f *f2gFixture) string {
	t.Helper()
	var snapshot string
	if err := f.st.QueryRow(t.Context(),
		`SELECT
		   COALESCE((SELECT string_agg(to_jsonb(r)::text, ',' ORDER BY r.reference)
		             FROM request r), '') || '|' ||
		   COALESCE((SELECT string_agg(to_jsonb(h)::text, ',' ORDER BY h.request, h.sequence)
		             FROM request_history h), '') || '|' ||
		   COALESCE((SELECT string_agg(to_jsonb(v)::text, ',' ORDER BY v.id)
		             FROM request_vote v), '') || '|' ||
		   COALESCE((SELECT string_agg(to_jsonb(w)::text, ',' ORDER BY w.request)
		             FROM electronic_filing_waiver w), '') || '|' ||
		   COALESCE((SELECT string_agg(to_jsonb(o)::text, ',' ORDER BY o.reference)
		             FROM obligation o), '') || '|' ||
		   COALESCE((SELECT string_agg(to_jsonb(ob)::text, ',' ORDER BY ob.event_id)
		             FROM outbox ob), '')`).Scan(&snapshot); err != nil {
		t.Fatalf("snapshot filing waiver state: %v", err)
	}
	return snapshot
}

func f7qUnchanged(t *testing.T, f *f2gFixture, before, what string) {
	t.Helper()
	if after := f7qSnapshot(t, f); after != before {
		t.Fatalf("%s changed state:\nbefore=%s\nafter=%s", what, before, after)
	}
}

func f7qSeedClosed(t *testing.T, f *f2gFixture) {
	t.Helper()
	for _, tc := range []struct {
		ref, period, state, filedReturn string
	}{
		{"ob-filed", "2026-11-15", "filed", "return-1"},
		{"ob-cancelled", "2026-10-15", "cancelled", ""},
		{"ob-waived", "2026-09-15", "waived", ""},
	} {
		o := f2fOpenObligation()
		o.ref = tc.ref
		o.periodStart = tc.period
		o.opensOn = "2026-12-01"
		o.statutory = "2026-12-20"
		o.effective = "2026-12-20"
		o.state = tc.state
		o.filedReturn = tc.filedReturn
		insertFilingObligation(t, f.st, o)
	}
}

func f7qSeededFixture(t *testing.T) (*f2gFixture, string) {
	t.Helper()
	f := newF2gFixture(t)
	tin := f5kTIN(t, f.f2fFixture, 1)
	insertFilingView(t, f.st, "typereg-a", tin, "principal-owner", "A", "vat")
	insertFilingObligation(t, f.st, f2fOpenObligation())
	f7qSeedClosed(t, f)
	return f, tin
}

func f7qAssertProposalRefusals(t *testing.T, f *f2gFixture, tin, before string) {
	t.Helper()
	for _, tc := range []struct {
		name            string
		actor           auth.Principal
		body            string
		status          int
		pointer, reason string
	}{
		{"applicant", f1eOwner1(), f7qValidBody(tin), http.StatusForbidden, "/roles", "role_missing"},
		{"checker", f1eCheckerA(), f7qValidBody(tin), http.StatusForbidden, "/roles", "role_missing"},
		{"other office", f5mMakerB(), f7qValidBody(tin), http.StatusForbidden, "/office", "office_scope"},
		{"missing reason", f2gMakerA(), f7qBody(tin, "vat_monthly", "2026-12-15", ""), http.StatusUnprocessableEntity, "/reason", "reason_required"},
		{"blank reason", f2gMakerA(), f7qBody(tin, "vat_monthly", "2026-12-15", "   "), http.StatusUnprocessableEntity, "/reason", "reason_required"},
		{"long reason", f2gMakerA(), f7qBody(tin, "vat_monthly", "2026-12-15", strings.Repeat("x", 501)), http.StatusUnprocessableEntity, "/reason", "too_long"},
		{"missing tin", f2gMakerA(), f7qBody("", "vat_monthly", "2026-12-15", "Reason"), http.StatusUnprocessableEntity, "/tin", "required"},
		{"malformed tin", f2gMakerA(), f7qBody("123", "vat_monthly", "2026-12-15", "Reason"), http.StatusUnprocessableEntity, "/tin", "invalid_tin"},
		{"missing return type", f2gMakerA(), f7qBody(tin, "", "2026-12-15", "Reason"), http.StatusUnprocessableEntity, "/return_type", "required"},
		{"unknown return type", f2gMakerA(), f7qBody(tin, "unknown_form", "2026-12-15", "Reason"), http.StatusUnprocessableEntity, "/return_type", "unknown_code"},
		{"missing period", f2gMakerA(), f7qBody(tin, "vat_monthly", "", "Reason"), http.StatusUnprocessableEntity, "/period_start", "required"},
		{"malformed period", f2gMakerA(), f7qBody(tin, "vat_monthly", "2026-13-01", "Reason"), http.StatusUnprocessableEntity, "/period_start", "invalid_format"},
		{"unpadded period", f2gMakerA(), f7qBody(tin, "vat_monthly", "2026-1-15", "Reason"), http.StatusUnprocessableEntity, "/period_start", "invalid_format"},
		{"missing obligation", f2gMakerA(), f7qBody(tin, "vat_monthly", "2026-08-15", "Reason"), http.StatusNotFound, "", ""},
		{"filed obligation", f2gMakerA(), f7qBody(tin, "vat_monthly", "2026-11-15", "Reason"), http.StatusConflict, "/obligation", string(domain.ReasonObligationAlreadyFiled)},
		{"cancelled obligation", f2gMakerA(), f7qBody(tin, "vat_monthly", "2026-10-15", "Reason"), http.StatusConflict, "/obligation", string(domain.ReasonInvalidState)},
		{"waived obligation", f2gMakerA(), f7qBody(tin, "vat_monthly", "2026-09-15", "Reason"), http.StatusConflict, "/obligation", string(domain.ReasonInvalidState)},
		{"malformed body", f2gMakerA(), "{", http.StatusBadRequest, "", ""},
	} {
		rec := f2fCall(t, f.handler, tc.actor, http.MethodPost, f7qWaiverPath, tc.body)
		decodeF2fProblem(t, rec, tc.status, tc.pointer, tc.reason)
		f7qUnchanged(t, f, before, tc.name)
	}
}

func f7qAssertProposalTransportRefusals(t *testing.T, f *f2gFixture, tin, before string) {
	t.Helper()
	anon := f2fCall(t, f.handler, auth.Principal{}, http.MethodPost, f7qWaiverPath, f7qValidBody(tin))
	decodeF2fProblem(t, anon, http.StatusUnauthorized, "", "")
	f7qUnchanged(t, f, before, "anonymous waiver proposal")

	wrongMethod := f2fCall(t, f.handler, f2gMakerA(), http.MethodGet, f7qWaiverPath, "")
	if wrongMethod.Code != http.StatusMethodNotAllowed || wrongMethod.Header().Get("Allow") != http.MethodPost {
		t.Fatalf("GET waiver requests = %d Allow %q",
			wrongMethod.Code, wrongMethod.Header().Get("Allow"))
	}
	f7qUnchanged(t, f, before, "wrong method waiver proposal")

	combined := f2fCall(t, f.handler, f2gMakerA(), http.MethodPost, f7qWaiverPath, `{}`)
	problem := decodeF2fProblem(t, combined, http.StatusUnprocessableEntity, "", "")
	if len(problem.Errors) != 4 {
		t.Fatalf("combined validation errors = %+v, want 4 issues", problem.Errors)
	}
	f7qUnchanged(t, f, before, "combined validation refusal")

	if _, err := f.st.Exec(t.Context(),
		`UPDATE registration_view SET view_state = $2 WHERE registration_reference = $1`,
		"typereg-a", filing.ViewStale); err != nil {
		t.Fatalf("mark view stale: %v", err)
	}
	staleBefore := f7qSnapshot(t, f)
	stale := f2fCall(t, f.handler, f2gMakerA(), http.MethodPost, f7qWaiverPath, f7qValidBody(tin))
	decodeF2fProblem(t, stale, http.StatusConflict, "/registration_reference",
		string(domain.ReasonRegistrationViewNotReady))
	f7qUnchanged(t, f, staleBefore, "stale view proposal")
	if _, err := f.st.Exec(t.Context(),
		`UPDATE registration_view SET view_state = $2 WHERE registration_reference = $1`,
		"typereg-a", filing.ViewReady); err != nil {
		t.Fatalf("restore view ready: %v", err)
	}
}

func f7qAssertCreatedWaiver(t *testing.T, f *f2gFixture, tin string) filing.RequestView {
	t.Helper()
	created := f7qPost(t, f, f2gMakerA(), f7qValidBody(tin))
	if !strings.HasPrefix(created.Reference, "request-") ||
		created.Kind != "electronic_filing_waiver" || created.SubjectKind != "obligation" ||
		created.SubjectReference != "ob-dec" || created.SubjectRevision != 1 ||
		created.State != "proposed" || created.ProposedBy != "principal-maker-a" ||
		created.Office != "A" || created.Reason != "Counter filing agreed" ||
		created.ReturnType != "vat_monthly" || created.PeriodStart != "2026-12-15" ||
		created.Revision != 1 || len(created.History) != 1 {
		t.Fatalf("created electronic filing waiver = %+v", created)
	}
	assertF2fHistoryRow(t, created.History[0], 1, "", "proposed", "proposed", "principal-maker-a")

	var scheduleRaw, payloadRaw []byte
	if err := f.st.QueryRow(t.Context(),
		`SELECT schedule, payload FROM request WHERE reference = $1`, created.Reference).
		Scan(&scheduleRaw, &payloadRaw); err != nil {
		t.Fatalf("read stored waiver request: %v", err)
	}
	if !strings.Contains(string(scheduleRaw), `"supervisor"`) {
		t.Fatalf("pinned schedule = %s, want supervisor", scheduleRaw)
	}
	var payload filing.ElectronicFilingWaiverPayload
	if err := json.Unmarshal(payloadRaw, &payload); err != nil {
		t.Fatalf("decode waiver payload: %v", err)
	}
	if payload.TIN != tin || payload.ReturnType != "vat_monthly" ||
		payload.PeriodStart != "2026-12-15" {
		t.Fatalf("waiver payload = %+v", payload)
	}
	return created
}

func f7qAssertDecisionRefusals(t *testing.T, f *f2gFixture, decisionPath, before string) {
	t.Helper()
	for _, tc := range []struct {
		name            string
		actor           auth.Principal
		body            string
		status          int
		pointer, reason string
	}{
		{"checker", f1eCheckerA(), `{"decision":"approve"}`, http.StatusForbidden, "/roles", "role_missing"},
		{"proposer", f2gMakerA(), `{"decision":"approve"}`, http.StatusForbidden, "/decider", "separation_of_duties"},
		{"reject without reason", f2gSupervisorA(), `{"decision":"reject"}`, http.StatusUnprocessableEntity, "/reason", "reason_required"},
		{"stale revision", f2gSupervisorA(), `{"decision":"approve","revision":99}`, http.StatusConflict, "/revision", "stale_revision"},
	} {
		rec := f2fCall(t, f.handler, tc.actor, http.MethodPost, decisionPath, tc.body)
		decodeF2fProblem(t, rec, tc.status, tc.pointer, tc.reason)
		f7qUnchanged(t, f, before, tc.name+" waiver decision")
	}
}

func f7qAssertApprovedWaiverStored(t *testing.T, f *f2gFixture, created filing.RequestView,
	tin string,
) {
	t.Helper()
	var requestRef, obligation, registration, taxpayer, returnType, periodStart string
	var approvedAt time.Time
	var usedAt *time.Time
	var usedDocument string
	if err := f.st.QueryRow(t.Context(),
		`SELECT request, obligation, registration_reference, taxpayer_reference,
		        return_type, period_start, approved_at, used_at, used_document
		 FROM electronic_filing_waiver`).
		Scan(&requestRef, &obligation, &registration, &taxpayer, &returnType,
			&periodStart, &approvedAt, &usedAt, &usedDocument); err != nil {
		t.Fatalf("read approved waiver: %v", err)
	}
	if requestRef != created.Reference || obligation != "ob-dec" ||
		registration != "typereg-a" || taxpayer != "taxpayer-"+tin ||
		returnType != "vat_monthly" || periodStart != "2026-12-15" ||
		!approvedAt.Equal(f2fStart) || usedAt != nil || usedDocument != "" {
		t.Fatalf("approved waiver = %s/%s/%s/%s/%s/%s at %s used %v/%q",
			requestRef, obligation, registration, taxpayer, returnType, periodStart,
			approvedAt, usedAt, usedDocument)
	}
	var state string
	var revision, waivers int
	if err := f.st.QueryRow(t.Context(),
		`SELECT o.state, o.revision,
		        (SELECT count(*) FROM electronic_filing_waiver)
		 FROM obligation o WHERE o.reference = 'ob-dec'`).Scan(&state, &revision, &waivers); err != nil {
		t.Fatalf("read obligation after waiver approval: %v", err)
	}
	if state != filing.ObligationOpen || revision != 1 || waivers != 1 {
		t.Fatalf("after approval = state %s revision %d waivers %d, want open/1/1",
			state, revision, waivers)
	}
}

func f7qAssertWaiverConsumedOnce(t *testing.T, f *f2gFixture, created filing.RequestView) {
	t.Helper()
	var consumed bool
	err := f.st.WithTx(t.Context(), func(ctx context.Context, tx pgx.Tx) error {
		var err error
		consumed, err = filing.ConsumeElectronicFilingWaiver(ctx, tx,
			"ob-dec", "vat_monthly", "2026-12-15", "paper-test-1", f2fStart)
		return err
	})
	if err != nil || !consumed {
		t.Fatalf("consume waiver = %v, %v; want true, nil", consumed, err)
	}
	var usedAt *time.Time
	var usedDocument string
	if err := f.st.QueryRow(t.Context(),
		`SELECT used_at, used_document FROM electronic_filing_waiver
		 WHERE request = $1`, created.Reference).Scan(&usedAt, &usedDocument); err != nil {
		t.Fatalf("read consumed waiver: %v", err)
	}
	if usedAt == nil || !usedAt.Equal(f2fStart) || usedDocument != "paper-test-1" {
		t.Fatalf("consumed waiver = %v/%q, want %s/paper-test-1", usedAt, usedDocument, f2fStart)
	}
	afterConsume := f7qSnapshot(t, f)
	err = f.st.WithTx(t.Context(), func(ctx context.Context, tx pgx.Tx) error {
		var err error
		consumed, err = filing.ConsumeElectronicFilingWaiver(ctx, tx,
			"ob-dec", "vat_monthly", "2026-12-15", "paper-test-2", f2fStart)
		return err
	})
	if err != nil || consumed {
		t.Fatalf("second consume waiver = %v, %v; want false, nil", consumed, err)
	}
	f7qUnchanged(t, f, afterConsume, "second waiver consume")
}

func TestF7qCreatesValidatesAndApprovesElectronicFilingWaiver(t *testing.T) {
	t.Parallel()
	f, tin := f7qSeededFixture(t)
	before := f7qSnapshot(t, f)
	f7qAssertProposalRefusals(t, f, tin, before)
	f7qAssertProposalTransportRefusals(t, f, tin, before)

	created := f7qAssertCreatedWaiver(t, f, tin)
	afterProposal := f7qSnapshot(t, f)
	duplicate := f2fCall(t, f.handler, f2gMakerA(), http.MethodPost, f7qWaiverPath, f7qValidBody(tin))
	decodeF2fProblem(t, duplicate, http.StatusConflict, "/obligation",
		string(domain.ReasonRequestAlreadyOpen))
	f7qUnchanged(t, f, afterProposal, "duplicate waiver request")

	decisionPath := "/api/v1/filing-requests/" + created.Reference + "/decision"
	f7qAssertDecisionRefusals(t, f, decisionPath, afterProposal)
	approved := decodeF2fView(t, f2fCall(t, f.handler, f2gSupervisorA(), http.MethodPost,
		decisionPath, `{"decision":"approve","revision":1}`), http.StatusOK)
	if approved.State != "approved" || approved.Revision != 2 || len(approved.History) != 2 {
		t.Fatalf("approved waiver request = %+v", approved)
	}
	assertF2fHistoryRow(t, approved.History[1], 2, "proposed", "approved", "approved",
		"principal-supervisor-a")
	f7qAssertApprovedWaiverStored(t, f, created, tin)
	f7qAssertWaiverConsumedOnce(t, f, created)
}

func TestF7qRejectsAndDetectsChangedSubject(t *testing.T) {
	t.Parallel()
	f := newF2gFixture(t)
	tin := f5kTIN(t, f.f2fFixture, 1)
	insertFilingView(t, f.st, "typereg-a", tin, "principal-owner", "A", "vat")
	insertFilingObligation(t, f.st, f2fOpenObligation())
	created := f7qPost(t, f, f2gMakerA(), f7qValidBody(tin))
	decisionPath := "/api/v1/filing-requests/" + created.Reference + "/decision"
	rejected := decodeF2fView(t, f2fCall(t, f.handler, f2gSupervisorA(), http.MethodPost,
		decisionPath, `{"decision":"reject","reason":"Not justified"}`), http.StatusOK)
	if rejected.State != "rejected" || rejected.Revision != 2 || len(rejected.History) != 2 {
		t.Fatalf("rejected waiver request = %+v", rejected)
	}
	assertF2fHistoryRow(t, rejected.History[1], 2, "proposed", "rejected", "rejected",
		"principal-supervisor-a")
	var count int
	if err := f.st.QueryRow(t.Context(),
		`SELECT count(*) FROM electronic_filing_waiver`).Scan(&count); err != nil {
		t.Fatalf("count waivers after rejection: %v", err)
	}
	if count != 0 {
		t.Fatalf("waivers after rejection = %d, want 0", count)
	}

	second := f7qPost(t, f, f2gMakerA(), f7qValidBody(tin))
	approved := decodeF2fView(t, f2fCall(t, f.handler, f2gSupervisorA(), http.MethodPost,
		"/api/v1/filing-requests/"+second.Reference+"/decision",
		`{"decision":"approve"}`), http.StatusOK)
	if approved.State != "approved" || approved.Revision != 2 {
		t.Fatalf("approved second waiver request = %+v", approved)
	}

	jan := f2fOpenObligation()
	jan.ref = "ob-jan"
	jan.periodStart = "2027-01-15"
	jan.opensOn = "2027-02-01"
	jan.statutory = "2027-02-20"
	jan.effective = "2027-02-20"
	insertFilingObligation(t, f.st, jan)
	janBody := f7qBody(tin, "vat_monthly", "2027-01-15", "January period")
	third := f7qPost(t, f, f2gMakerA(), janBody)
	if _, err := f.st.Exec(t.Context(),
		`UPDATE obligation SET state = 'filed', filed_return = 'return-jan',
		        revision = revision + 1 WHERE reference = 'ob-jan'`); err != nil {
		t.Fatalf("change waiver subject: %v", err)
	}
	changedBefore := f7qSnapshot(t, f)
	changed := f2fCall(t, f.handler, f2gSupervisorA(), http.MethodPost,
		"/api/v1/filing-requests/"+third.Reference+"/decision", `{"decision":"approve"}`)
	decodeF2fProblem(t, changed, http.StatusConflict, "/obligation",
		string(domain.ReasonRequestChanged))
	f7qUnchanged(t, f, changedBefore, "approval after subject changed")
	var janWaivers, janVotes int
	if err := f.st.QueryRow(t.Context(),
		`SELECT (SELECT count(*) FROM electronic_filing_waiver WHERE obligation = 'ob-jan'),
		        (SELECT count(*) FROM request_vote WHERE request = $1)`,
		third.Reference).Scan(&janWaivers, &janVotes); err != nil {
		t.Fatalf("read rows after subject change refusal: %v", err)
	}
	if janWaivers != 0 || janVotes != 0 {
		t.Fatalf("after subject change refusal = waivers %d votes %d, want 0/0",
			janWaivers, janVotes)
	}
}
