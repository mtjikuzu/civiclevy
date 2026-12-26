package filing_test

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"

	"github.com/mtjikuzu/civiclevy/internal/domain"
	"github.com/mtjikuzu/civiclevy/internal/filing"
	"github.com/mtjikuzu/civiclevy/internal/store"
)

type f6gFixture struct {
	*f6fFixture
	returns http.Handler
}

func newF6gFixture(t *testing.T) *f6gFixture {
	t.Helper()
	f := newF6fFixture(t)
	return &f6gFixture{
		f6fFixture: f,
		returns:    filing.NewReturnHandler(f.st, f.pack, f.clock, f1oTestOptions()...),
	}
}

func (f *f6gFixture) openActualDraft() filing.ReturnView {
	f.t.Helper()
	opened := f1iOpenReturn(f.t, f.returns, "ob-jan")
	f1iDecodeReturn(f.t, f1iRequest(f.t, f.returns, f1eOwner1(), http.MethodPut,
		f1iDraftPath(opened.Reference), `{"revision":1,"fields":`+f1jCleanDraft+`}`),
		http.StatusOK)
	return opened
}

func (f *f6gFixture) submitActual(ref, key string) *httptest.ResponseRecorder {
	f.t.Helper()
	return f1lSubmit(f.t, f.returns, f1eOwner1(), ref, `{}`, key)
}

func assertF6gAutoRejected(t *testing.T, st *store.Store, ref, fromState string,
	wantRevision, wantSequence int,
) {
	t.Helper()
	var state string
	var revision int
	if err := st.QueryRow(t.Context(),
		`SELECT state, revision FROM request WHERE reference = $1`, ref).
		Scan(&state, &revision); err != nil {
		t.Fatalf("read auto-rejected request %s: %v", ref, err)
	}
	if state != filing.RequestStateAutoRejected || revision != wantRevision {
		t.Fatalf("request after filing = %s rev %d, want auto_rejected rev %d",
			state, revision, wantRevision)
	}
	assertF6gAutoRejectHistory(t, st, ref, fromState, wantSequence)
	if got := f2jCount(t, st,
		`SELECT count(*) FROM return_version WHERE kind = 'deemed'`); got != 0 {
		t.Fatalf("deemed versions after actual return = %d, want 0", got)
	}
}

func assertF6gAutoRejectHistory(t *testing.T, st *store.Store, ref, fromState string,
	wantSequence int,
) {
	t.Helper()
	if got := f2jCount(t, st,
		`SELECT count(*) FROM request_history WHERE request = $1`, ref); got != int64(wantSequence) {
		t.Fatalf("request history rows = %d, want %d", got, wantSequence)
	}
	var sequence int
	var gotFrom, gotTo, cause, actor string
	var recorded time.Time
	if err := st.QueryRow(t.Context(),
		`SELECT sequence, from_state, to_state, cause, actor, recorded_at
		 FROM request_history WHERE request = $1 ORDER BY sequence DESC LIMIT 1`, ref).
		Scan(&sequence, &gotFrom, &gotTo, &cause, &actor, &recorded); err != nil {
		t.Fatalf("read auto-rejection history: %v", err)
	}
	if sequence != wantSequence || gotFrom != fromState ||
		gotTo != filing.RequestStateAutoRejected || cause != "auto_rejected" ||
		actor != "principal-owner" || !recorded.Equal(f6eDay) {
		t.Fatalf("auto-rejection history = seq %d %s->%s cause %s actor %s at %s",
			sequence, gotFrom, gotTo, cause, actor, recorded)
	}
}

