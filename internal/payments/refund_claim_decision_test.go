package payments

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/mtjikuzu/civiclevy/internal/api"
	"github.com/mtjikuzu/civiclevy/internal/audit"
	"github.com/mtjikuzu/civiclevy/internal/auth"
	"github.com/mtjikuzu/civiclevy/internal/clock"
	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/domain"
	"github.com/mtjikuzu/civiclevy/internal/idempotency"
	"github.com/mtjikuzu/civiclevy/internal/paymentcontract"
)

const (
	refundApprovalTestAmount = "110.00"
	refundBandedTestAmount   = "60000.00"
	refundApprovalReason     = "Amount and destination checked."
	refundRecommendationWhy  = "Credit and destination are verified."
)

type refundApprovalRuntime struct {
	store    *Store
	pack     *countrypack.Pack
	clock    clock.Clock
	handler  http.Handler
	consumer *AnswerConsumer
	payout   string
}

func newRefundApprovalRuntime(t *testing.T, amount string, held bool) *refundApprovalRuntime {
	t.Helper()
	registry := payoutRegistry()
	svc := payoutTestService(t, registry, payoutTestStepUp{valid: payoutTestCode})
	account := createPayoutTestAccount(t, svc)
	verifyRefundDestination(t, svc, account.Reference)
	ledger := &reservationLedger{refundTestLedger: refundLedger(svc.pack.Currency)}
	ledger.balance.RefundableNetCredit = amount
	if held {
		ledger.credit.Credits = []ReservableCreditLot{{Held: true, CreditReference: holdRef}}
		ledger.credit.Free = "0.00"
		ledger.credit.Held = amount
		ledger.credit.Reservable = amount
	} else {
		ledger.credit.Reservable, ledger.credit.Free = amount, amount
	}
	svc.pack.Payments.Risk.AutomaticBand = "100.00"
	svc.pack.Payments.Risk.StructuringBand = "1000000.00"
	if _, err := svc.store.Exec(t.Context(), `INSERT INTO payments.refund_claim
		(reference, taxpayer, account_reference, tax_type, payout_account_reference,
		 amount_minor, currency, fractional_digits, intake, state, refusal_reason,
		 requested_by, created_at, pack_version, revision)
		VALUES ('RFC-EARLIER', $1, $2, 'vat', $3, 1000, $4, $5,
		 'claim', 'refused', 'journal_lock_active', 'owner', $6, $7, 1)`,
		payoutTestTaxpayer, refundTestAccount, account.Reference,
		svc.pack.Currency, svc.pack.FractionalDigits,
		svc.clock.Now().Add(-48*time.Hour), svc.pack.Edition); err != nil {
		t.Fatalf("seed earlier claim: %v", err)
	}
	h := NewRefundClaimHandler(svc.store, svc.pack, svc.clock, registry, ledger)
	return &refundApprovalRuntime{
		store: svc.store, pack: svc.pack, clock: svc.clock, handler: h,
		payout:   account.Reference,
		consumer: NewAnswerConsumer(svc.store, svc.clock, RefundAnswerHandlers(ledger, svc.clock, svc.pack, registry, &stubFilingFacts{})),
	}
}

func (rt *refundApprovalRuntime) open(t *testing.T, actor auth.Principal, amount string) RefundClaim {
	t.Helper()
	rec := payoutHTTP(t, rt.handler, actor, http.MethodPost, refundTestPath,
		fmt.Sprintf(`{"amount":%q,"payout_account_reference":%q}`, amount, rt.payout))
	if rec.Code != http.StatusCreated {
		t.Fatalf("open claim = %d %s", rec.Code, rec.Body)
	}
	var claim RefundClaim
	if err := json.Unmarshal(rec.Body.Bytes(), &claim); err != nil {
		t.Fatalf("decode claim: %v", err)
	}
	return claim
}

func (rt *refundApprovalRuntime) reserve(t *testing.T, claim RefundClaim) RefundClaim {
	t.Helper()
	if claim.State == refundVerifying {
		return claim
	}
	consumeRefundReply(t, rt, reservedTestEvent(claim, claim.Amount))
	return rt.readClaim(t, refundOfficer("reader"), claim.Reference)
}

