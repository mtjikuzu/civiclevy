package filing_test

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"reflect"
	"testing"
	"time"

	"github.com/mtjikuzu/civiclevy/internal/auth"
	"github.com/mtjikuzu/civiclevy/internal/clock"
	"github.com/mtjikuzu/civiclevy/internal/domain"
	"github.com/mtjikuzu/civiclevy/internal/filing"
	"github.com/mtjikuzu/civiclevy/internal/simulated/accounting"
	"github.com/mtjikuzu/civiclevy/internal/store"
)

const (
	f5bReason       = "Checked against the restored period"
	f5bLinkedReturn = "return-linked-1"
	f5bReturnFlag   = "recapture_pending"
)

func f5bList(t *testing.T, handler http.Handler, actor auth.Principal,
	kind string,
) []filing.WorkItem {
	t.Helper()
	target := filing.FilingWorkPath
	if kind != "" {
		target += "?kind=" + kind
	}
	return decodeF5aItems(t, f2fCall(t, handler, actor, http.MethodGet, target, ""))
}

func f5bClear(t *testing.T, handler http.Handler, actor auth.Principal,
	target, body string,
) *httptest.ResponseRecorder {
	t.Helper()
	return f2fCall(t, handler, actor, http.MethodPost, target, body)
}

func f5bDecodeClearance(t *testing.T, rec *httptest.ResponseRecorder) filing.ReviewClearanceView {
	t.Helper()
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200; body=%s", rec.Code, rec.Body.String())
	}
	if got := rec.Header().Get("Content-Type"); got != "application/json" {
		t.Fatalf("Content-Type = %q, want application/json", got)
	}
	var view filing.ReviewClearanceView
	if err := json.Unmarshal(rec.Body.Bytes(), &view); err != nil {
		t.Fatalf("decode review clearance: %v; body=%s", err, rec.Body.String())
	}
	return view
}

func f5bObligationPath(ref string) string {
	return "/api/v1/obligations/" + ref + "/review-clearances"
}

func f5bReturnPath(ref string) string {
	return "/api/v1/returns/" + ref + "/review-clearances"
}

func f5bSetObligationFlag(t *testing.T, st *store.Store, obligationRef string,
	flaggedAt time.Time,
) {
	t.Helper()
	if _, err := st.Exec(t.Context(),
		`UPDATE obligation
		 SET review_flag = $2, review_flagged_at = $3, revision = revision + 1
		 WHERE reference = $1`, obligationRef,
		filing.ReviewFlagFinalPeriodMismatch, flaggedAt.UTC()); err != nil {
		t.Fatalf("flag obligation %s: %v", obligationRef, err)
	}
}

func f5bSeedReturn(t *testing.T, st *store.Store, returnRef, obligationRef,
	registration, flag string, flaggedAt time.Time,
) {
	t.Helper()
	var flagged any
	if flag != "" {
		flagged = flaggedAt.UTC()
	}
	if _, err := st.Exec(t.Context(),
		`INSERT INTO tax_return
		 (reference, obligation, registration_reference, return_type,
		  standing_version, latest_version_no, review_flag, linked_return,
		  review_flagged_at, revision)
		 VALUES ($1, $2, $3, 'vat_monthly', 1, 1, $4, '', $5, 2)`,
		returnRef, obligationRef, registration, flag, flagged); err != nil {
		t.Fatalf("seed tax return %s: %v", returnRef, err)
	}
}

func f5bSnapshot(t *testing.T, st *store.Store) string {
	t.Helper()
	var snapshot string
	if err := st.QueryRow(t.Context(), `SELECT
		COALESCE((SELECT string_agg(to_jsonb(o)::text, ',' ORDER BY o.reference)
		          FROM obligation o), '') || '|' ||
		COALESCE((SELECT string_agg(to_jsonb(tr)::text, ',' ORDER BY tr.reference)
		          FROM tax_return tr), '') || '|' ||
		COALESCE((SELECT string_agg(to_jsonb(rc)::text, ',' ORDER BY rc.id)
		          FROM review_clearance rc), '') || '|' ||
		COALESCE((SELECT string_agg(to_jsonb(oh)::text, ',' ORDER BY oh.id)
		          FROM obligation_history oh), '') || '|' ||
		COALESCE((SELECT string_agg(event_id || ':' || event_type || ':' || data::text, ',' ORDER BY event_id)
		          FROM outbox), '')`).Scan(&snapshot); err != nil {
		t.Fatalf("read F5b snapshot: %v", err)
	}
	return snapshot
}

