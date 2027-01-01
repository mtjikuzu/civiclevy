package payments

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/approval"
	"github.com/mtjikuzu/civiclevy/internal/audit"
	"github.com/mtjikuzu/civiclevy/internal/auth"
	"github.com/mtjikuzu/civiclevy/internal/clock"
	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/domain"
	"github.com/mtjikuzu/civiclevy/internal/paymentcontract"
)

type planServiceFixture struct {
	svc      *PlanService
	st       *Store
	pack     *countrypack.Pack
	clock    clock.Clock
	ledger   *planLedgerFake
	filing   *planFilingFake
	registry *planRegistryFake
}

func newPlanServiceFixture(t *testing.T, arrears string) *planServiceFixture {
	t.Helper()
	pack, c := planTestPack(t)
	st := openHistoryStore(t)
	facts := planTestFacts()
	facts.Liabilities = []PlanLiability{
		planTestLiability("LIA-1", "2026-12-01", map[string]string{"TAXLB": arrears}),
	}
	ledger := &planLedgerFake{facts: facts}
	filing := &planFilingFake{}
	registry := &planRegistryFake{scope: AccountScope{Owner: planSimTestOwner}}
	svc := NewPlanService(PlanDeps{
		Store: st, Pack: pack, Clock: c, Ledger: ledger, Filing: filing,
		Registry: registry, Writer: audit.NewWriter(c),
	})
	return &planServiceFixture{svc: svc, st: st, pack: pack, clock: c,
		ledger: ledger, filing: filing, registry: registry}
}

func planServiceHTTP(t *testing.T, h http.Handler, actor auth.Principal,
	method, path, body string,
) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequestWithContext(t.Context(), method, path, strings.NewReader(body))
	if actor.ID != "" {
		req = req.WithContext(auth.WithPrincipal(req.Context(), actor))
	}
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec
}

func planSupervisor() auth.Principal {
	return auth.Principal{ID: "supervisor-1", Roles: []auth.Role{auth.RoleSupervisor},
		Office: "A", Offices: []auth.Office{"A"}}
}

func planCommissioner() auth.Principal {
	return auth.Principal{ID: "commissioner-1", Roles: []auth.Role{auth.RoleCommissioner},
		Office: "A", Offices: []auth.Office{"A"}}
}

func planNoRoleOfficer() auth.Principal {
	return auth.Principal{ID: "cashier-1", Roles: []auth.Role{auth.Role("cashier")},
		Office: "A", Offices: []auth.Office{"A"}}
}

func planCreateBody(instalments int, accepted bool) string {
	acceptedText := "false"
	if accepted {
		acceptedText = "true"
	}
	return `{"track":"standard","instalments":` + strconv.Itoa(instalments) +
		`,"method":"annuity","down_payment":"0.00","accepted_terms":` + acceptedText + `}`
}

func planSubmissionBody(revision int) string {
	return `{"revision":` + strconv.Itoa(revision) + `}`
}

func decodePlanResponse(t *testing.T, rec *httptest.ResponseRecorder, wantStatus int) Plan {
	t.Helper()
	if rec.Code != wantStatus {
		t.Fatalf("status = %d, want %d; body=%s", rec.Code, wantStatus, rec.Body)
	}
	var plan Plan
	if err := json.Unmarshal(rec.Body.Bytes(), &plan); err != nil {
		t.Fatalf("decode plan %s: %v", rec.Body, err)
	}
	return plan
}

func createPlanThroughHTTP(t *testing.T, h http.Handler, actor auth.Principal,
	body string,
) Plan {
	t.Helper()
	rec := planServiceHTTP(t, h, actor, http.MethodPost, PlansPath, body)
	return decodePlanResponse(t, rec, http.StatusCreated)
}

func submitPlanThroughHTTP(t *testing.T, h http.Handler, actor auth.Principal,
	reference string,
) Plan {
	t.Helper()
	rec := planServiceHTTP(t, h, actor, http.MethodPost,
		"/api/v1/plans/"+reference+"/submission", planSubmissionBody(1))
	return decodePlanResponse(t, rec, http.StatusOK)
}

func planOutboxCount(t *testing.T, st *Store, eventType, subject string) int {
	t.Helper()
	var count int
	if err := st.QueryRow(t.Context(),
		`SELECT count(*) FROM payments.outbox WHERE event_type=$1 AND subject=$2`,
		eventType, subject).Scan(&count); err != nil {
		t.Fatal(err)
	}
	return count
}

func planRowCount(t *testing.T, st *Store, table string) int {
	t.Helper()
	var count int
	if err := st.QueryRow(t.Context(), `SELECT count(*) FROM `+table).Scan(&count); err != nil {
		t.Fatal(err)
	}
	return count
}

func assertPlanProblem(t *testing.T, rec *httptest.ResponseRecorder,
	status int, pointer, reason string,
) {
	t.Helper()
	body := planDecodeProblem(t, rec)
	if rec.Code != status || body.Status != status || len(body.Errors) == 0 ||
		body.Errors[0].Pointer != pointer || body.Errors[0].Reason != reason {
		t.Fatalf("problem = %d %s; want %d %s at %s", rec.Code, rec.Body, status, reason, pointer)
	}
}