func (rt *refundApprovalRuntime) readClaim(t *testing.T, actor auth.Principal, ref string) RefundClaim {
	t.Helper()
	rec := payoutHTTP(t, rt.handler, actor, http.MethodGet, "/api/v1/refund-claims/"+ref, "")
	if rec.Code != http.StatusOK {
		t.Fatalf("read claim = %d %s", rec.Code, rec.Body)
	}
	var claim RefundClaim
	if err := json.Unmarshal(rec.Body.Bytes(), &claim); err != nil {
		t.Fatalf("decode claim: %v", err)
	}
	return claim
}

func (rt *refundApprovalRuntime) recommend(t *testing.T, actor auth.Principal, ref, rationale string) RefundClaim {
	t.Helper()
	body, _ := json.Marshal(RefundRecommendationRequest{Rationale: rationale})
	rec := payoutHTTP(t, rt.handler, actor, http.MethodPost, refundApprovalRoute(ref, "recommendation"), string(body))
	if rec.Code != http.StatusOK {
		t.Fatalf("recommend = %d %s", rec.Code, rec.Body)
	}
	var claim RefundClaim
	if err := json.Unmarshal(rec.Body.Bytes(), &claim); err != nil {
		t.Fatalf("decode claim: %v", err)
	}
	return claim
}

func (rt *refundApprovalRuntime) decide(t *testing.T, actor auth.Principal, ref string, req RefundDecisionRequest) RefundClaim {
	t.Helper()
	body, _ := json.Marshal(req)
	rec := payoutHTTP(t, rt.handler, actor, http.MethodPost, refundApprovalRoute(ref, "decision"), string(body))
	if rec.Code != http.StatusOK {
		t.Fatalf("decide = %d %s", rec.Code, rec.Body)
	}
	var claim RefundClaim
	if err := json.Unmarshal(rec.Body.Bytes(), &claim); err != nil {
		t.Fatalf("decode claim: %v", err)
	}
	return claim
}

func refundApprovalRoute(ref, action string) string {
	return strings.Replace(RefundClaimPath, "{claim}", ref, 1) + "/" + action
}

func refundOfficer(id string) auth.Principal {
	return auth.Principal{ID: domain.PrincipalID(id), Roles: []auth.Role{auth.Role(RoleRefundOfficer)}}
}

func refundApprover(id string) auth.Principal {
	return auth.Principal{ID: domain.PrincipalID(id), Roles: []auth.Role{auth.Role(RoleRefundApprover)}}
}

func refundSupervisor(id string) auth.Principal {
	return auth.Principal{ID: domain.PrincipalID(id), Roles: []auth.Role{"supervisor"}}
}

func refundPaymentsRole(id string) auth.Principal {
	return auth.Principal{ID: domain.PrincipalID(id), Roles: []auth.Role{auth.Role(RolePaymentsOfficer)}}
}

func TestRefundApprovalRoutesGuardMethodPrincipalAndWiring(t *testing.T) {
	t.Parallel()
	h := NewRefundClaimHandler(nil, nil, nil, nil, nil)
	for _, action := range []string{"recommendation", "decision"} {
		path := refundApprovalRoute("RFC-1", action)
		assertPayoutHTTPProblem(t, h, auth.Principal{}, payoutHTTPProblemCase{
			method: http.MethodPost, path: path, body: "{}", status: http.StatusUnauthorized,
		})
		assertPayoutHTTPProblem(t, h, payoutOwner(), payoutHTTPProblemCase{
			method: http.MethodPost, path: path, body: "{}", status: http.StatusServiceUnavailable,
		})
		assertPayoutHTTPProblem(t, h, payoutOwner(), payoutHTTPProblemCase{
			method: http.MethodGet, path: path, status: http.StatusMethodNotAllowed,
		})
	}
}