func TestF5bWorkListShowsRefusedAndStalledHandoffsWithReasonAndAge(t *testing.T) {
	t.Parallel()
	st, _, handoffRef, _ := f1uPrepareHandedOver(t)
	pack := f1iPack(t)

	atThreshold := filing.NewRequestHandler(st, pack,
		clock.NewFixedClock(f1iInstant.Add(72*time.Hour)))
	if got := f5bList(t, atThreshold, f2gSupervisorA(), filing.WorkKindHandoff); len(got) != 0 {
		t.Fatalf("handoff work list at threshold = %+v, want empty", got)
	}

	overThresholdAt := f1iInstant.Add(96 * time.Hour)
	overThreshold := filing.NewRequestHandler(st, pack,
		clock.NewFixedClock(overThresholdAt))
	stalled := f5bList(t, overThreshold, f2gSupervisorA(), filing.WorkKindHandoff)
	wantStalled := filing.WorkItem{
		Reference: handoffRef, Kind: filing.WorkKindHandoff,
		SubjectKind: "liability_handoff", SubjectReference: handoffRef,
		SubjectRevision: 1, AgeDays: 4, Office: "A",
		MayDecide: false, Reason: "stalled",
	}
	if len(stalled) != 1 || stalled[0] != wantStalled {
		t.Fatalf("stalled handoff work list = %+v, want [%+v]", stalled, wantStalled)
	}
	if got := f5bList(t, overThreshold, f1xSupervisorB(), filing.WorkKindHandoff); len(got) != 0 {
		t.Fatalf("other office handoff work list = %+v, want empty", got)
	}

	f1xReceiveRefusal(t, f1xInbox(st), "f5b-refuse-handoff", handoffRef)
	afterRefusal := f5bSnapshot(t, st)
	refused := f5bList(t, overThreshold, f2gSupervisorA(), filing.WorkKindHandoff)
	wantRefused := filing.WorkItem{
		Reference: handoffRef, Kind: filing.WorkKindHandoff,
		SubjectKind: "liability_handoff", SubjectReference: handoffRef,
		SubjectRevision: 2, AgeDays: 4, Office: "A",
		MayDecide: true, Reason: f1xReasonClosed,
	}
	if len(refused) != 1 || refused[0] != wantRefused {
		t.Fatalf("refused handoff work list = %+v, want [%+v]", refused, wantRefused)
	}
	all := f5bList(t, overThreshold, f2gSupervisorA(), "")
	if len(all) != 1 || all[0] != wantRefused {
		t.Fatalf("unfiltered work list = %+v, want [%+v]", all, wantRefused)
	}
	checker := f5bList(t, overThreshold, f1eCheckerA(), filing.WorkKindHandoff)
	if len(checker) != 1 || checker[0].MayDecide || checker[0].Reason != f1xReasonClosed {
		t.Fatalf("checker handoff work list = %+v", checker)
	}
	if got := f5bSnapshot(t, st); got != afterRefusal {
		t.Fatalf("listing handoff work changed state:\nbefore=%s\nafter=%s", afterRefusal, got)
	}

	applicant := f2fCall(t, overThreshold, f1eOwner1(), http.MethodGet,
		filing.FilingWorkPath+"?kind=handoff", "")
	decodeF2fProblem(t, applicant, http.StatusForbidden, "/roles",
		string(domain.ReasonRoleMissing))
}

