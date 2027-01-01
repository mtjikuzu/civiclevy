package payments

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/audit"
	"github.com/mtjikuzu/civiclevy/internal/auth"
	"github.com/mtjikuzu/civiclevy/internal/clock"
	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/domain"
	"github.com/mtjikuzu/civiclevy/internal/paymentcontract"
)

func watchFixtureWithDefaultAction(t *testing.T, action string) watchFixture {
	t.Helper()
	f := newWatchFixture(t)
	pack := *f.pack
	pack.Payments.Plans.DefaultAction = action
	f.pack = &pack
	return f
}

func newTerminationServiceFixture(t *testing.T) *planServiceFixture {
	t.Helper()
	f := newPlanServiceFixture(t, "8000.00")
	pack := *f.pack
	pack.Payments.Plans.DefaultAction = countrypack.PlanDefaultPropose
	f.pack = &pack
	f.svc.pack = &pack
	setTerminationServiceClock(t, f, "2027-01-16")
	return f
}

func setTerminationServiceClock(t *testing.T, f *planServiceFixture, day string) {
	t.Helper()
	c := clock.NewFixedClock(watchDay(t, day))
	f.clock = c
	f.svc.clock = c
	f.svc.writer = audit.NewWriter(c)
	f.svc.approvals = NewApprovalService(f.st, f.pack, c)
}

func terminationCount(t *testing.T, st *Store) int {
	t.Helper()
	var count int
	err := st.QueryRow(t.Context(), `SELECT count(*) FROM payments.plan_termination
		WHERE plan_reference = $1`, watchPlanRef).Scan(&count)
	if err != nil {
		t.Fatal(err)
	}
	return count
}

func latestPlanTermination(t *testing.T, st *Store) (string, string, string) {
	t.Helper()
	var reference, state, decisionReason string
	err := st.QueryRow(t.Context(), `SELECT reference, state, COALESCE(decision_reason, '')
		FROM payments.plan_termination ORDER BY created_at DESC, reference DESC LIMIT 1`).
		Scan(&reference, &state, &decisionReason)
	if err != nil {
		t.Fatal(err)
	}
	return reference, state, decisionReason
}

func assertPlanDefaultedEvent(t *testing.T, st *Store) {
	t.Helper()
	var schema, reference, instalment, due, amount, graceUntil, defaultedOn string
	err := st.QueryRow(t.Context(), `SELECT data->>'schema_id', data->>'reference',
		data->>'instalment_number', data->>'due_date', data->>'amount',
		data->>'grace_until', data->>'defaulted_on'
		FROM payments.outbox WHERE event_type = $1 AND subject = $2`,
		PlanDefaultedType, watchPlanRef).Scan(&schema, &reference, &instalment,
		&due, &amount, &graceUntil, &defaultedOn)
	if err != nil || schema != SchemaPlanDefaulted || reference != watchPlanRef ||
		instalment != "1" || due != "2027-01-01" || amount != "105.00" ||
		graceUntil != "2027-01-15" || defaultedOn != "2027-01-16" {
		t.Fatalf("defaulted payload = %q/%q/%q/%q/%q/%q/%q, %v",
			schema, reference, instalment, due, amount, graceUntil, defaultedOn, err)
	}
}

func assertPlanTerminatedEvent(t *testing.T, st *Store, planReference, wantPenalty string) {
	t.Helper()
	var raw []byte
	err := st.QueryRow(t.Context(), `SELECT data FROM payments.outbox
		WHERE subject = $1 AND event_type = $2`,
		planReference, paymentcontract.TypePrefix+PlanTerminatedAction).Scan(&raw)
	if err != nil {
		t.Fatalf("plan_terminated outbox event: %v", err)
	}
	var payload paymentcontract.PlanTerminated
	if err := json.Unmarshal(raw, &payload); err != nil {
		t.Fatalf("decode plan_terminated payload: %v", err)
	}
	if payload.SchemaID != SchemaPlanTerminated || payload.SchemaVersion != 1 ||
		payload.PlanReference != planReference || payload.Penalty == nil ||
		*payload.Penalty != wantPenalty {
		t.Fatalf("plan_terminated payload = %+v, want penalty %s", payload, wantPenalty)
	}
}