func TestRefundRecommendationRequiresRoleStateAndRationale(t *testing.T) {
	t.Parallel()
	rt := newRefundApprovalRuntime(t, refundApprovalTestAmount, false)
	claim := rt.reserve(t, rt.open(t, payoutOwner(), refundApprovalTestAmount))
	path := refundApprovalRoute(claim.Reference, "recommendation")
	assertPayoutHTTPProblem(t, rt.handler, refundApprover("approver-1"), payoutHTTPProblemCase{
		method: http.MethodPost, path: path, body: `{"rationale":"why"}`, status: http.StatusForbidden,
		reason: string(domain.ReasonRoleMissing),
	})
	assertPayoutHTTPProblem(t, rt.handler, refundOfficer("officer-1"), payoutHTTPProblemCase{
		method: http.MethodPost, path: path, body: `{"rationale":" "}`, status: http.StatusUnprocessableEntity,
		reason: refundReasonRationaleRequired,
	})
	recommended := rt.recommend(t, refundOfficer("officer-1"), claim.Reference, refundRecommendationWhy)
	if recommended.State != refundPendingApproval || recommended.NextRole != RoleRefundApprover ||
		recommended.Remaining != 1 || recommended.Revision != claim.Revision+1 {
		t.Fatalf("recommended = %+v", recommended)
	}
	assertPayoutHTTPProblem(t, rt.handler, refundOfficer("officer-1"), payoutHTTPProblemCase{
		method: http.MethodPost, path: path, body: `{"rationale":"again"}`, status: http.StatusConflict,
		reason: string(domain.ReasonInvalidState),
	})
	assertPayoutHTTPProblem(t, rt.handler, refundOfficer("officer-1"), payoutHTTPProblemCase{
		method: http.MethodPost, path: path, body: "{", status: http.StatusBadRequest,
	})
}

func TestRefundDecisionRefusesMakerWrongRoleAndBadRequests(t *testing.T) {
	t.Parallel()
	rt := newRefundApprovalRuntime(t, refundApprovalTestAmount, false)
	claim := rt.reserve(t, rt.open(t, payoutOwner(), refundApprovalTestAmount))
	rt.recommend(t, refundOfficer("officer-1"), claim.Reference, refundRecommendationWhy)
	path := refundApprovalRoute(claim.Reference, "decision")
	assertPayoutHTTPProblem(t, rt.handler, refundOfficer("officer-1"), payoutHTTPProblemCase{
		method: http.MethodPost, path: path,
		body:   `{"decision":"approve","rationale":"` + refundApprovalReason + `"}`,
		status: http.StatusForbidden, reason: string(domain.ReasonMakerIsApprover),
	})
	assertPayoutHTTPProblem(t, rt.handler, refundPaymentsRole("payments-1"), payoutHTTPProblemCase{
		method: http.MethodPost, path: path,
		body:   `{"decision":"approve","rationale":"` + refundApprovalReason + `"}`,
		status: http.StatusForbidden, reason: string(domain.ReasonRoleNotInBand),
	})
	assertPayoutHTTPProblem(t, rt.handler, refundApprover("approver-1"), payoutHTTPProblemCase{
		method: http.MethodPost, path: path,
		body:   `{"decision":"maybe","rationale":"` + refundApprovalReason + `"}`,
		status: http.StatusUnprocessableEntity, reason: refundReasonDecisionUnknown,
	})
	assertPayoutHTTPProblem(t, rt.handler, refundApprover("approver-1"), payoutHTTPProblemCase{
		method: http.MethodPost, path: path,
		body:   `{"decision":"approve","rationale":" "}`,
		status: http.StatusUnprocessableEntity, reason: refundReasonRationaleRequired,
	})
	assertPayoutHTTPProblem(t, rt.handler, refundApprover("approver-1"), payoutHTTPProblemCase{
		method: http.MethodPost, path: path, body: "{", status: http.StatusBadRequest,
	})
	assertPayoutHTTPProblem(t, rt.handler, refundApprover("approver-1"), payoutHTTPProblemCase{
		method: http.MethodPost, path: refundApprovalRoute("RFC-missing", "decision"),
		body:   `{"decision":"approve","rationale":"` + refundApprovalReason + `"}`,
		status: http.StatusNotFound,
	})
}

func TestRefundDecisionRequiresPendingClaim(t *testing.T) {
	t.Parallel()
	rt := newRefundApprovalRuntime(t, refundApprovalTestAmount, false)
	claim := rt.reserve(t, rt.open(t, payoutOwner(), refundApprovalTestAmount))
	assertPayoutHTTPProblem(t, rt.handler, refundApprover("approver-1"), payoutHTTPProblemCase{
		method: http.MethodPost, path: refundApprovalRoute(claim.Reference, "decision"),
		body:   `{"decision":"approve","rationale":"` + refundApprovalReason + `"}`,
		status: http.StatusConflict, reason: string(domain.ReasonInvalidState),
	})
}