func TestF5bObligationReviewFlagLeavesWorkListAfterOfficerClearance(t *testing.T) {
	t.Parallel()
	f := newF5aFixture(t)
	f5aSeedRegistration(t, f.st, "typereg-flag", "ob-flag", "000000101",
		"principal-owner", "A")
	f5bSetObligationFlag(t, f.st, "ob-flag", f2fStart)
	clearance := filing.NewReviewClearanceHandler(f.st, f.pack, f.clock)
	at := f2fStart.Add(48 * time.Hour)
	f.clock.Set(at)

	items := f5bList(t, f.handler, f1eCheckerA(), "")
	want := filing.WorkItem{
		Reference: "ob-flag", Kind: filing.WorkKindReviewFlag,
		SubjectKind:      filing.ReviewClearanceSubjectObligation,
		SubjectReference: "ob-flag", SubjectRevision: 2,
		AgeDays: 2, Office: "A", MayDecide: true,
		Reason: filing.ReviewFlagFinalPeriodMismatch,
	}
	if len(items) != 1 || items[0] != want {
		t.Fatalf("flagged obligation work list = %+v, want [%+v]", items, want)
	}
	if got := f5bList(t, f.handler, f1eCheckerA(), filing.WorkKindReviewFlag); len(got) != 1 {
		t.Fatalf("kind review_flag work list = %+v, want one item", got)
	}
	if got := f5bList(t, f.handler, f1eCheckerA(), "extension"); len(got) != 0 {
		t.Fatalf("kind extension work list = %+v, want empty", got)
	}

	view := f5bDecodeClearance(t, f5bClear(t, clearance, f1eCheckerA(),
		f5bObligationPath("ob-flag"), `{"reason":"  `+f5bReason+`  "}`))
	wantView := filing.ReviewClearanceView{
		SubjectKind:      filing.ReviewClearanceSubjectObligation,
		SubjectReference: "ob-flag", Flag: filing.ReviewFlagFinalPeriodMismatch,
		Reason: f5bReason, LinkedReturn: "", Actor: "principal-checker-a",
		RecordedAt: at,
	}
	if view != wantView {
		t.Fatalf("obligation clearance = %+v, want %+v", view, wantView)
	}
	if got := f5bList(t, f.handler, f1eCheckerA(), ""); len(got) != 0 {
		t.Fatalf("work list after obligation clearance = %+v, want empty", got)
	}
	assertF5bObligationCleared(t, f.st, "ob-flag")
	fiveB := f5bClearanceRows(t, f.st)
	wantRows := []filing.ReviewClearanceView{wantView}
	if !reflect.DeepEqual(fiveB, wantRows) {
		t.Fatalf("obligation clearance history = %+v, want %+v", fiveB, wantRows)
	}

	before := f5bSnapshot(t, f.st)
	again := f5bClear(t, clearance, f1eCheckerA(),
		f5bObligationPath("ob-flag"), `{"reason":"`+f5bReason+`"}`)
	decodeF2fProblem(t, again, http.StatusConflict, "/review_flag", "invalid_state")
	if got := f5bSnapshot(t, f.st); got != before {
		t.Fatalf("repeated clearance changed state:\nbefore=%s\nafter=%s", before, got)
	}
}

func assertF5bObligationCleared(t *testing.T, st *store.Store, ref string) {
	t.Helper()
	var flag string
	var flaggedAt *time.Time
	var revision int
	if err := st.QueryRow(t.Context(),
		`SELECT review_flag, review_flagged_at, revision FROM obligation
		 WHERE reference = $1`, ref).Scan(&flag, &flaggedAt, &revision); err != nil {
		t.Fatalf("read obligation %s after clearance: %v", ref, err)
	}
	if flag != "" || flaggedAt != nil || revision != 3 {
		t.Fatalf("obligation %s after clearance = flag %q flagged_at %v revision %d",
			ref, flag, flaggedAt, revision)
	}
}