func TestPlanRequestInsideBandApprovesBySystem(t *testing.T) {
	t.Parallel()
	f := newPlanServiceFixture(t, "5000.00")
	h := NewPlanHandler(f.svc)
	owner := planOwner()
	draft := createPlanThroughHTTP(t, h, owner, planCreateBody(10, true))
	if draft.State != PlanStateDraft || !draft.AcceptedTerms || draft.TermsSHA256 == "" ||
		len(draft.Schedule) != 10 || len(draft.CoveredLiabilities) != 1 || draft.Revision != 1 {
		t.Fatalf("draft = %+v", draft)
	}
	if planOutboxCount(t, f.st, PlanApprovedType, draft.Reference) != 0 {
		t.Fatal("draft published plan_approved")
	}
	approved := submitPlanThroughHTTP(t, h, owner, draft.Reference)
	if approved.State != PlanStateActivating || !approved.ApprovedBySystem ||
		approved.DecidedBy != "" || approved.Revision != 3 {
		t.Fatalf("approved = %+v", approved)
	}
	if planOutboxCount(t, f.st, PlanApprovedType, draft.Reference) != 1 {
		t.Fatal("approval did not publish plan_approved")
	}
	if planOutboxCount(t, f.st, paymentcontract.TypePrefix+PlanActivatedAction, draft.Reference) != 1 {
		t.Fatal("approval did not send plan_activated")
	}
	if count := planRowCount(t, f.st, "payments.approval"); count != 0 {
		t.Fatalf("self-service approval opened %d review rows", count)
	}
	var schemaID, terms string
	var scheduleCount int
	err := f.st.QueryRow(t.Context(), `SELECT data->>'schema_id', data->>'terms_sha256',
		jsonb_array_length(data->'schedule') FROM payments.outbox
		WHERE event_type=$1 AND subject=$2`, PlanApprovedType, draft.Reference).
		Scan(&schemaID, &terms, &scheduleCount)
	if err != nil || schemaID != SchemaPlanApproved || terms != draft.TermsSHA256 || scheduleCount != 10 {
		t.Fatalf("approved event = %q %q %d %v", schemaID, terms, scheduleCount, err)
	}
}

func TestPlanRequestOutsideBandGoesToBandedReview(t *testing.T) {
	t.Parallel()
	f := newPlanServiceFixture(t, "50000.00")
	h := NewPlanHandler(f.svc)
	owner := planOwner()
	draft := createPlanThroughHTTP(t, h, owner, planCreateBody(12, true))
	pending := submitPlanThroughHTTP(t, h, owner, draft.Reference)
	if pending.State != PlanStatePendingApproval || pending.ApprovedBySystem ||
		pending.DecidedBy != "" || pending.Revision != 2 {
		t.Fatalf("pending = %+v", pending)
	}
	if planOutboxCount(t, f.st, PlanApprovedType, draft.Reference) != 0 {
		t.Fatal("pending plan published plan_approved")
	}
	var targetKind, targetRef, state, maker string
	err := f.st.QueryRow(t.Context(), `SELECT target_kind, target_reference, state, maker
		FROM payments.approval`).Scan(&targetKind, &targetRef, &state, &maker)
	if err != nil || targetKind != planApprovalKind || targetRef != draft.Reference ||
		state != ApprovalOpen || maker != string(owner.ID) {
		t.Fatalf("review = %q %q %q %q, %v", targetKind, targetRef, state, maker, err)
	}
	raw := planServiceHTTP(t, h, planSupervisor(), http.MethodPost,
		"/api/v1/plans/"+draft.Reference+"/decision", `{"decision":"reject","revision":2}`)
	assertPlanProblem(t, raw, http.StatusUnprocessableEntity, planReasonPointer, planReasonRequired)
	rejected := planServiceHTTP(t, h, planSupervisor(), http.MethodPost,
		"/api/v1/plans/"+draft.Reference+"/decision",
		`{"decision":"reject","reason":"Arrears exceed the self-service band.","revision":2}`)
	view := decodePlanResponse(t, rejected, http.StatusOK)
	if view.State != PlanStateRejected || view.DecidedBy != "supervisor-1" ||
		view.RejectionReason != "Arrears exceed the self-service band." || view.Revision != 3 {
		t.Fatalf("rejected plan = %+v", view)
	}
	if planOutboxCount(t, f.st, PlanRejectedType, draft.Reference) != 1 {
		t.Fatal("rejection did not publish plan_rejected")
	}
	var reason string
	err = f.st.QueryRow(t.Context(), `SELECT data->>'reason' FROM payments.outbox
		WHERE event_type=$1 AND subject=$2`, PlanRejectedType, draft.Reference).Scan(&reason)
	if err != nil || reason != view.RejectionReason {
		t.Fatalf("rejected reason = %q, %v", reason, err)
	}
	if count := planRowCount(t, f.st, "payments.approval WHERE state='open'"); count != 0 {
		t.Fatalf("rejection left %d open reviews", count)
	}
}