func TestRefundDecisionReplaysOneIdempotentVote(t *testing.T) {
	t.Parallel()
	rt := newRefundApprovalRuntime(t, refundApprovalTestAmount, false)
	claim := rt.reserve(t, rt.open(t, payoutOwner(), refundApprovalTestAmount))
	rt.recommend(t, refundOfficer("officer-1"), claim.Reference, refundRecommendationWhy)
	path := refundApprovalRoute(claim.Reference, "decision")
	body := `{"decision":"approve","rationale":"` + refundApprovalReason + `"}`
	first := payoutIdempotentHTTP(t, rt.handler, refundApprover("approver-1"), path, body, "approval-vote")
	second := payoutIdempotentHTTP(t, rt.handler, refundApprover("approver-1"), path, body, "approval-vote")
	if first.Code != http.StatusOK || second.Code != http.StatusOK || second.Body.String() != first.Body.String() {
		t.Fatalf("replayed vote = %d %s / %d %s", first.Code, first.Body, second.Code, second.Body)
	}
	var votes int
	if err := rt.store.QueryRow(t.Context(), `SELECT count(*) FROM payments.refund_claim_decision
		WHERE claim_reference=$1 AND decision='approve'`, claim.Reference).Scan(&votes); err != nil || votes != 1 {
		t.Fatalf("approval votes = %d, %v; want 1", votes, err)
	}
}

func payoutIdempotentHTTP(t *testing.T, h http.Handler, actor auth.Principal,
	path, body, key string,
) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, path, strings.NewReader(body))
	req = req.WithContext(auth.WithPrincipal(req.Context(), actor))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set(idempotency.HeaderKey, key)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec
}

func TestRefundDecisionRefusesUnknownDecisionAtPointer(t *testing.T) {
	t.Parallel()
	rt := newRefundApprovalRuntime(t, refundApprovalTestAmount, false)
	claim := rt.reserve(t, rt.open(t, payoutOwner(), refundApprovalTestAmount))
	rt.recommend(t, refundOfficer("officer-1"), claim.Reference, refundRecommendationWhy)
	rec := payoutHTTP(t, rt.handler, refundApprover("approver-1"), http.MethodPost,
		refundApprovalRoute(claim.Reference, "decision"),
		`{"decision":"increase","rationale":"`+refundApprovalReason+`"}`)
	if rec.Code != http.StatusUnprocessableEntity ||
		!strings.Contains(rec.Body.String(), `"pointer":"/decision"`) ||
		!strings.Contains(rec.Body.String(), refundReasonDecisionUnknown) {
		t.Fatalf("unknown decision = %d %s", rec.Code, rec.Body)
	}
}

func TestRefundBandedApprovalCompletesAndEmitsApprovedInstruction(t *testing.T) {
	t.Parallel()
	rt := newRefundApprovalRuntime(t, refundBandedTestAmount, false)
	claim := rt.reserve(t, rt.open(t, payoutOwner(), refundBandedTestAmount))
	recommended := rt.recommend(t, refundOfficer("officer-1"), claim.Reference, refundRecommendationWhy)
	if recommended.State != refundPendingApproval || recommended.NextRole != RoleRefundApprover {
		t.Fatalf("recommended = %+v", recommended)
	}
	first := rt.decide(t, refundApprover("approver-1"), claim.Reference,
		RefundDecisionRequest{Decision: RefundDecisionApprove, Rationale: refundApprovalReason})
	if first.State != refundPendingApproval || first.NextRole != "supervisor" || first.Remaining != 1 {
		t.Fatalf("first approval = %+v", first)
	}
	read := rt.readClaim(t, payoutOwner(), claim.Reference)
	if read.State != refundPendingApproval || read.NextRole != "supervisor" || read.Remaining != 1 {
		t.Fatalf("pending read = %+v", read)
	}
	assertPayoutHTTPProblem(t, rt.handler, refundApprover("approver-1"), payoutHTTPProblemCase{
		method: http.MethodPost, path: refundApprovalRoute(claim.Reference, "decision"),
		body: `{"decision":"approve","rationale":"repeat"}`, status: http.StatusConflict,
		reason: string(domain.ReasonAlreadyVoted),
	})
	assertPayoutHTTPProblem(t, rt.handler, refundPaymentsRole("payments-1"), payoutHTTPProblemCase{
		method: http.MethodPost, path: refundApprovalRoute(claim.Reference, "decision"),
		body: `{"decision":"approve","rationale":"wrong role"}`, status: http.StatusForbidden,
		reason: string(domain.ReasonRoleNotInBand),
	})
	last := rt.decide(t, refundSupervisor("supervisor-1"), claim.Reference,
		RefundDecisionRequest{Decision: RefundDecisionApprove, Rationale: "Second level checked."})
	if last.State != refundApproved || last.NextRole != "" || last.Remaining != 0 {
		t.Fatalf("last approval = %+v", last)
	}
	assertRefundApprovedInstruction(t, rt, claim)
	assertRefundDecisionRows(t, rt, claim.Reference)
	assertRefundApprovalClosed(t, rt, claim.Reference)
}