func TestPlanDefaultSendsNothingInsideGraceAndTerminatesAfter(t *testing.T) {
	t.Parallel()
	f := newWatchFixture(t)
	f.seedPlan(t, []string{"2027-01-01"}, []string{watchLiabilityOne})
	f.seedFact(t, watchLiabilityOne, "2027-01-01", liabilitySettlementOpen, 1, watchDay(t, watchBaseDay))
	runWatch(t, f, "2027-01-02", "plan-default-grace")
	runWatch(t, f, "2027-01-14", "plan-default-inside")
	state, _ := watchPlanState(t, f.store)
	if state != PlanStateInGrace || terminationCount(t, f.store) != 0 ||
		watchCount(t, f.store, PlanDefaultedType) != 0 ||
		watchCount(t, f.store, paymentcontract.TypePrefix+PlanTerminatedAction) != 0 {
		t.Fatalf("inside grace state=%s, termination=%d", state, terminationCount(t, f.store))
	}
	runWatch(t, f, "2027-01-16", "plan-default-after")
	state, _ = watchPlanState(t, f.store)
	if state != PlanStateTerminating || terminationCount(t, f.store) != 1 ||
		watchCount(t, f.store, PlanDefaultedType) != 1 ||
		watchCount(t, f.store, paymentcontract.TypePrefix+PlanTerminatedAction) != 1 {
		t.Fatalf("after grace state=%s, terminations=%d", state, terminationCount(t, f.store))
	}
	assertPlanDefaultedEvent(t, f.store)
	assertPlanTerminatedEvent(t, f.store, watchPlanRef, "200.00")
}

func TestPlanDefaultJobRunTwiceCreatesOneTermination(t *testing.T) {
	t.Parallel()
	f := newWatchFixture(t)
	f.seedPlan(t, []string{"2027-01-01"}, []string{watchLiabilityOne})
	f.seedFact(t, watchLiabilityOne, "2027-01-01", liabilitySettlementOpen, 1, watchDay(t, watchBaseDay))
	runWatch(t, f, "2027-01-02", "plan-default-first-grace")
	runWatch(t, f, "2027-01-16", "plan-default-first")
	runWatch(t, f, "2027-01-16", "plan-default-second")
	if got := terminationCount(t, f.store); got != 1 {
		t.Fatalf("terminations = %d, want 1", got)
	}
	if got := watchCount(t, f.store, paymentcontract.TypePrefix+PlanTerminatedAction); got != 1 {
		t.Fatalf("plan_terminated events = %d, want 1", got)
	}
}

func TestPlanTerminationRecordsAcceleratedAmountOnUnwound(t *testing.T) {
	t.Parallel()
	f := newPlanServiceFixture(t, "8000.00")
	reference := "plan-unwound-1"
	row := storedPlan{
		Reference: reference, AccountReference: "ACC-1", RegistrationReference: "REG-1",
		TaxpayerReference: "TP-1", TaxType: "vat", Currency: f.pack.Currency,
		FractionalDigits: f.pack.FractionalDigits, Track: countrypack.PlanTrackStandard,
		TermMonths: 8, Method: PlanMethodAnnuity, ArrearsMinor: 800000, AcceptedTerms: true,
		TermsSHA256: strings.Repeat("a", 64), State: PlanStateTerminating, Maker: "maker-1",
		ApprovedBySystem: true, InstalmentLiabilityReferences: planInstalmentReferences(8),
		PackVersion: f.pack.Edition, Revision: 1,
		CreatedAt: f.clock.Now().UTC(), UpdatedAt: f.clock.Now().UTC(),
	}
	items := make([]storedPlanInstalment, 8)
	for index := range items {
		items[index] = storedPlanInstalment{
			PlanReference: reference, Number: index + 1, DueDate: "2027-01-01",
			CapitalMinor: 100000, InterestMinor: 0,
		}
	}
	err := f.st.WithTx(t.Context(), func(ctx context.Context, tx pgx.Tx) error {
		if insertErr := insertPlan(ctx, tx, row); insertErr != nil {
			return insertErr
		}
		return insertPlanInstalments(ctx, tx, items)
	})
	if err != nil {
		t.Fatal(err)
	}
	body := planUnwoundEventBody(t, reference, "JRN-1", "8000.00")
	err = f.st.WithTx(t.Context(), func(ctx context.Context, tx pgx.Tx) error {
		penalty := "200.00"
		_, appendErr := AppendInstruction(ctx, tx, f.clock.Now().UTC(), InstructionRequest{
			Message: PlanTerminatedAction, Reference: reference,
			Payload: planTerminatedPayload(Plan{Reference: reference}, &penalty),
		})
		return appendErr
	})
	if err != nil {
		t.Fatal(err)
	}
	consumePlanAnswer(t, f, planAnswerEvent("evt-plan-unwound", PlanUnwoundAction, reference, body))
	unwound, err := f.svc.Get(t.Context(), planOwner(), "req", reference)
	if err != nil {
		t.Fatal(err)
	}
	if unwound.State != PlanStateTerminated || unwound.AcceleratedAmount != "8000.00" ||
		unwound.Revision != 2 {
		t.Fatalf("unwound plan = %+v", unwound)
	}
	consumePlanAnswer(t, f, planAnswerEvent("evt-plan-unwound-again", PlanUnwoundAction, reference, body))
	consumePlanAnswer(t, f, planAnswerEvent("evt-plan-unwound-unknown", PlanUnwoundAction,
		"plan-missing", planUnwoundEventBody(t, "plan-missing", "JRN-X", "0.00")))
	again, err := f.svc.Get(t.Context(), planOwner(), "req", reference)
	if err != nil || again.Revision != 2 || again.State != PlanStateTerminated {
		t.Fatalf("redelivered unwound plan = %+v, %v", again, err)
	}
	var instructionState, instructionMessage string
	err = f.st.QueryRow(t.Context(), `SELECT state, message FROM payments.instruction
		WHERE reference = $1 AND message = $2`, reference, PlanTerminatedAction).
		Scan(&instructionState, &instructionMessage)
	if err != nil || instructionState != InstructionStateAnswered ||
		instructionMessage != PlanTerminatedAction {
		t.Fatalf("termination instruction = %q/%q, %v", instructionState, instructionMessage, err)
	}
}