func assertF6gActualAssessed(t *testing.T, st *store.Store, returnRef string) {
	t.Helper()
	var versionNo, revision int
	var kind, state string
	if err := st.QueryRow(t.Context(),
		`SELECT version_no, kind, state, revision FROM return_version
		 WHERE "return" = $1 AND version_no = 1`, returnRef).
		Scan(&versionNo, &kind, &state, &revision); err != nil {
		t.Fatalf("read actual version: %v", err)
	}
	if versionNo != 1 || kind != filing.ReturnKindOriginal ||
		state != filing.ReturnStateHandedOver || revision != 3 {
		t.Fatalf("actual version = v%d %s %s rev %d, want original handed_over rev 3",
			versionNo, kind, state, revision)
	}
	var outcome, filedOn string
	var declared, assessed int64
	if err := st.QueryRow(t.Context(),
		`SELECT outcome, declared_tax_due, assessed_tax_due, filed_on
		 FROM assessment WHERE "return" = $1 AND version_no = 1`, returnRef).
		Scan(&outcome, &declared, &assessed, &filedOn); err != nil {
		t.Fatalf("read actual assessment: %v", err)
	}
	if outcome != filing.AssessmentOutcomePassed || declared != 1500000 ||
		assessed != 1500000 || filedOn != "2027-05-22" {
		t.Fatalf("assessment = %s %d/%d %s, want passed 1500000/1500000 2027-05-22",
			outcome, declared, assessed, filedOn)
	}
	var obligationState, filedReturn string
	if err := st.QueryRow(t.Context(),
		`SELECT state, filed_return FROM obligation WHERE reference = 'ob-jan'`).
		Scan(&obligationState, &filedReturn); err != nil {
		t.Fatalf("read filed obligation: %v", err)
	}
	if obligationState != "filed" || filedReturn != returnRef {
		t.Fatalf("obligation after actual filing = %s/%s, want filed/%s",
			obligationState, filedReturn, returnRef)
	}
	assertF6gActualCounts(t, st, returnRef)
}

func assertF6gActualCounts(t *testing.T, st *store.Store, returnRef string) {
	t.Helper()
	if got := f2jCount(t, st,
		`SELECT count(*) FROM tax_return WHERE obligation = 'ob-jan'`); got != 1 {
		t.Fatalf("returns for ob-jan = %d, want 1", got)
	}
	for query, args := range map[string][]any{
		`SELECT count(*) FROM return_version v JOIN tax_return tr
		   ON tr.reference = v."return" WHERE tr.obligation = 'ob-jan'`: nil,
		`SELECT count(*) FROM assessment a JOIN tax_return tr
		   ON tr.reference = a."return" WHERE tr.obligation = 'ob-jan'`: nil,
		`SELECT count(*) FROM liability_handoff WHERE "return" = $1`: {returnRef},
		`SELECT count(*) FROM return_standing WHERE "return" = $1`:   {returnRef},
	} {
		if got := f2jCount(t, st, query, args...); got != 1 {
			t.Fatalf("count %q = %d, want 1", query, got)
		}
	}
}

func assertF6gApprovedDeemedWithActual(t *testing.T, st *store.Store, requestRef,
	returnRef string,
) {
	t.Helper()
	var state string
	var revision int
	if err := st.QueryRow(t.Context(),
		`SELECT state, revision FROM request WHERE reference = $1`, requestRef).
		Scan(&state, &revision); err != nil {
		t.Fatalf("read approved request: %v", err)
	}
	if state != filing.RequestStateApproved || revision != 3 {
		t.Fatalf("request after deemed approval = %s rev %d, want approved rev 3",
			state, revision)
	}
	var kind, versionState string
	var versionNo int
	if err := st.QueryRow(t.Context(),
		`SELECT version_no, kind, state FROM return_version
		 WHERE "return" = $1 AND version_no = 1`, returnRef).
		Scan(&versionNo, &kind, &versionState); err != nil {
		t.Fatalf("read deemed version: %v", err)
	}
	if versionNo != 1 || kind != filing.ReturnKindDeemed ||
		versionState != filing.ReturnStateHandedOver {
		t.Fatalf("deemed version = v%d %s %s, want v1 deemed handed_over",
			versionNo, kind, versionState)
	}
	if err := st.QueryRow(t.Context(),
		`SELECT version_no, kind, state FROM return_version
		 WHERE "return" = $1 AND version_no = 2`, returnRef).
		Scan(&versionNo, &kind, &versionState); err != nil {
		t.Fatalf("read actual version: %v", err)
	}
	if versionNo != 2 || kind != filing.ReturnKindOriginal ||
		versionState != filing.ReturnStateAwaitingPrior {
		t.Fatalf("actual version = v%d %s %s, want v2 original awaiting_prior",
			versionNo, kind, versionState)
	}
	var obligationState, filedReturn string
	if err := st.QueryRow(t.Context(),
		`SELECT state, filed_return FROM obligation WHERE reference = 'ob-jan'`).
		Scan(&obligationState, &filedReturn); err != nil {
		t.Fatalf("read obligation after approved race: %v", err)
	}
	if obligationState != "filed" || filedReturn != returnRef {
		t.Fatalf("obligation after approved race = %s filed=%q, want filed %s",
			obligationState, filedReturn, returnRef)
	}
	if got := f2jCount(t, st,
		`SELECT count(*) FROM return_version v JOIN tax_return tr
		   ON tr.reference = v."return" WHERE tr.obligation = 'ob-jan'`); got != 2 {
		t.Fatalf("versions for ob-jan = %d, want 2", got)
	}
}