func assertRefundApprovedInstruction(t *testing.T, rt *refundApprovalRuntime, claim RefundClaim) {
	t.Helper()
	var reference, amount, state string
	err := rt.store.QueryRow(t.Context(), `SELECT state FROM payments.instruction
		WHERE message='refund_approved' AND reference=$1`, claim.Reference).Scan(&state)
	if err != nil || state != InstructionStateSent {
		t.Fatalf("refund_approved instruction state = %q, %v", state, err)
	}
	err = rt.store.QueryRow(t.Context(), `SELECT data->>'refund_reference', data->>'amount'
		FROM payments.outbox WHERE event_type='io.civiclevy.payments.refund_approved' AND subject=$1`,
		claim.Reference).Scan(&reference, &amount)
	if err != nil || reference != claim.Reference || amount != refundBandedTestAmount {
		t.Fatalf("refund_approved outbox = %q %q, %v", reference, amount, err)
	}
	var events, decided int
	err = rt.store.QueryRow(t.Context(), `SELECT
		count(*) FILTER (WHERE event_type='io.civiclevy.payments.refund_approved'),
		count(*) FILTER (WHERE event_type=$2 AND subject=$1 AND data->>'state'='approved')
		FROM payments.outbox WHERE subject=$1`, claim.Reference,
		paymentsEventType(RefundClaimDecidedAction)).Scan(&events, &decided)
	if err != nil || events != 1 || decided != 1 {
		t.Fatalf("outbox events approved=%d decided=%d, %v", events, decided, err)
	}
}

func paymentsEventType(action string) string {
	return paymentcontract.TypePrefix + action
}