func TestPlanDefaultProposeRequiresTwoOfficersAndSendsOnFinalApproval(t *testing.T) {
	t.Parallel()
	f := newTerminationServiceFixture(t)
	watch := watchFixture{store: f.st, pack: f.pack}
	watch.seedPlan(t, []string{"2027-01-01"}, []string{watchLiabilityOne})
	watch.seedFact(t, watchLiabilityOne, "2027-01-01", liabilitySettlementOpen, 1,
		watchDay(t, watchBaseDay))
	runWatch(t, watch, "2027-01-02", "plan-propose-grace")
	runWatch(t, watch, "2027-01-16", "plan-propose-default")
	termRef, termState, _ := latestPlanTermination(t, f.st)
	if termState != PlanTerminationProposed || planOutboxCount(t, f.st, PlanDefaultedType, watchPlanRef) != 1 ||
		planOutboxCount(t, f.st, paymentcontract.TypePrefix+PlanTerminatedAction, watchPlanRef) != 0 {
		t.Fatalf("proposed termination = %s/%s", termRef, termState)
	}
	h := NewPlanHandler(f.svc)
	path := strings.Replace(PlanTerminationDecisionPath, "{termination}", termRef, 1)
	first := planServiceHTTP(t, h, planSupervisor(), http.MethodPost, path,
		`{"revision":1,"decision":"approve"}`)
	if view := decodeTerminationView(t, first, http.StatusOK); view.State != PlanTerminationProposed {
		t.Fatalf("first vote termination = %+v", view)
	}
	if planOutboxCount(t, f.st, paymentcontract.TypePrefix+PlanTerminatedAction, watchPlanRef) != 0 {
		t.Fatal("plan_terminated sent before the second officer voted")
	}
	second := planServiceHTTP(t, h, planCommissioner(), http.MethodPost, path,
		`{"revision":1,"decision":"approve"}`)
	view := decodeTerminationView(t, second, http.StatusOK)
	if view.State != PlanTerminationApproved || view.DecidedBy != "commissioner-1" ||
		view.Revision != 2 {
		t.Fatalf("approved termination = %+v", view)
	}
	assertPlanTerminatedEvent(t, f.st, watchPlanRef, "200.00")
}

func decodeTerminationView(t *testing.T, rec *httptest.ResponseRecorder,
	wantStatus int,
) PlanTermination {
	t.Helper()
	if rec.Code != wantStatus {
		t.Fatalf("status = %d, want %d; body=%s", rec.Code, wantStatus, rec.Body)
	}
	var term PlanTermination
	if err := json.Unmarshal(rec.Body.Bytes(), &term); err != nil {
		t.Fatalf("decode termination %s: %v", rec.Body, err)
	}
	return term
}