func TestPlanHardshipRequestAlwaysGoesToReview(t *testing.T) {
	t.Parallel()
	f := newPlanServiceFixture(t, "5000.00")
	h := NewPlanHandler(f.svc)
	owner := planOwner()
	rec := planServiceHTTP(t, h, owner, http.MethodPost, PlansPath,
		`{"track":"hardship","instalments":30,"method":"annuity","down_payment":"0.00","accepted_terms":true}`)
	draft := decodePlanResponse(t, rec, http.StatusCreated)
	if draft.Track != countrypack.PlanTrackHardship || draft.Instalments != 30 ||
		draft.State != PlanStateDraft {
		t.Fatalf("hardship draft = %+v", draft)
	}
	pending := submitPlanThroughHTTP(t, h, owner, draft.Reference)
	if pending.State != PlanStatePendingApproval || pending.ApprovedBySystem ||
		pending.DecidedBy != "" {
		t.Fatalf("hardship submitted = %+v", pending)
	}
	if planOutboxCount(t, f.st, PlanApprovedType, draft.Reference) != 0 {
		t.Fatal("hardship plan was approved without review")
	}
	var state string
	err := f.st.QueryRow(t.Context(), `SELECT state FROM payments.approval
		WHERE target_kind=$1 AND target_reference=$2`, planApprovalKind, draft.Reference).Scan(&state)
	if err != nil || state != ApprovalOpen {
		t.Fatalf("hardship review = %q, %v", state, err)
	}
}

func TestPlanOfficerRequestRequiresEvidenceAndCannotApprove(t *testing.T) {
	t.Parallel()
	f := newPlanServiceFixture(t, "5000.00")
	h := NewPlanHandler(f.svc)
	officer := planOfficer()
	missing := planServiceHTTP(t, h, officer, http.MethodPost, PlansPath,
		`{"track":"standard","instalments":10,"method":"annuity","down_payment":"0.00"}`)
	assertPlanProblem(t, missing, http.StatusUnprocessableEntity,
		planAcceptanceEvidencePointer, planReasonEvidenceRequired)
	malformed := planServiceHTTP(t, h, officer, http.MethodPost, PlansPath,
		`{"track":"standard","instalments":10,"method":"annuity","down_payment":"0.00",`+
			`"acceptance_evidence_sha256":"bad"}`)
	assertPlanProblem(t, malformed, http.StatusUnprocessableEntity,
		planAcceptanceEvidencePointer, planReasonEvidenceRequired)
	if count := planRowCount(t, f.st, "payments.plan"); count != 0 {
		t.Fatalf("refused officer requests wrote %d plans", count)
	}
	evidence := strings.Repeat("A", 64)
	body := `{"track":"standard","instalments":10,"method":"annuity","down_payment":"0.00",` +
		`"acceptance_evidence_sha256":"` + evidence + `"}`
	rec := planServiceHTTP(t, h, officer, http.MethodPost, PlansPath, body)
	draft := decodePlanResponse(t, rec, http.StatusCreated)
	if draft.AcceptanceEvidenceSHA256 != strings.ToLower(evidence) ||
		draft.Maker != officer.ID || !draft.AcceptedTerms {
		t.Fatalf("officer draft = %+v", draft)
	}
	pending := submitPlanThroughHTTP(t, h, officer, draft.Reference)
	if pending.State != PlanStatePendingApproval || pending.ApprovedBySystem {
		t.Fatalf("officer submission = %+v", pending)
	}
	decisionPath := "/api/v1/plans/" + draft.Reference + "/decision"
	maker := planServiceHTTP(t, h, officer, http.MethodPost, decisionPath,
		`{"decision":"approve"}`)
	assertPlanProblem(t, maker, http.StatusForbidden, planMakerPointer,
		string(domain.ReasonMakerIsApprover))
	approvedRec := planServiceHTTP(t, h, planSupervisor(), http.MethodPost, decisionPath,
		`{"decision":"approve"}`)
	approved := decodePlanResponse(t, approvedRec, http.StatusOK)
	if approved.State != PlanStateActivating || approved.DecidedBy != "supervisor-1" ||
		approved.AcceptanceEvidenceSHA256 != strings.ToLower(evidence) {
		t.Fatalf("approved officer plan = %+v", approved)
	}
	readRec := planServiceHTTP(t, h, officer, http.MethodGet,
		"/api/v1/plans/"+draft.Reference, "")
	read := decodePlanResponse(t, readRec, http.StatusOK)
	if read.AcceptanceEvidenceSHA256 != strings.ToLower(evidence) {
		t.Fatalf("read officer plan = %+v", read)
	}
}

func TestPlanReviewApprovalChecksMakerAndBandRole(t *testing.T) {
	t.Parallel()
	f := newPlanServiceFixture(t, "50000.00")
	h := NewPlanHandler(f.svc)
	owner := planOwner()
	draft := createPlanThroughHTTP(t, h, owner, planCreateBody(12, true))
	submitPlanThroughHTTP(t, h, owner, draft.Reference)
	decisionPath := "/api/v1/plans/" + draft.Reference + "/decision"
	maker := planServiceHTTP(t, h, owner, http.MethodPost, decisionPath,
		`{"decision":"approve"}`)
	assertPlanProblem(t, maker, http.StatusForbidden, planMakerPointer,
		string(domain.ReasonMakerIsApprover))
	wrongRole := planServiceHTTP(t, h, planNoRoleOfficer(), http.MethodPost, decisionPath,
		`{"decision":"approve"}`)
	assertPlanProblem(t, wrongRole, http.StatusForbidden, "/roles",
		string(domain.ReasonRoleNotInBand))
	approved := planServiceHTTP(t, h, planSupervisor(), http.MethodPost, decisionPath,
		`{"decision":"approve","reason":"Within policy."}`)
	view := decodePlanResponse(t, approved, http.StatusOK)
	if view.State != PlanStateActivating || view.ApprovedBySystem ||
		view.DecidedBy != "supervisor-1" || view.Revision != 4 {
		t.Fatalf("approved plan = %+v", view)
	}
	if planOutboxCount(t, f.st, PlanApprovedType, draft.Reference) != 1 {
		t.Fatal("review approval did not publish plan_approved")
	}
	again := planServiceHTTP(t, h, planSupervisor(), http.MethodPost, decisionPath,
		`{"decision":"approve"}`)
	assertPlanProblem(t, again, http.StatusConflict, planStatePointer,
		string(domain.ReasonInvalidState))
}