func assertRefundDecisionRows(t *testing.T, rt *refundApprovalRuntime, ref string) {
	t.Helper()
	rows, err := rt.store.Query(t.Context(), `SELECT decision, actor, role, rationale
		FROM payments.refund_claim_decision WHERE claim_reference=$1 ORDER BY id`, ref)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var decisions []string
	for rows.Next() {
		var decision, actor, role, rationale string
		if err := rows.Scan(&decision, &actor, &role, &rationale); err != nil {
			t.Fatal(err)
		}
		if strings.TrimSpace(rationale) == "" {
			t.Fatalf("decision %s has no rationale", decision)
		}
		decisions = append(decisions, decision)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	if len(decisions) != 3 || decisions[0] != refundDecisionRecommend ||
		decisions[1] != RefundDecisionApprove || decisions[2] != RefundDecisionApprove {
		t.Fatalf("decision rows = %v", decisions)
	}
}

func assertRefundApprovalClosed(t *testing.T, rt *refundApprovalRuntime, ref string) {
	t.Helper()
	var state string
	var closed bool
	err := rt.store.QueryRow(t.Context(), `SELECT state, closed_at IS NOT NULL FROM payments.approval
		WHERE target_kind='refund' AND target_reference=$1`, ref).Scan(&state, &closed)
	if err != nil || state != ApprovalClosed || !closed {
		t.Fatalf("approval state=%q closed=%t err=%v", state, closed, err)
	}
}

func TestRefundDecisionRejectReleasesReservationAndEmitsEvent(t *testing.T) {
	t.Parallel()
	rt := newRefundApprovalRuntime(t, refundApprovalTestAmount, false)
	claim := rt.reserve(t, rt.open(t, payoutOwner(), refundApprovalTestAmount))
	rt.recommend(t, refundOfficer("officer-1"), claim.Reference, refundRecommendationWhy)
	rejected := rt.decide(t, refundApprover("approver-1"), claim.Reference,
		RefundDecisionRequest{Decision: RefundDecisionReject, Rationale: "Destination is suspect."})
	if rejected.State != refundRejected || rejected.NextRole != "" {
		t.Fatalf("rejected = %+v", rejected)
	}
	var cancelled, decided int
	err := rt.store.QueryRow(t.Context(), `SELECT
		count(*) FILTER (WHERE event_type='io.civiclevy.payments.refund_cancelled' AND data->>'refund_reference'=$1),
		count(*) FILTER (WHERE event_type=$2 AND data->>'decision'='reject' AND data->>'state'='rejected')
		FROM payments.outbox WHERE subject=$1`, claim.Reference, paymentsEventType(RefundClaimDecidedAction)).
		Scan(&cancelled, &decided)
	if err != nil || cancelled != 1 || decided != 1 {
		t.Fatalf("reject outbox cancelled=%d decided=%d err=%v", cancelled, decided, err)
	}
	assertRefundApprovalClosed(t, rt, claim.Reference)
}

func TestRefundReturnForInformationReopensReviewAndKeepsVotesUnique(t *testing.T) {
	t.Parallel()
	rt := newRefundApprovalRuntime(t, refundBandedTestAmount, false)
	claim := rt.reserve(t, rt.open(t, payoutOwner(), refundBandedTestAmount))
	rt.recommend(t, refundOfficer("officer-1"), claim.Reference, refundRecommendationWhy)
	rt.decide(t, refundApprover("approver-1"), claim.Reference,
		RefundDecisionRequest{Decision: RefundDecisionApprove, Rationale: refundApprovalReason})
	returned := rt.decide(t, refundSupervisor("supervisor-1"), claim.Reference,
		RefundDecisionRequest{Decision: RefundDecisionReturnForInformation, Rationale: "Need bank evidence."})
	if returned.State != refundReserved || returned.NextRole != "" {
		t.Fatalf("returned = %+v", returned)
	}
	var returnedState string
	err := rt.store.QueryRow(t.Context(), `SELECT data->>'state' FROM payments.outbox
		WHERE event_type=$1 AND subject=$2 AND data->>'decision'='return_for_information'`,
		paymentsEventType(RefundClaimDecidedAction), claim.Reference).Scan(&returnedState)
	if err != nil || returnedState != refundReserved {
		t.Fatalf("return event state = %q, %v", returnedState, err)
	}
	assertRefundApprovalClosed(t, rt, claim.Reference)
	reopened := rt.recommend(t, refundOfficer("officer-2"), claim.Reference, "Evidence supplied.")
	if reopened.State != refundPendingApproval || reopened.NextRole != RoleRefundApprover {
		t.Fatalf("reopened = %+v", reopened)
	}
	var maker string
	if err := rt.store.QueryRow(t.Context(), `SELECT maker FROM payments.approval
		WHERE target_kind='refund' AND target_reference=$1`, claim.Reference).Scan(&maker); err != nil || maker != "officer-2" {
		t.Fatalf("reopened maker = %q, %v", maker, err)
	}
	assertPayoutHTTPProblem(t, rt.handler, refundOfficer("officer-2"), payoutHTTPProblemCase{
		method: http.MethodPost, path: refundApprovalRoute(claim.Reference, "decision"),
		body: `{"decision":"approve","rationale":"self"}`, status: http.StatusForbidden,
		reason: string(domain.ReasonMakerIsApprover),
	})
	assertPayoutHTTPProblem(t, rt.handler, refundApprover("approver-1"), payoutHTTPProblemCase{
		method: http.MethodPost, path: refundApprovalRoute(claim.Reference, "decision"),
		body: `{"decision":"approve","rationale":"again"}`, status: http.StatusConflict,
		reason: string(domain.ReasonAlreadyVoted),
	})
	second := rt.decide(t, refundApprover("approver-2"), claim.Reference,
		RefundDecisionRequest{Decision: RefundDecisionApprove, Rationale: "Evidence accepted."})
	if second.State != refundPendingApproval || second.NextRole != "supervisor" {
		t.Fatalf("second round = %+v", second)
	}
	approved := rt.decide(t, refundSupervisor("supervisor-2"), claim.Reference,
		RefundDecisionRequest{Decision: RefundDecisionApprove, Rationale: "Approved after evidence."})
	if approved.State != refundApproved {
		t.Fatalf("approved after return = %+v", approved)
	}
}

func TestRefundHeldVerifyingClaimCannotBeRecommendedOrDecided(t *testing.T) {
	t.Parallel()
	rt := newRefundApprovalRuntime(t, refundApprovalTestAmount, true)
	claim := rt.open(t, payoutOwner(), refundApprovalTestAmount)
	if claim.State != refundVerifying || claim.CreditReference == "" {
		t.Fatalf("verifying claim = %+v", claim)
	}
	assertPayoutHTTPProblem(t, rt.handler, refundOfficer("officer-1"), payoutHTTPProblemCase{
		method: http.MethodPost, path: refundApprovalRoute(claim.Reference, "recommendation"),
		body: `{"rationale":"` + refundRecommendationWhy + `"}`, status: http.StatusConflict,
		reason: string(domain.ReasonInvalidState),
	})
	assertPayoutHTTPProblem(t, rt.handler, refundApprover("approver-1"), payoutHTTPProblemCase{
		method: http.MethodPost, path: refundApprovalRoute(claim.Reference, "decision"),
		body: `{"decision":"approve","rationale":"` + refundApprovalReason + `"}`, status: http.StatusConflict,
		reason: string(domain.ReasonRefundHoldActive),
	})
}

func TestRefundDecisionStorageIsAppendOnlyAndGuardsMaker(t *testing.T) {
	t.Parallel()
	rt := newRefundApprovalRuntime(t, refundApprovalTestAmount, false)
	claim := rt.reserve(t, rt.open(t, payoutOwner(), refundApprovalTestAmount))
	rt.recommend(t, refundOfficer("officer-1"), claim.Reference, refundRecommendationWhy)
	if _, err := rt.store.Exec(t.Context(), `UPDATE payments.refund_claim_decision
		SET rationale='changed' WHERE claim_reference=$1`, claim.Reference); err == nil {
		t.Fatal("updated an immutable refund decision")
	}
	if _, err := rt.store.Exec(t.Context(), `DELETE FROM payments.refund_claim_decision
		WHERE claim_reference=$1`, claim.Reference); err == nil {
		t.Fatal("deleted an immutable refund decision")
	}
	var approvalID int64
	if err := rt.store.QueryRow(t.Context(), `SELECT id FROM payments.approval
		WHERE target_kind='refund' AND target_reference=$1`, claim.Reference).Scan(&approvalID); err != nil {
		t.Fatal(err)
	}
	_, err := rt.store.Exec(t.Context(), `INSERT INTO payments.refund_claim_decision
		(claim_reference, approval_id, actor, role, decision, rationale, decided_at)
		VALUES ($1, $2, 'officer-1', 'refund_approver', 'approve', 'maker vote', now())`,
		claim.Reference, approvalID)
	var pgErr *pgconn.PgError
	if !errors.As(err, &pgErr) || pgErr.Code != "23514" || !strings.Contains(pgErr.Message, "maker") {
		t.Fatalf("maker decision insert = %v", err)
	}
	rt.decide(t, refundApprover("approver-1"), claim.Reference,
		RefundDecisionRequest{Decision: RefundDecisionApprove, Rationale: refundApprovalReason})
	_, err = rt.store.Exec(t.Context(), `INSERT INTO payments.refund_claim_decision
		(claim_reference, approval_id, actor, role, decision, rationale, decided_at)
		VALUES ($1, $2, 'late-voter', 'supervisor', 'approve', 'late vote', now())`,
		claim.Reference, approvalID)
	if !errors.As(err, &pgErr) || pgErr.Code != "23514" || !strings.Contains(pgErr.Message, "closed") {
		t.Fatalf("closed review insert = %v", err)
	}
}

func TestRefundApprovalReturnRequiresRelevantStateSwitches(t *testing.T) {
	t.Parallel()
	rt := newRefundApprovalRuntime(t, refundApprovalTestAmount, false)
	claim := rt.reserve(t, rt.open(t, payoutOwner(), refundApprovalTestAmount))
	rt.recommend(t, refundOfficer("officer-1"), claim.Reference, refundRecommendationWhy)
	rt.decide(t, refundApprover("approver-1"), claim.Reference,
		RefundDecisionRequest{Decision: RefundDecisionApprove, Rationale: refundApprovalReason})
	// The claim is approved and no longer open for a second claim.
	rec := payoutHTTP(t, rt.handler, payoutOwner(), http.MethodPost, refundTestPath,
		fmt.Sprintf(`{"amount":%q,"payout_account_reference":%q}`, refundApprovalTestAmount, rt.payout))
	if rec.Code != http.StatusConflict || !strings.Contains(rec.Body.String(), string(domain.ReasonClaimAlreadyOpen)) {
		t.Fatalf("second claim after approval = %d %s", rec.Code, rec.Body)
	}
}

func TestRefundDecisionRefusesClosedOrMissingReview(t *testing.T) {
	t.Parallel()
	closed := newRefundApprovalRuntime(t, refundApprovalTestAmount, false)
	closedClaim := closed.reserve(t, closed.open(t, payoutOwner(), refundApprovalTestAmount))
	closed.recommend(t, refundOfficer("officer-1"), closedClaim.Reference, refundRecommendationWhy)
	if _, err := closed.store.Exec(t.Context(), `UPDATE payments.approval
		SET state='closed', closed_at=now() WHERE target_kind='refund' AND target_reference=$1`,
		closedClaim.Reference); err != nil {
		t.Fatal(err)
	}
	assertPayoutHTTPProblem(t, closed.handler, refundApprover("approver-1"), payoutHTTPProblemCase{
		method: http.MethodPost, path: refundApprovalRoute(closedClaim.Reference, "decision"),
		body:   `{"decision":"approve","rationale":"` + refundApprovalReason + `"}`,
		status: http.StatusConflict, reason: string(domain.ReasonInvalidState),
	})
	missing := newRefundApprovalRuntime(t, refundApprovalTestAmount, false)
	missingClaim := missing.reserve(t, missing.open(t, payoutOwner(), refundApprovalTestAmount))
	if _, err := missing.store.Exec(t.Context(), `UPDATE payments.refund_claim
		SET state='pending_approval' WHERE reference=$1`, missingClaim.Reference); err != nil {
		t.Fatal(err)
	}
	assertPayoutHTTPProblem(t, missing.handler, refundApprover("approver-1"), payoutHTTPProblemCase{
		method: http.MethodPost, path: refundApprovalRoute(missingClaim.Reference, "decision"),
		body:   `{"decision":"approve","rationale":"` + refundApprovalReason + `"}`,
		status: http.StatusConflict, reason: string(domain.ReasonInvalidState),
	})
	read := missing.readClaim(t, payoutOwner(), missingClaim.Reference)
	if read.State != refundPendingApproval || read.NextRole != "" || read.Remaining != 0 {
		t.Fatalf("risk pending read = %+v", read)
	}
	recommended := missing.recommend(t, refundOfficer("officer-1"), missingClaim.Reference,
		refundRecommendationWhy)
	if recommended.State != refundPendingApproval || recommended.NextRole != RoleRefundApprover {
		t.Fatalf("risk pending recommendation = %+v", recommended)
	}
}

func TestRefundRecommendationFailsWithoutConfiguredBand(t *testing.T) {
	t.Parallel()
	rt := newRefundApprovalRuntime(t, refundApprovalTestAmount, false)
	claim := rt.reserve(t, rt.open(t, payoutOwner(), refundApprovalTestAmount))
	delete(rt.pack.Payments.Approvals, refundApprovalKind)
	rec := payoutHTTP(t, rt.handler, refundOfficer("officer-1"), http.MethodPost,
		refundApprovalRoute(claim.Reference, "recommendation"), `{"rationale":"why"}`)
	if rec.Code != http.StatusInternalServerError {
		t.Fatalf("missing band recommendation = %d %s", rec.Code, rec.Body)
	}
}

func TestRefundInsertApprovalMapsDuplicateTarget(t *testing.T) {
	t.Parallel()
	rt := newRefundApprovalRuntime(t, refundApprovalTestAmount, false)
	service := refundClaims{db: rt.store, pack: rt.pack, clock: rt.clock, writer: audit.NewWriter(rt.clock)}
	target := OpenReview{TargetKind: refundApprovalKind, TargetReference: "RFC-dup",
		Maker: "officer-1", Amount: refundApprovalTestAmount}
	err := rt.store.WithTx(t.Context(), func(ctx context.Context, tx pgx.Tx) error {
		if _, _, err := service.insertRefundApproval(ctx, tx, target, rt.clock.Now()); err != nil {
			return err
		}
		_, _, err := service.insertRefundApproval(ctx, tx, target, rt.clock.Now())
		return err
	})
	fields, ok := api.ConflictFields(err)
	if !ok || api.Status(err) != http.StatusConflict || len(fields) != 1 ||
		fields[0].Reason != string(domain.ReasonInvalidState) {
		t.Fatalf("duplicate approval insert = %v, fields %+v", err, fields)
	}
}