func TestPlanDefaultProposeCancelsWhenArrearsPaid(t *testing.T) {
	t.Parallel()
	f := watchFixtureWithDefaultAction(t, countrypack.PlanDefaultPropose)
	f.seedPlan(t, []string{"2027-01-01"}, []string{watchLiabilityOne})
	f.seedFact(t, watchLiabilityOne, "2027-01-01", liabilitySettlementOpen, 1, watchDay(t, watchBaseDay))
	runWatch(t, f, "2027-01-02", "plan-propose-cancel-grace")
	runWatch(t, f, "2027-01-16", "plan-propose-cancel-default")
	if _, state, _ := latestPlanTermination(t, f.store); state != PlanTerminationProposed {
		t.Fatalf("termination before payment = %s", state)
	}
	f.seedFact(t, watchLiabilityOne, "2027-01-01", liabilitySettlementSettled, 2, watchDay(t, "2027-01-17"))
	runWatch(t, f, "2027-01-17", "plan-propose-cancel-paid")
	state, _ := watchPlanState(t, f.store)
	_, termState, reason := latestPlanTermination(t, f.store)
	if state != PlanStateActive || termState != PlanTerminationCancel ||
		reason != planTerminationReasonPaid {
		t.Fatalf("after payment plan=%s termination=%s/%s", state, termState, reason)
	}
	if got := watchCount(t, f.store, paymentcontract.TypePrefix+PlanTerminatedAction); got != 0 {
		t.Fatalf("plan_terminated sent after arrears paid: %d", got)
	}
}

func TestPlanDefaultApprovalCancelsWhenArrearsPaidBeforeInstruction(t *testing.T) {
	t.Parallel()
	f := newTerminationServiceFixture(t)
	watch := watchFixture{store: f.st, pack: f.pack}
	watch.seedPlan(t, []string{"2027-01-01"}, []string{watchLiabilityOne})
	watch.seedFact(t, watchLiabilityOne, "2027-01-01", liabilitySettlementOpen, 1,
		watchDay(t, watchBaseDay))
	runWatch(t, watch, "2027-01-02", "plan-approve-cancel-grace")
	runWatch(t, watch, "2027-01-16", "plan-approve-cancel-default")
	termRef, _, _ := latestPlanTermination(t, f.st)
	watch.seedFact(t, watchLiabilityOne, "2027-01-01", liabilitySettlementSettled, 2,
		watchDay(t, "2027-01-17"))
	setTerminationServiceClock(t, f, "2027-01-17")
	h := NewPlanHandler(f.svc)
	path := strings.Replace(PlanTerminationDecisionPath, "{termination}", termRef, 1)
	first := planServiceHTTP(t, h, planSupervisor(), http.MethodPost, path,
		`{"decision":"approve","revision":1}`)
	if got := decodeTerminationView(t, first, http.StatusOK).State; got != PlanTerminationProposed {
		t.Fatalf("after first vote = %s", got)
	}
	second := planServiceHTTP(t, h, planCommissioner(), http.MethodPost, path,
		`{"decision":"approve","revision":1}`)
	if got := decodeTerminationView(t, second, http.StatusOK); got.State != PlanTerminationCancel {
		t.Fatalf("after final vote = %+v", got)
	}
	state, _ := watchPlanState(t, f.st)
	if state != PlanStateActive || watchCount(t, f.st, paymentcontract.TypePrefix+PlanTerminatedAction) != 0 {
		t.Fatalf("plan after approval cancellation = %s, events=%d", state,
			watchCount(t, f.st, paymentcontract.TypePrefix+PlanTerminatedAction))
	}
}

type terminationHTTPFixture struct {
	f      *planServiceFixture
	h      http.Handler
	active Plan
	term   PlanTermination
	path   string
}

func newTerminationHTTPFixture(t *testing.T) terminationHTTPFixture {
	t.Helper()
	f := newPlanServiceFixture(t, "5000.00")
	h := NewPlanHandler(f.svc)
	active := activePlanThroughHTTP(t, f)
	proposed := planServiceHTTP(t, h, planOfficer(), http.MethodPost,
		"/api/v1/plans/"+active.Reference+"/terminations",
		`{"reason":"Arrears remain unpaid after grace."}`)
	term := decodeTerminationView(t, proposed, http.StatusCreated)
	if term.State != PlanTerminationProposed || term.PlanReference != active.Reference ||
		term.Maker != "payments-officer-1" || term.Reason != "Arrears remain unpaid after grace." {
		t.Fatalf("proposed termination = %+v", term)
	}
	plan, err := f.svc.Get(t.Context(), planOwner(), "req", active.Reference)
	if err != nil || plan.State != PlanStateTerminating {
		t.Fatalf("plan after proposal = %+v, %v", plan, err)
	}
	path := strings.Replace(PlanTerminationDecisionPath, "{termination}", term.Reference, 1)
	return terminationHTTPFixture{f: f, h: h, active: active, term: term, path: path}
}