func TestPlanReviewMultiLevelWaitsForNextVote(t *testing.T) {
	t.Parallel()
	f := newPlanServiceFixture(t, "50000.00")
	f.pack.Payments.Approvals[planApprovalKind] = countrypack.ApprovalSchedule{
		Chain: []approval.Level{
			{Role: string(auth.RoleSupervisor), Minimum: 1},
			{Role: string(auth.RoleCommissioner), Minimum: 1},
		},
	}
	h := NewPlanHandler(f.svc)
	owner := planOwner()
	draft := createPlanThroughHTTP(t, h, owner, planCreateBody(12, true))
	submitPlanThroughHTTP(t, h, owner, draft.Reference)
	decisionPath := "/api/v1/plans/" + draft.Reference + "/decision"
	first := planServiceHTTP(t, h, planSupervisor(), http.MethodPost, decisionPath,
		`{"decision":"approve"}`)
	waiting := decodePlanResponse(t, first, http.StatusOK)
	if waiting.State != PlanStatePendingApproval || waiting.Revision != 2 {
		t.Fatalf("first vote = %+v", waiting)
	}
	if planRowCount(t, f.st,
		"history_record WHERE target_kind='plan' AND action='plan_review_voted'") != 1 {
		t.Fatal("first vote wrote no review history")
	}
	second := planServiceHTTP(t, h, planCommissioner(), http.MethodPost, decisionPath,
		`{"decision":"approve"}`)
	final := decodePlanResponse(t, second, http.StatusOK)
	if final.State != PlanStateActivating || final.DecidedBy != "commissioner-1" {
		t.Fatalf("final vote = %+v", final)
	}
}

func TestApprovedPlanReadMatchesSavedSimulation(t *testing.T) {
	t.Parallel()
	f := newPlanServiceFixture(t, "5000.00")
	h := NewPlanHandler(f.svc)
	owner := planOwner()
	simulation, err := f.svc.sim.Simulate(t.Context(), owner, planSimTestAccount, planRequest())
	if err != nil {
		t.Fatal(err)
	}
	draft := createPlanThroughHTTP(t, h, owner, planCreateBody(12, true))
	approved := submitPlanThroughHTTP(t, h, owner, draft.Reference)
	rec := planServiceHTTP(t, h, owner, http.MethodGet, "/api/v1/plans/"+draft.Reference, "")
	read := decodePlanResponse(t, rec, http.StatusOK)
	if len(read.Schedule) != len(simulation.Schedule) {
		t.Fatalf("read schedule length = %d, simulation = %d", len(read.Schedule), len(simulation.Schedule))
	}
	for index, item := range simulation.Schedule {
		got := read.Schedule[index]
		if got.Number != item.Number || got.DueDate != item.DueDate ||
			got.Capital != item.Capital || got.Interest != item.Interest {
			t.Fatalf("instalment %d = %+v, simulation = %+v", index+1, got, item)
		}
	}
	if read.Instalments != simulation.Instalments || read.Arrears != simulation.Arrears {
		t.Fatalf("read totals = %+v, simulation = %+v", read, simulation)
	}
	if len(read.CoveredLiabilities) != 1 ||
		read.CoveredLiabilities[0].LiabilityReference != simulation.CoveredLiabilities[0].LiabilityReference ||
		read.CoveredLiabilities[0].DownPayment != "0.00" {
		t.Fatalf("read cover = %+v", read.CoveredLiabilities)
	}
	if approved.State != PlanStateActivating || !approved.ApprovedBySystem {
		t.Fatalf("plan not activating = %+v", approved)
	}
	f.registry.scope = AccountScope{Owner: "someone-else"}
	other := planServiceHTTP(t, h, planOwner(), http.MethodGet,
		"/api/v1/plans/"+draft.Reference, "")
	if other.Code != http.StatusNotFound {
		t.Fatalf("other applicant read = %d %s", other.Code, other.Body)
	}
	f.registry.scope = AccountScope{}
	if _, err := f.svc.Get(t.Context(), auth.Principal{}, "req", draft.Reference); !errors.Is(err, domain.ErrForbidden) {
		t.Fatalf("blank actor read = %v", err)
	}
}