func TestF6gActualReturnAutoRejectsProposedDeemedAssessment(t *testing.T) {
	t.Parallel()
	f := newF6gFixture(t)
	f.seedEscalatedWithPostedPrior()
	proposed := f.proposeDeemed()
	actual := f.openActualDraft()
	submitted := f1lDecodeVersion(t, f.submitActual(actual.Reference, "f6g-proposed"),
		http.StatusCreated)
	if submitted.Version != 1 || submitted.Kind != filing.ReturnKindOriginal {
		t.Fatalf("submitted actual version = %+v", submitted)
	}
	assertF6gAutoRejected(t, f.st, proposed.Reference, filing.RequestStateProposed, 3, 3)
	assertF6gActualAssessed(t, f.st, actual.Reference)

	before := f6fSnapshot(t, f.st)
	decodeF2fProblem(t, f.decide(f6eManagerA(), proposed.Reference,
		`{"decision":"approve"}`), http.StatusConflict, "/request",
		string(domain.ReasonInvalidState))
	assertF6fUnchanged(t, f.st, before)
}

func TestF6gActualReturnAutoRejectsDraftAndSentBackDeemedAssessments(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name       string
		prepare    func(t *testing.T, f *f6gFixture) string
		fromState  string
		revision   int
		historySeq int
	}{
		{
			name: "draft",
			prepare: func(t *testing.T, f *f6gFixture) string {
				t.Helper()
				draft := f.createDeemed(map[string]any{
					"obligation": "ob-jan", "amount": f6fAmount50000,
					"basis": filing.DeemedBasisPriorPeriod,
				})
				return draft.Reference
			},
			fromState: filing.RequestStateDraft, revision: 2, historySeq: 2,
		},
		{
			name: "sent back",
			prepare: func(t *testing.T, f *f6gFixture) string {
				t.Helper()
				proposed := f.proposeDeemed()
				sentBack := decodeF2fView(t, f.decide(f6eManagerA(), proposed.Reference,
					`{"decision":"send_back","reason":"Raise the estimate","revision":2}`),
					http.StatusOK)
				if sentBack.State != filing.RequestStateSentBack {
					t.Fatalf("sent back state = %q, want sent_back", sentBack.State)
				}
				return proposed.Reference
			},
			fromState: filing.RequestStateSentBack, revision: 4, historySeq: 4,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			f := newF6gFixture(t)
			f.seedEscalatedWithPostedPrior()
			ref := tc.prepare(t, f)
			actual := f.openActualDraft()
			f1lDecodeVersion(t, f.submitActual(actual.Reference, "f6g-"+tc.name),
				http.StatusCreated)
			assertF6gAutoRejected(t, f.st, ref, tc.fromState, tc.revision, tc.historySeq)
			assertF6gActualAssessed(t, f.st, actual.Reference)
		})
	}
}

func TestF6gApprovedDeemedAssessmentIsNotAutoRejected(t *testing.T) {
	t.Parallel()
	f := newF6gFixture(t)
	f.seedEscalatedWithPostedPrior()
	proposed := f.proposeDeemed()
	actual := f.openActualDraft()
	approved := decodeF2fView(t, f.decide(f6eManagerA(), proposed.Reference,
		`{"decision":"approve","revision":2}`), http.StatusOK)
	if approved.State != filing.RequestStateApproved {
		t.Fatalf("approved state = %q, want approved", approved.State)
	}
	submitted := f1lDecodeVersion(t, f.submitActual(actual.Reference, "f6g-approved"),
		http.StatusCreated)
	if submitted.Version != 2 || submitted.Kind != filing.ReturnKindOriginal ||
		submitted.State != filing.ReturnStateAwaitingPrior {
		t.Fatalf("actual version after approved deemed = %+v", submitted)
	}
	assertF6gApprovedDeemedWithActual(t, f.st, proposed.Reference, actual.Reference)
}