func TestF5bReturnReviewFlagClearanceNamesLinkedReturn(t *testing.T) {
	t.Parallel()
	f := newF5aFixture(t)
	f5aSeedRegistration(t, f.st, "typereg-ret", "ob-ret", "000000102",
		"principal-owner", "A")
	f5bSeedReturn(t, f.st, "return-flag", "ob-ret", "typereg-ret",
		f5bReturnFlag, f2fStart)
	clearance := filing.NewReviewClearanceHandler(f.st, f.pack, f.clock)
	at := f2fStart.Add(24 * time.Hour)
	f.clock.Set(at)

	items := f5bList(t, f.handler, f1eCheckerA(), filing.WorkKindReviewFlag)
	want := filing.WorkItem{
		Reference: "return-flag", Kind: filing.WorkKindReviewFlag,
		SubjectKind:      filing.ReviewClearanceSubjectReturn,
		SubjectReference: "return-flag", SubjectRevision: 2,
		AgeDays: 1, Office: "A", MayDecide: true, Reason: f5bReturnFlag,
	}
	if len(items) != 1 || items[0] != want {
		t.Fatalf("flagged return work list = %+v, want [%+v]", items, want)
	}

	view := f5bDecodeClearance(t, f5bClear(t, clearance, f1eCheckerA(),
		f5bReturnPath("return-flag"),
		`{"reason":"`+f5bReason+`","linked_return":" `+f5bLinkedReturn+` "}`))
	wantView := filing.ReviewClearanceView{
		SubjectKind:      filing.ReviewClearanceSubjectReturn,
		SubjectReference: "return-flag", Flag: f5bReturnFlag,
		Reason: f5bReason, LinkedReturn: f5bLinkedReturn,
		Actor: "principal-checker-a", RecordedAt: at,
	}
	if view != wantView {
		t.Fatalf("return clearance = %+v, want %+v", view, wantView)
	}
	assertF5bReturnCleared(t, f.st, "return-flag", f5bLinkedReturn)
	if got := f5bList(t, f.handler, f1eCheckerA(), filing.WorkKindReviewFlag); len(got) != 0 {
		t.Fatalf("work list after return clearance = %+v, want empty", got)
	}
	if rows := f5bClearanceRows(t, f.st); !reflect.DeepEqual(rows,
		[]filing.ReviewClearanceView{wantView}) {
		t.Fatalf("return clearance history = %+v, want [%+v]", rows, wantView)
	}

	before := f5bSnapshot(t, f.st)
	again := f5bClear(t, clearance, f1eCheckerA(),
		f5bReturnPath("return-flag"), `{"reason":"`+f5bReason+`"}`)
	decodeF2fProblem(t, again, http.StatusConflict, "/review_flag", "invalid_state")
	if got := f5bSnapshot(t, f.st); got != before {
		t.Fatalf("repeated clear changed state:\nbefore=%s\nafter=%s", before, got)
	}
}

func assertF5bReturnCleared(t *testing.T, st *store.Store, ref, linkedReturn string) {
	t.Helper()
	var flag, linked string
	var flaggedAt *time.Time
	var revision int
	if err := st.QueryRow(t.Context(),
		`SELECT review_flag, linked_return, review_flagged_at, revision
		 FROM tax_return WHERE reference = $1`, ref).
		Scan(&flag, &linked, &flaggedAt, &revision); err != nil {
		t.Fatalf("read return %s after clearance: %v", ref, err)
	}
	if flag != "" || linked != linkedReturn || flaggedAt != nil || revision != 3 {
		t.Fatalf("return %s after clearance = flag %q linked %q flagged_at %v revision %d",
			ref, flag, linked, flaggedAt, revision)
	}
}

func f5bClearanceRows(t *testing.T, st *store.Store) []filing.ReviewClearanceView {
	t.Helper()
	rows, err := st.Query(t.Context(),
		`SELECT subject_kind, subject_reference, flag, reason, linked_return, actor, recorded_at
		 FROM review_clearance ORDER BY id`)
	if err != nil {
		t.Fatalf("query review clearances: %v", err)
	}
	defer rows.Close()
	var out []filing.ReviewClearanceView
	for rows.Next() {
		var view filing.ReviewClearanceView
		if err := rows.Scan(&view.SubjectKind, &view.SubjectReference, &view.Flag,
			&view.Reason, &view.LinkedReturn, &view.Actor, &view.RecordedAt); err != nil {
			t.Fatalf("scan review clearance: %v", err)
		}
		view.RecordedAt = view.RecordedAt.UTC()
		out = append(out, view)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("iterate review clearances: %v", err)
	}
	return out
}