func TestPlanRequestRefusesUnacceptedTermsAndActivePlan(t *testing.T) {
	t.Parallel()
	f := newPlanServiceFixture(t, "5000.00")
	h := NewPlanHandler(f.svc)
	owner := planOwner()
	rec := planServiceHTTP(t, h, owner, http.MethodPost, PlansPath, planCreateBody(10, false))
	assertPlanProblem(t, rec, http.StatusUnprocessableEntity, planAcceptedTermsPointer,
		planReasonTermsRequired)
	if count := planRowCount(t, f.st, "payments.plan"); count != 0 {
		t.Fatalf("refused request wrote %d plans", count)
	}
	f.ledger.facts.ActivePlan = "PLAN-ACTIVE"
	rec = planServiceHTTP(t, h, owner, http.MethodPost, PlansPath, planCreateBody(10, true))
	body := planDecodeProblem(t, rec)
	if rec.Code != http.StatusConflict || len(body.Errors) == 0 ||
		body.Errors[0].Reason != string(domain.ReasonPlanAlreadyActive) {
		t.Fatalf("active plan conflict = %d %s", rec.Code, rec.Body)
	}
}

func TestPlanSubmissionWithdrawalAndRevisionRules(t *testing.T) {
	t.Parallel()
	f := newPlanServiceFixture(t, "50000.00")
	h := NewPlanHandler(f.svc)
	owner := planOwner()
	draft := createPlanThroughHTTP(t, h, owner, planCreateBody(12, true))
	f.registry.scope = AccountScope{Owner: "someone-else"}
	other := planServiceHTTP(t, h, owner, http.MethodPost,
		"/api/v1/plans/"+draft.Reference+"/submission", `{}`)
	if other.Code != http.StatusNotFound {
		t.Fatalf("other applicant submit = %d %s", other.Code, other.Body)
	}
	f.registry.scope = AccountScope{Owner: planSimTestOwner}
	stale := planServiceHTTP(t, h, owner, http.MethodPost,
		"/api/v1/plans/"+draft.Reference+"/submission", planSubmissionBody(99))
	assertPlanProblem(t, stale, http.StatusConflict, planRevisionPointer,
		string(domain.ReasonRevisionConflict))
	negative := planServiceHTTP(t, h, owner, http.MethodPost,
		"/api/v1/plans/"+draft.Reference+"/submission", planSubmissionBody(-1))
	assertPlanProblem(t, negative, http.StatusUnprocessableEntity, planRevisionPointer, planReasonField)
	submitted := submitPlanThroughHTTP(t, h, owner, draft.Reference)
	if submitted.State != PlanStatePendingApproval {
		t.Fatalf("submitted = %+v", submitted)
	}
	withdrawPath := "/api/v1/plans/" + draft.Reference + "/withdrawal"
	staleWithdraw := planServiceHTTP(t, h, owner, http.MethodPost, withdrawPath,
		planSubmissionBody(1))
	assertPlanProblem(t, staleWithdraw, http.StatusConflict, planRevisionPointer,
		string(domain.ReasonRevisionConflict))
	withdrawn := planServiceHTTP(t, h, owner, http.MethodPost, withdrawPath,
		`{"revision":2,"reason":"No longer needed."}`)
	view := decodePlanResponse(t, withdrawn, http.StatusOK)
	if view.State != PlanStateWithdrawn || view.Revision != 3 {
		t.Fatalf("withdrawn = %+v", view)
	}
	if count := planRowCount(t, f.st, "payments.approval WHERE state='open'"); count != 0 {
		t.Fatalf("withdrawal left %d open reviews", count)
	}
	again := planServiceHTTP(t, h, owner, http.MethodPost, withdrawPath, `{}`)
	assertPlanProblem(t, again, http.StatusConflict, planStatePointer,
		string(domain.ReasonInvalidState))
	resubmit := planServiceHTTP(t, h, owner, http.MethodPost,
		"/api/v1/plans/"+draft.Reference+"/submission", `{}`)
	assertPlanProblem(t, resubmit, http.StatusConflict, planStatePointer,
		string(domain.ReasonInvalidState))
}

func TestPlanPinsDownPaymentSharesAndFinancedSchedule(t *testing.T) {
	t.Parallel()
	f := newPlanServiceFixture(t, "5000.00")
	share, err := domain.ParseDecimal("0.25", 9)
	if err != nil {
		t.Fatal(err)
	}
	f.pack.Payments.Plans.DownPaymentShare = share
	f.ledger.facts.Liabilities = []PlanLiability{
		planTestLiability("LIA-1", "2026-12-01", map[string]string{"TAXLB": "2000.00"}),
		planTestLiability("LIA-2", "2026-11-01", map[string]string{"TAXLB": "3000.00"}),
	}
	h := NewPlanHandler(f.svc)
	rec := planServiceHTTP(t, h, planOwner(), http.MethodPost, PlansPath,
		`{"track":"standard","instalments":10,"method":"annuity",`+
			`"down_payment":"1250.00","accepted_terms":true}`)
	draft := decodePlanResponse(t, rec, http.StatusCreated)
	if len(draft.CoveredLiabilities) != 2 ||
		draft.CoveredLiabilities[0].LiabilityReference != "LIA-2" ||
		draft.CoveredLiabilities[0].DownPayment != "1250.00" ||
		draft.CoveredLiabilities[1].LiabilityReference != "LIA-1" ||
		draft.CoveredLiabilities[1].DownPayment != "0.00" {
		t.Fatalf("covers = %+v", draft.CoveredLiabilities)
	}
	var capital int64
	for _, item := range draft.Schedule {
		minor, err := planMoneyMinor(item.Capital, f.pack.FractionalDigits)
		if err != nil {
			t.Fatal(err)
		}
		capital += minor
	}
	if capital != 375000 || draft.Arrears != "5000.00" || draft.DownPayment != "1250.00" {
		t.Fatalf("financed capital = %d, arrears %s, down %s", capital, draft.Arrears, draft.DownPayment)
	}
	approved := submitPlanThroughHTTP(t, h, planOwner(), draft.Reference)
	if approved.State != PlanStateAwaitingDownPayment || approved.Revision != 3 ||
		planOutboxCount(t, f.st, paymentcontract.TypePrefix+PlanActivatedAction, draft.Reference) != 0 {
		t.Fatalf("plan with down payment = %+v", approved)
	}
}