func TestPlanTerminationHTTPProposalGuards(t *testing.T) {
	t.Parallel()
	f := newPlanServiceFixture(t, "5000.00")
	h := NewPlanHandler(f.svc)
	active := activePlanThroughHTTP(t, f)
	forbidden := planServiceHTTP(t, h, planOwner(), http.MethodPost,
		"/api/v1/plans/"+active.Reference+"/terminations", `{}`)
	assertPlanProblem(t, forbidden, http.StatusForbidden, planRolesPointer,
		string(domain.ReasonRoleMissing))
	missingPlan := planServiceHTTP(t, h, planOfficer(), http.MethodPost,
		"/api/v1/plans/plan-missing/terminations", `{}`)
	if missingPlan.Code != http.StatusNotFound {
		t.Fatalf("proposal for missing plan = %d %s", missingPlan.Code, missingPlan.Body)
	}
	malformed := planServiceHTTP(t, h, planOfficer(), http.MethodPost,
		"/api/v1/plans/"+active.Reference+"/terminations", `{`)
	if malformed.Code != http.StatusBadRequest {
		t.Fatalf("malformed proposal = %d %s", malformed.Code, malformed.Body)
	}
	if _, err := f.svc.ProposeTermination(t.Context(), planOfficer(), "req", "",
		PlanTerminationRequest{}); !errors.Is(err, domain.ErrNotFound) {
		t.Fatalf("empty plan proposal = %v", err)
	}
	if _, err := f.svc.DecideTermination(t.Context(), planSupervisor(), "req", "",
		PlanTerminationDecisionRequest{Decision: PlanDecisionApprove}); !errors.Is(err, domain.ErrNotFound) {
		t.Fatalf("empty termination decision = %v", err)
	}
}

func TestPlanTerminationHTTPDecisionGuards(t *testing.T) {
	t.Parallel()
	fx := newTerminationHTTPFixture(t)
	malformedDecision := planServiceHTTP(t, fx.h, planSupervisor(), http.MethodPost, fx.path, `{`)
	if malformedDecision.Code != http.StatusBadRequest {
		t.Fatalf("malformed decision = %d %s", malformedDecision.Code, malformedDecision.Body)
	}
	unknown := planServiceHTTP(t, fx.h, planSupervisor(), http.MethodPost,
		strings.Replace(PlanTerminationDecisionPath, "{termination}", "planterm-missing", 1),
		`{"decision":"approve","revision":1}`)
	if unknown.Code != http.StatusNotFound || planDecodeProblem(t, unknown).Status != http.StatusNotFound {
		t.Fatalf("unknown termination = %d %s", unknown.Code, unknown.Body)
	}
	for _, body := range []string{
		`{"decision":"approve","revision":-1}`,
		`{"decision":"maybe","revision":1}`,
		`{"decision":"approve","revision":9}`,
	} {
		rec := planServiceHTTP(t, fx.h, planSupervisor(), http.MethodPost, fx.path, body)
		if rec.Code != http.StatusUnprocessableEntity && rec.Code != http.StatusConflict {
			t.Fatalf("invalid decision %s = %d %s", body, rec.Code, rec.Body)
		}
	}
	noReason := planServiceHTTP(t, fx.h, planSupervisor(), http.MethodPost, fx.path,
		`{"decision":"reject","revision":1}`)
	assertPlanProblem(t, noReason, http.StatusUnprocessableEntity, planReasonPointer, planReasonRequired)
	otherOfficer := auth.Principal{ID: "payments-officer-2", Roles: []auth.Role{RolePaymentsOfficer},
		Office: "A", Offices: []auth.Office{"A"}}
	wrongReject := planServiceHTTP(t, fx.h, otherOfficer, http.MethodPost, fx.path,
		`{"decision":"reject","reason":"Not in the band.","revision":1}`)
	assertPlanProblem(t, wrongReject, http.StatusForbidden, approvalRolesPointer,
		string(domain.ReasonRoleNotInBand))
}