func TestF5bNewVersionStandingClearsReviewFlagsWithoutOfficer(t *testing.T) {
	t.Parallel()
	_, accountingStore, filingStore, returns := f2jStores(t)
	pack := f1iPack(t)
	opened := f1sSeedAndOpen(t, returns, filingStore, f2jFields42500)
	f1lDecodeVersion(t, f1lSubmit(t, returns, f1eOwner1(), opened.Reference,
		`{}`, "f5b-v1"), http.StatusCreated)
	receiver := accounting.NewReceiver(accountingStore, f1iClock())
	inbox := filing.NewInbox(filingStore, f1iClock(),
		filing.WithInboxApply(filing.NewHandoffAcknowledgements(pack).Apply))
	f2jPostFirstVersion(t, accountingStore, filingStore, receiver, inbox)

	f5bSetObligationFlag(t, filingStore, "ob-1", f1iInstant)
	if _, err := filingStore.Exec(t.Context(),
		`UPDATE tax_return
		 SET review_flag = $2, review_flagged_at = $3, revision = revision + 1
		 WHERE reference = $1`, opened.Reference, f5bReturnFlag, f1iInstant.UTC()); err != nil {
		t.Fatalf("flag return %s: %v", opened.Reference, err)
	}
	workAt := f1iInstant.Add(48 * time.Hour)
	work := filing.NewRequestHandler(filingStore, pack,
		clock.NewFixedClock(workAt))
	flagged := f5bList(t, work, f1eCheckerA(), filing.WorkKindReviewFlag)
	if len(flagged) != 2 {
		t.Fatalf("flagged work list before amendment = %+v, want 2 items", flagged)
	}
	assertF5bFlaggedWorkItem(t, flagged[0], "ob-1",
		filing.ReviewClearanceSubjectObligation, filing.ReviewFlagFinalPeriodMismatch)
	assertF5bFlaggedWorkItem(t, flagged[1], opened.Reference,
		filing.ReviewClearanceSubjectReturn, f5bReturnFlag)

	versionOneBefore := f2iVersionRow(t, filingStore, opened.Reference, 1)
	f2jSubmitAmendment(t, returns, filingStore, opened.Reference, versionOneBefore)
	assertF5bAutoCleared(t, filingStore, opened.Reference)
	rows := f5bClearanceRows(t, filingStore)
	wantRows := []filing.ReviewClearanceView{
		{
			SubjectKind:      filing.ReviewClearanceSubjectReturn,
			SubjectReference: opened.Reference, Flag: f5bReturnFlag,
			Reason: filing.ReviewClearanceReasonNewVersion,
			Actor:  "filing_assessment", RecordedAt: f1iInstant,
		},
		{
			SubjectKind:      filing.ReviewClearanceSubjectObligation,
			SubjectReference: "ob-1", Flag: filing.ReviewFlagFinalPeriodMismatch,
			Reason: filing.ReviewClearanceReasonNewVersion,
			Actor:  "filing_assessment", RecordedAt: f1iInstant,
		},
	}
	if !reflect.DeepEqual(rows, wantRows) {
		t.Fatalf("automatic clearance history = %+v, want %+v", rows, wantRows)
	}
	if got := f5bList(t, work, f1eCheckerA(), filing.WorkKindReviewFlag); len(got) != 0 {
		t.Fatalf("work list after amendment = %+v, want empty", got)
	}
}

func assertF5bFlaggedWorkItem(t *testing.T, item filing.WorkItem, reference,
	subjectKind, flag string,
) {
	t.Helper()
	if item.Reference != reference || item.Kind != filing.WorkKindReviewFlag ||
		item.SubjectKind != subjectKind || item.SubjectReference != reference ||
		item.AgeDays != 2 || item.Office != "A" || !item.MayDecide ||
		item.Reason != flag {
		t.Fatalf("flagged work item = %+v", item)
	}
}