func TestPlanUpdateRevisionConflict(t *testing.T) {
	t.Parallel()
	f := newPlanServiceFixture(t, "5000.00")
	h := NewPlanHandler(f.svc)
	draft := createPlanThroughHTTP(t, h, planOwner(), planCreateBody(10, true))
	err := f.st.WithTx(t.Context(), func(ctx context.Context, tx pgx.Tx) error {
		row, found, err := lockPlanByReference(ctx, tx, draft.Reference)
		if err != nil || !found {
			t.Fatalf("lock plan = %t, %v", found, err)
		}
		row.State = PlanStateWithdrawn
		row.Revision = 3
		return updatePlanRow(ctx, tx, row, 99)
	})
	if planConflictReason(err) != domain.ReasonRevisionConflict {
		t.Fatalf("stale update = %v", err)
	}
}

func TestPlanDraftWithdrawalAndWithdrawApprovedRefused(t *testing.T) {
	t.Parallel()
	f := newPlanServiceFixture(t, "5000.00")
	h := NewPlanHandler(f.svc)
	owner := planOwner()
	draft := createPlanThroughHTTP(t, h, owner, planCreateBody(10, true))
	withdrawn := planServiceHTTP(t, h, owner, http.MethodPost,
		"/api/v1/plans/"+draft.Reference+"/withdrawal", `{"reason":"Changed my mind."}`)
	view := decodePlanResponse(t, withdrawn, http.StatusOK)
	if view.State != PlanStateWithdrawn || len(view.Schedule) != 10 {
		t.Fatalf("draft withdrawal = %+v", view)
	}
	second := createPlanThroughHTTP(t, h, owner, planCreateBody(10, true))
	approved := submitPlanThroughHTTP(t, h, owner, second.Reference)
	if approved.State != PlanStateActivating || approved.RefusalReason != "" {
		t.Fatalf("second plan = %+v", approved)
	}
	refused := planServiceHTTP(t, h, owner, http.MethodPost,
		"/api/v1/plans/"+second.Reference+"/withdrawal", `{}`)
	assertPlanProblem(t, refused, http.StatusConflict, planStatePointer,
		string(domain.ReasonInvalidState))
	decideDraft := planServiceHTTP(t, h, planSupervisor(), http.MethodPost,
		"/api/v1/plans/"+second.Reference+"/decision", `{"decision":"approve"}`)
	assertPlanProblem(t, decideDraft, http.StatusConflict, planStatePointer,
		string(domain.ReasonInvalidState))
}

func TestPlanDecisionRevisionAndValidationRules(t *testing.T) {
	t.Parallel()
	f := newPlanServiceFixture(t, "50000.00")
	h := NewPlanHandler(f.svc)
	owner := planOwner()
	draft := createPlanThroughHTTP(t, h, owner, planCreateBody(12, true))
	submitPlanThroughHTTP(t, h, owner, draft.Reference)
	path := "/api/v1/plans/" + draft.Reference + "/decision"
	cases := []struct {
		name    string
		body    string
		status  int
		pointer string
		reason  string
	}{
		{"stale revision", `{"decision":"approve","revision":1}`, http.StatusConflict,
			planRevisionPointer, string(domain.ReasonRevisionConflict)},
		{"invalid decision", `{"decision":"maybe"}`, http.StatusUnprocessableEntity,
			planDecisionPointer, planReasonField},
		{"blank decision", `{}`, http.StatusUnprocessableEntity,
			planDecisionPointer, planReasonField},
		{"negative revision", `{"decision":"approve","revision":-1}`, http.StatusUnprocessableEntity,
			planRevisionPointer, planReasonField},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rec := planServiceHTTP(t, h, planSupervisor(), http.MethodPost, path, tc.body)
			assertPlanProblem(t, rec, tc.status, tc.pointer, tc.reason)
		})
	}
}

func TestPlanWithdrawalAfterReviewVoteRequiresAnotherSigner(t *testing.T) {
	t.Parallel()
	f := newPlanServiceFixture(t, "50000.00")
	f.pack.Payments.Approvals[planApprovalKind] = countrypack.ApprovalSchedule{
		Chain: []approval.Level{
			{Role: string(auth.RoleSupervisor), Minimum: 2},
		},
	}
	h := NewPlanHandler(f.svc)
	owner := planOwner()
	draft := createPlanThroughHTTP(t, h, owner, planCreateBody(12, true))
	submitPlanThroughHTTP(t, h, owner, draft.Reference)
	path := "/api/v1/plans/" + draft.Reference + "/decision"
	first := planServiceHTTP(t, h, planSupervisor(), http.MethodPost, path, `{"decision":"approve"}`)
	decodePlanResponse(t, first, http.StatusOK)
	repeat := planServiceHTTP(t, h, planSupervisor(), http.MethodPost, path, `{"decision":"reject","reason":"No."}`)
	assertPlanProblem(t, repeat, http.StatusConflict, planApprovalPointer,
		string(domain.ReasonAlreadyVoted))
}