func TestF6gDeemedApprovalAndSubmissionRaceLeavesNoPendingRequest(t *testing.T) {
	t.Parallel()
	for i := 0; i < 2; i++ {
		t.Run(fmt.Sprintf("race-%d", i), func(t *testing.T) {
			t.Parallel()
			f := newF6gFixture(t)
			f.seedEscalatedWithPostedPrior()
			proposed := f.proposeDeemed()
			actual := f.openActualDraft()
			start := make(chan struct{})
			var approval, submission *httptest.ResponseRecorder
			var wg sync.WaitGroup
			wg.Add(2)
			go func() {
				defer wg.Done()
				<-start
				approval = f.decide(f6eManagerA(), proposed.Reference,
					`{"decision":"approve"}`)
			}()
			go func() {
				defer wg.Done()
				<-start
				submission = f1lSubmit(t, f.returns, f1eOwner1(),
					actual.Reference, `{}`, fmt.Sprintf("f6g-race-%d", i))
			}()
			close(start)
			wg.Wait()
			state := f6gRequestState(t, f.st, proposed.Reference)
			switch state {
			case filing.RequestStateAutoRejected:
				assertF6gRaceAutoRejected(t, f, proposed.Reference, actual.Reference,
					approval, submission)
				assertF6gSingleOutcome(t, f.st, 1)
			case filing.RequestStateApproved:
				assertF6gRaceApproved(t, f, proposed.Reference, actual.Reference,
					approval, submission)
				assertF6gSingleOutcome(t, f.st, 2)
			default:
				t.Fatalf("race request state = %q, want auto_rejected or approved", state)
			}
		})
	}
}

func assertF6gRaceAutoRejected(t *testing.T, f *f6gFixture, requestRef, returnRef string,
	approval, submission *httptest.ResponseRecorder,
) {
	t.Helper()
	decodeF2fProblem(t, approval, http.StatusConflict, "/request",
		string(domain.ReasonInvalidState))
	f1lDecodeVersion(t, submission, http.StatusCreated)
	assertF6gAutoRejected(t, f.st, requestRef, filing.RequestStateProposed, 3, 3)
	assertF6gActualAssessed(t, f.st, returnRef)
}

func assertF6gRaceApproved(t *testing.T, f *f6gFixture, requestRef, returnRef string,
	approval, submission *httptest.ResponseRecorder,
) {
	t.Helper()
	decodeF2fView(t, approval, http.StatusOK)
	version := f1lDecodeVersion(t, submission, http.StatusCreated)
	if version.Version != 2 || version.Kind != filing.ReturnKindOriginal ||
		version.State != filing.ReturnStateAwaitingPrior {
		t.Fatalf("race actual version = %+v", version)
	}
	assertF6gApprovedDeemedWithActual(t, f.st, requestRef, returnRef)
}

func assertF6gSingleOutcome(t *testing.T, st *store.Store, wantVersions int64) {
	t.Helper()
	pending := f2jCount(t, st,
		`SELECT count(*) FROM request WHERE kind = 'deemed_assessment'
		   AND state IN ('draft', 'proposed', 'sent_back')`)
	if pending != 0 {
		t.Fatalf("pending deemed requests after race = %d, want 0", pending)
	}
	if got := f2jCount(t, st,
		`SELECT count(*) FROM return_version v JOIN tax_return tr
		   ON tr.reference = v."return" WHERE tr.obligation = 'ob-jan'`); got != wantVersions {
		t.Fatalf("versions for ob-jan after race = %d, want %d", got, wantVersions)
	}
}

func f6gRequestState(t *testing.T, st *store.Store, ref string) string {
	t.Helper()
	var state string
	if err := st.QueryRow(t.Context(),
		`SELECT state FROM request WHERE reference = $1`, ref).Scan(&state); err != nil {
		t.Fatalf("read request state %s: %v", ref, err)
	}
	return state
}