func TestPlanTerminationHTTPProposalRejection(t *testing.T) {
	t.Parallel()
	fx := newTerminationHTTPFixture(t)
	rejected := planServiceHTTP(t, fx.h, planSupervisor(), http.MethodPost, fx.path,
		`{"decision":"reject","reason":"Plan is affordable.","revision":1}`)
	view := decodeTerminationView(t, rejected, http.StatusOK)
	if view.State != PlanTerminationRejected || view.DecidedBy != "supervisor-1" || view.Revision != 2 {
		t.Fatalf("rejected termination = %+v", view)
	}
	plan, err := fx.f.svc.Get(t.Context(), planOwner(), "req", fx.active.Reference)
	if err != nil || plan.State != PlanStateActive {
		t.Fatalf("plan after rejection = %+v, %v", plan, err)
	}
	closed := planServiceHTTP(t, fx.h, planSupervisor(), http.MethodPost, fx.path,
		`{"decision":"reject","reason":"Again.","revision":2}`)
	assertPlanProblem(t, closed, http.StatusConflict, planStatePointer,
		string(domain.ReasonPlanNotActive))
}

func TestPlanTerminationMakerCannotDecideAndInactivePlanRefused(t *testing.T) {
	t.Parallel()
	f := newPlanServiceFixture(t, "5000.00")
	h := NewPlanHandler(f.svc)
	active := activePlanThroughHTTP(t, f)
	proposer := planSupervisor()
	proposer.Roles = append(proposer.Roles, RolePaymentsOfficer)
	rec := planServiceHTTP(t, h, proposer, http.MethodPost,
		"/api/v1/plans/"+active.Reference+"/terminations", `{}`)
	term := decodeTerminationView(t, rec, http.StatusCreated)
	path := strings.Replace(PlanTerminationDecisionPath, "{termination}", term.Reference, 1)
	self := planServiceHTTP(t, h, planSupervisor(), http.MethodPost, path,
		`{"decision":"approve","revision":1}`)
	assertPlanProblem(t, self, http.StatusForbidden, planTerminationMakerPointer,
		string(domain.ReasonMakerIsApprover))
	wrongRole := planServiceHTTP(t, h, planOfficer(), http.MethodPost, path,
		`{"decision":"approve","revision":1}`)
	assertPlanProblem(t, wrongRole, http.StatusForbidden, approvalRolesPointer,
		string(domain.ReasonRoleNotInBand))
	secondSupervisor := auth.Principal{ID: "supervisor-2", Roles: []auth.Role{auth.RoleSupervisor},
		Office: "A", Offices: []auth.Office{"A"}}
	first := planServiceHTTP(t, h, secondSupervisor, http.MethodPost, path,
		`{"decision":"approve","revision":1}`)
	if got := decodeTerminationView(t, first, http.StatusOK).State; got != PlanTerminationProposed {
		t.Fatalf("after first vote = %s", got)
	}
	second := planServiceHTTP(t, h, planCommissioner(), http.MethodPost, path,
		`{"decision":"approve","revision":1}`)
	if got := decodeTerminationView(t, second, http.StatusOK); got.State != PlanTerminationApproved {
		t.Fatalf("after second vote = %+v", got)
	}
	assertPlanTerminatedEvent(t, f.st, active.Reference, "200.00")
	draft := createPlanThroughHTTP(t, h, planOwner(), planCreateBody(10, true))
	notActive := planServiceHTTP(t, h, planOfficer(), http.MethodPost,
		"/api/v1/plans/"+draft.Reference+"/terminations", `{}`)
	assertPlanProblem(t, notActive, http.StatusConflict, planStatePointer,
		string(domain.ReasonPlanNotActive))
}

func TestPlanTerminationRequiresManagePayments(t *testing.T) {
	t.Parallel()
	f := newPlanServiceFixture(t, "5000.00")
	h := NewPlanHandler(f.svc)
	active := activePlanThroughHTTP(t, f)
	path := "/api/v1/plans/" + active.Reference + "/terminations"
	for _, role := range []auth.Role{auth.RoleMaker, auth.RoleChecker, auth.RoleSupervisor, RoleRefundOfficer} {
		actor := auth.Principal{ID: domain.PrincipalID(role), Roles: []auth.Role{role}}
		rec := planServiceHTTP(t, h, actor, http.MethodPost, path, "{}")
		assertOwnerPlanUnchanged(t, h, active)
		assertPlanProblem(t, rec, http.StatusForbidden, planRolesPointer, string(domain.ReasonRoleMissing))
	}
	decodeTerminationView(t, planServiceHTTP(t, h, planOfficer(), http.MethodPost, path, "{}"), http.StatusCreated)
}