func TestPlanNotFoundAcrossActions(t *testing.T) {
	t.Parallel()
	f := newPlanServiceFixture(t, "5000.00")
	h := NewPlanHandler(f.svc)
	owner := planOwner()
	for _, tc := range []struct {
		method, path, body string
	}{
		{http.MethodGet, "/api/v1/plans/plan-missing", ""},
		{http.MethodPost, "/api/v1/plans/plan-missing/submission", `{}`},
		{http.MethodPost, "/api/v1/plans/plan-missing/decision", `{"decision":"approve"}`},
		{http.MethodPost, "/api/v1/plans/plan-missing/withdrawal", `{}`},
	} {
		rec := planServiceHTTP(t, h, owner, tc.method, tc.path, tc.body)
		if rec.Code != http.StatusNotFound {
			t.Fatalf("%s %s = %d %s", tc.method, tc.path, rec.Code, rec.Body)
		}
	}
}

func TestPlanHandlerRefusesBadRequests(t *testing.T) {
	t.Parallel()
	f := newPlanServiceFixture(t, "5000.00")
	h := NewPlanHandler(f.svc)
	owner := planOwner()
	if rec := planServiceHTTP(t, h, owner, http.MethodGet, PlansPath, ""); rec.Code != http.StatusMethodNotAllowed {
		t.Fatalf("GET create path = %d %s", rec.Code, rec.Body)
	}
	if rec := planServiceHTTP(t, h, owner, http.MethodPost, "/api/v1/plans/plan-1", `{}`); rec.Code != http.StatusMethodNotAllowed {
		t.Fatalf("POST read path = %d %s", rec.Code, rec.Body)
	}
	if rec := planServiceHTTP(t, h, auth.Principal{}, http.MethodPost, PlansPath, planCreateBody(10, true)); rec.Code != http.StatusUnauthorized {
		t.Fatalf("anonymous = %d %s", rec.Code, rec.Body)
	}
	if rec := planServiceHTTP(t, h, owner, http.MethodPost, PlansPath, `{"`); rec.Code != http.StatusBadRequest {
		t.Fatalf("malformed JSON = %d %s", rec.Code, rec.Body)
	}
	if rec := planServiceHTTP(t, h, owner, http.MethodPost,
		"/api/v1/plans/plan-1/submission", `{"`); rec.Code != http.StatusBadRequest {
		t.Fatalf("malformed submission = %d %s", rec.Code, rec.Body)
	}
	if rec := planServiceHTTP(t, h, owner, http.MethodPost,
		"/api/v1/plans/plan-1/decision", `{"`); rec.Code != http.StatusBadRequest {
		t.Fatalf("malformed decision = %d %s", rec.Code, rec.Body)
	}
	if rec := planServiceHTTP(t, h, owner, http.MethodPost,
		"/api/v1/plans/plan-1/withdrawal", `{"`); rec.Code != http.StatusBadRequest {
		t.Fatalf("malformed withdrawal = %d %s", rec.Code, rec.Body)
	}
	if rec := planServiceHTTP(t, h, owner, http.MethodPost,
		"/api/v1/plans/plan-1/withdrawal/extra", `{}`); rec.Code != http.StatusNotFound {
		t.Fatalf("unknown path = %d %s", rec.Code, rec.Body)
	}
}

func TestPlanBlankReferencesAndNegativeWithdrawalRevision(t *testing.T) {
	t.Parallel()
	f := newPlanServiceFixture(t, "5000.00")
	owner := planOwner()
	if _, err := f.svc.Get(t.Context(), owner, "req", "  "); !errors.Is(err, domain.ErrNotFound) {
		t.Fatalf("blank get = %v", err)
	}
	if _, err := f.svc.Submit(t.Context(), owner, "req", " ",
		PlanSubmissionRequest{}); !errors.Is(err, domain.ErrNotFound) {
		t.Fatalf("blank submit = %v", err)
	}
	if _, err := f.svc.Decide(t.Context(), planSupervisor(), "req", " ",
		PlanDecisionRequest{Decision: PlanDecisionApprove}); !errors.Is(err, domain.ErrNotFound) {
		t.Fatalf("blank decision = %v", err)
	}
	if _, err := f.svc.Withdraw(t.Context(), owner, "req", " ",
		PlanWithdrawalRequest{}); !errors.Is(err, domain.ErrNotFound) {
		t.Fatalf("blank withdrawal = %v", err)
	}
	h := NewPlanHandler(f.svc)
	draft := createPlanThroughHTTP(t, h, owner, planCreateBody(10, true))
	rec := planServiceHTTP(t, h, owner, http.MethodPost,
		"/api/v1/plans/"+draft.Reference+"/withdrawal", `{"revision":-1}`)
	assertPlanProblem(t, rec, http.StatusUnprocessableEntity, planRevisionPointer, planReasonField)
	f.pack.Payments.Plans.SelfService.MaxArrears = "bad"
	rec = planServiceHTTP(t, h, owner, http.MethodPost,
		"/api/v1/plans/"+draft.Reference+"/submission", `{"revision":1}`)
	if rec.Code != http.StatusInternalServerError {
		t.Fatalf("invalid band submission = %d %s", rec.Code, rec.Body)
	}
}