func assertF5bAutoCleared(t *testing.T, st *store.Store, returnRef string) {
	t.Helper()
	var standing int
	var returnFlag, obligationFlag string
	var returnFlaggedAt, obligationFlaggedAt *time.Time
	if err := st.QueryRow(t.Context(),
		`SELECT tr.standing_version, tr.review_flag, tr.review_flagged_at,
		        o.review_flag, o.review_flagged_at
		 FROM tax_return tr
		 JOIN obligation o ON o.reference = tr.obligation
		 WHERE tr.reference = $1`, returnRef).
		Scan(&standing, &returnFlag, &returnFlaggedAt,
			&obligationFlag, &obligationFlaggedAt); err != nil {
		t.Fatalf("read return %s flags after amendment: %v", returnRef, err)
	}
	if standing != 2 || returnFlag != "" || returnFlaggedAt != nil ||
		obligationFlag != "" || obligationFlaggedAt != nil {
		t.Fatalf("flags after amendment = standing %d return %q/%v obligation %q/%v",
			standing, returnFlag, returnFlaggedAt, obligationFlag, obligationFlaggedAt)
	}
}

func TestF5bClearanceRefusalsLeaveStateUnchanged(t *testing.T) {
	t.Parallel()
	f := newF5aFixture(t)
	f5aSeedRegistration(t, f.st, "typereg-a1", "ob-flag", "000000111",
		"principal-owner", "A")
	f5aSeedRegistration(t, f.st, "typereg-a2", "ob-clean", "000000112",
		"principal-owner", "A")
	f5aSeedRegistration(t, f.st, "typereg-b1", "ob-other", "000000113",
		"principal-owner2", "B")
	f5aSeedRegistration(t, f.st, "typereg-a3", "ob-notime", "000000114",
		"principal-owner", "A")
	f5bSetObligationFlag(t, f.st, "ob-flag", f2fStart)
	f5bSetObligationFlag(t, f.st, "ob-other", f2fStart)
	if _, err := f.st.Exec(t.Context(),
		`UPDATE obligation SET review_flag = $2, review_flagged_at = NULL,
		        revision = revision + 1 WHERE reference = $1`,
		"ob-notime", filing.ReviewFlagFinalPeriodMismatch); err != nil {
		t.Fatalf("flag obligation without timestamp: %v", err)
	}
	f5bSeedReturn(t, f.st, "return-flag", "ob-flag", "typereg-a1",
		f5bReturnFlag, f2fStart)
	f5bSeedReturn(t, f.st, "return-clean", "ob-clean", "typereg-a2",
		"", f2fStart)
	flagged := f5bList(t, f.handler, f1eCheckerA(), filing.WorkKindReviewFlag)
	if len(flagged) != 3 {
		t.Fatalf("flagged work list = %+v, want 3 items in office A", flagged)
	}
	foundNoTime := false
	for _, item := range flagged {
		if item.Reference == "ob-notime" {
			foundNoTime = true
			if item.AgeDays != 0 || item.Reason != filing.ReviewFlagFinalPeriodMismatch {
				t.Fatalf("untimestamped flagged item = %+v", item)
			}
		}
		if item.Reference == "ob-other" {
			t.Fatalf("other office flagged obligation leaked into work list: %+v", item)
		}
	}
	if !foundNoTime {
		t.Fatalf("flagged work list missed ob-notime: %+v", flagged)
	}
	clearance := filing.NewReviewClearanceHandler(f.st, f.pack, f.clock)
	unassigned := auth.Principal{
		ID: "principal-clearance-c", Roles: []auth.Role{auth.RoleChecker},
		Office: "C", Offices: []auth.Office{"A"}, Segments: []string{"small"},
	}
	before := f5bSnapshot(t, f.st)
	cases := []struct {
		name    string
		actor   auth.Principal
		method  string
		target  string
		body    string
		status  int
		pointer string
		reason  string
	}{
		{"obligation malformed body", f1eCheckerA(), http.MethodPost,
			f5bObligationPath("ob-flag"), `{"reason":`, http.StatusBadRequest,
			"", ""},
		{"obligation without reason", f1eCheckerA(), http.MethodPost,
			f5bObligationPath("ob-flag"), `{}`, http.StatusUnprocessableEntity,
			"/reason", "reason_required"},
		{"obligation blank reason", f1eCheckerA(), http.MethodPost,
			f5bObligationPath("ob-flag"), `{"reason":"   "}`,
			http.StatusUnprocessableEntity, "/reason", "reason_required"},
		{"obligation no flag", f1eCheckerA(), http.MethodPost,
			f5bObligationPath("ob-clean"), `{"reason":"done"}`,
			http.StatusConflict, "/review_flag", "invalid_state"},
		{"return malformed body", f1eCheckerA(), http.MethodPost,
			f5bReturnPath("return-flag"), `{"reason":`, http.StatusBadRequest,
			"", ""},
		{"return without reason", f1eCheckerA(), http.MethodPost,
			f5bReturnPath("return-flag"), `{}`, http.StatusUnprocessableEntity,
			"/reason", "reason_required"},
		{"return blank reason", f1eCheckerA(), http.MethodPost,
			f5bReturnPath("return-flag"), `{"reason":"  "}`,
			http.StatusUnprocessableEntity, "/reason", "reason_required"},
		{"return no flag", f1eCheckerA(), http.MethodPost,
			f5bReturnPath("return-clean"), `{"reason":"done"}`,
			http.StatusConflict, "/review_flag", "invalid_state"},
		{"applicant obligation", f1eOwner1(), http.MethodPost,
			f5bObligationPath("ob-flag"), `{"reason":"done"}`,
			http.StatusForbidden, "/roles", string(domain.ReasonRoleMissing)},
		{"applicant return", f1eOwner1(), http.MethodPost,
			f5bReturnPath("return-flag"), `{"reason":"done"}`,
			http.StatusForbidden, "/roles", string(domain.ReasonRoleMissing)},
		{"other office obligation", f2gCheckerB(), http.MethodPost,
			f5bObligationPath("ob-flag"), `{"reason":"done"}`,
			http.StatusForbidden, "/office", string(domain.ReasonOfficeScope)},
		{"other office return", f2gCheckerB(), http.MethodPost,
			f5bReturnPath("return-flag"), `{"reason":"done"}`,
			http.StatusForbidden, "/office", string(domain.ReasonOfficeScope)},
		{"unassigned obligation", unassigned, http.MethodPost,
			f5bObligationPath("ob-flag"), `{"reason":"done"}`,
			http.StatusForbidden, "/office", string(domain.ReasonOfficeScope)},
		{"unassigned return", unassigned, http.MethodPost,
			f5bReturnPath("return-flag"), `{"reason":"done"}`,
			http.StatusForbidden, "/office", string(domain.ReasonOfficeScope)},
		{"missing obligation", f1eCheckerA(), http.MethodPost,
			f5bObligationPath("ob-missing"), `{"reason":"done"}`,
			http.StatusNotFound, "", ""},
		{"missing return", f1eCheckerA(), http.MethodPost,
			f5bReturnPath("return-missing"), `{"reason":"done"}`,
			http.StatusNotFound, "", ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rec := f2fCall(t, clearance, tc.actor, tc.method, tc.target, tc.body)
			decodeF2fProblem(t, rec, tc.status, tc.pointer, tc.reason)
		})
	}
	wrongMethod := f2fCall(t, clearance, f1eCheckerA(), http.MethodGet,
		f5bObligationPath("ob-flag"), "")
	decodeF2fProblem(t, wrongMethod, http.StatusMethodNotAllowed, "", "")
	if got := wrongMethod.Header().Get("Allow"); got != http.MethodPost {
		t.Fatalf("clearance GET Allow = %q, want POST", got)
	}
	unknownPath := f2fCall(t, clearance, f1eCheckerA(), http.MethodPost,
		"/api/v1/unknown", `{"reason":"done"}`)
	decodeF2fProblem(t, unknownPath, http.StatusNotFound, "", "")
	unauthorized := f2fCall(t, clearance, auth.Principal{}, http.MethodPost,
		f5bObligationPath("ob-flag"), `{"reason":"done"}`)
	decodeF2fProblem(t, unauthorized, http.StatusUnauthorized, "", "")
	unknownKind := f2fCall(t, f.handler, f1eCheckerA(), http.MethodGet,
		filing.FilingWorkPath+"?kind=unknown", "")
	decodeF2fProblem(t, unknownKind, http.StatusUnprocessableEntity, "/kind",
		"not_a_choice")
	if after := f5bSnapshot(t, f.st); after != before {
		t.Fatalf("refused clearance calls changed state:\nbefore=%s\nafter=%s", before, after)
	}
}