func TestPlanServiceUnavailable(t *testing.T) {
	t.Parallel()
	owner := planOwner()
	empty := NewPlanService(PlanDeps{})
	if _, err := empty.Create(t.Context(), owner, "req", planSimTestAccount,
		PlanRequest{Track: "standard", Instalments: 10, Method: PlanMethodAnnuity,
			DownPayment: "0.00", AcceptedTerms: true}); !errors.Is(err, domain.ErrUnavailable) {
		t.Fatalf("empty create = %v", err)
	}
	if _, err := empty.Get(t.Context(), owner, "req", "plan-1"); !errors.Is(err, domain.ErrUnavailable) {
		t.Fatalf("empty get = %v", err)
	}
	if _, err := empty.Submit(t.Context(), owner, "req", "plan-1",
		PlanSubmissionRequest{}); !errors.Is(err, domain.ErrUnavailable) {
		t.Fatalf("empty submit = %v", err)
	}
	if _, err := empty.Decide(t.Context(), planSupervisor(), "req", "plan-1",
		PlanDecisionRequest{Decision: PlanDecisionApprove}); !errors.Is(err, domain.ErrUnavailable) {
		t.Fatalf("empty decide = %v", err)
	}
	if _, err := empty.Withdraw(t.Context(), owner, "req", "plan-1",
		PlanWithdrawalRequest{}); !errors.Is(err, domain.ErrUnavailable) {
		t.Fatalf("empty withdraw = %v", err)
	}
}

func TestPlanRegistryRolesCannotManageOtherTaxpayersPlans(t *testing.T) {
	t.Parallel()
	for _, role := range []auth.Role{auth.RoleMaker, auth.RoleChecker} {
		t.Run(string(role), func(t *testing.T) {
			t.Parallel()
			actor := auth.Principal{ID: domain.PrincipalID(role), Roles: []auth.Role{role}, Office: "A", Offices: []auth.Office{"A"}}
			f := newPlanServiceFixture(t, "5000.00")
			h := NewPlanHandler(f.svc)
			assertRegistryPlanCreationDenied(t, f, h, actor)
			assertRegistryPlanAccessDenied(t, h, actor)
		})
	}
}

func assertRegistryPlanCreationDenied(t *testing.T, f *planServiceFixture, h http.Handler, actor auth.Principal) {
	t.Helper()
	sim := planSimHTTP(t, f.svc.sim, &actor, http.MethodPost, planSimTestPath, planSimTestValidBody)
	if sim.Code != http.StatusNotFound {
		t.Errorf("simulation = %d, want 404", sim.Code)
	}
	for _, body := range []string{planStaffRequestBody(), planCreateBody(10, true)} {
		if rec := planServiceHTTP(t, h, actor, http.MethodPost, PlansPath, body); rec.Code != http.StatusNotFound {
			t.Errorf("create = %d, want 404", rec.Code)
		}
	}
	if n := planRowCount(t, f.st, "payments.plan"); n != 0 {
		t.Errorf("refused requests created %d plans", n)
	}
}

func assertRegistryPlanAccessDenied(t *testing.T, h http.Handler, actor auth.Principal) {
	t.Helper()
	draft := createPlanThroughHTTP(t, h, planOwner(), planCreateBody(10, true))
	path := "/api/v1/plans/" + draft.Reference
	for _, target := range []string{path, planListPath("TP-1")} {
		if rec := planServiceHTTP(t, h, actor, http.MethodGet, target, ""); rec.Code != http.StatusNotFound {
			t.Errorf("read %s = %d, want 404", target, rec.Code)
		}
	}
	for _, action := range []string{"submission", "withdrawal"} {
		draft := createPlanThroughHTTP(t, h, planOwner(), planCreateBody(10, true))
		path := "/api/v1/plans/" + draft.Reference
		rec := planServiceHTTP(t, h, actor, http.MethodPost, path+"/"+action, "{}")
		if rec.Code != http.StatusNotFound {
			t.Errorf("%s = %d, want 404", action, rec.Code)
		}
		assertOwnerPlanUnchanged(t, h, draft)
	}
	allowed := planServiceHTTP(t, h, planOfficer(), http.MethodPost, path+"/withdrawal", "{}")
	if decodePlanResponse(t, allowed, http.StatusOK).State != PlanStateWithdrawn {
		t.Fatal("officer did not withdraw the draft")
	}
}

func assertOwnerPlanUnchanged(t *testing.T, h http.Handler, before Plan) {
	t.Helper()
	read := planServiceHTTP(t, h, planOwner(), http.MethodGet, "/api/v1/plans/"+before.Reference, "")
	got := decodePlanResponse(t, read, http.StatusOK)
	if got.State != before.State || got.Revision != before.Revision {
		t.Errorf("owner sees %s revision %d, want %s revision %d", got.State, got.Revision, before.State, before.Revision)
	}
}
