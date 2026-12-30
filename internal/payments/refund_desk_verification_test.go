package payments

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"testing"

	"github.com/mtjikuzu/civiclevy/internal/auth"
	"github.com/mtjikuzu/civiclevy/internal/domain"
)

func deskVerificationRoute(ref, action string) string {
	return strings.Replace(RefundClaimPath, "{claim}", ref, 1) + "/" + action
}

func readVerificationClaim(t *testing.T, h http.Handler, actor auth.Principal, ref string) RefundClaim {
	t.Helper()
	rec := payoutHTTP(t, h, actor, http.MethodGet,
		strings.Replace(RefundClaimPath, "{claim}", ref, 1), "")
	var claim RefundClaim
	if rec.Code != http.StatusOK || json.Unmarshal(rec.Body.Bytes(), &claim) != nil {
		t.Fatalf("read claim = %d %s", rec.Code, rec.Body)
	}
	return claim
}

func openAmberVerificationClaim(t *testing.T, env *riskClaimEnv) RefundClaim {
	t.Helper()
	claim := env.openClaim(t)
	env.confirmReservation(t, claim)
	read := readVerificationClaim(t, env.handler, refundOfficer("reader"), claim.Reference)
	if read.State != refundVerifying || read.CreditReference != "" {
		t.Fatalf("amber claim = %+v", read)
	}
	return read
}

func openRedVerificationClaim(t *testing.T, env *riskClaimEnv) RefundClaim {
	t.Helper()
	if _, err := env.svc.Create(context.Background(), payoutOwner(), "req-shared", CreatePayoutAccountRequest{
		TaxpayerReference: "other-taxpayer", AccountIdentifier: payoutTestIdentifier,
		HolderName: payoutTestHolder, StepUpProof: payoutTestCode,
	}); err != nil {
		t.Fatalf("create shared account: %v", err)
	}
	claim := env.openClaim(t)
	env.confirmReservation(t, claim)
	read := readVerificationClaim(t, env.handler, refundOfficer("reader"), claim.Reference)
	if read.State != refundVerifying || read.CreditReference != "" {
		t.Fatalf("red claim = %+v", read)
	}
	return read
}

func TestRefundVerificationOutcomeRoutesGuardWiringAndRequests(t *testing.T) {
	t.Parallel()
	unwired := NewRefundClaimHandler(nil, nil, nil, nil, nil)
	for _, action := range []string{"verification-outcome", "lane-override"} {
		path := deskVerificationRoute("RFC-1", action)
		assertPayoutHTTPProblem(t, unwired, auth.Principal{}, payoutHTTPProblemCase{
			method: http.MethodPost, path: path, body: "{}", status: http.StatusUnauthorized,
		})
		assertPayoutHTTPProblem(t, unwired, payoutOwner(), payoutHTTPProblemCase{
			method: http.MethodPost, path: path, body: "{}", status: http.StatusServiceUnavailable,
		})
		assertPayoutHTTPProblem(t, unwired, payoutOwner(), payoutHTTPProblemCase{
			method: http.MethodGet, path: path, status: http.StatusMethodNotAllowed,
		})
	}
	env := newRiskClaimEnv(t, nil)
	claim := openAmberVerificationClaim(t, env)
	outcomePath := deskVerificationRoute(claim.Reference, "verification-outcome")
	body := fmt.Sprintf(`{"recommendation":"approve","evidence_sha256":%q}`, refundVerificationTestDigest)
	assertPayoutHTTPProblem(t, env.handler, refundApprover("approver-1"), payoutHTTPProblemCase{
		method: http.MethodPost, path: outcomePath, body: body, status: http.StatusForbidden,
		reason: string(domain.ReasonRoleMissing),
	})
	assertPayoutHTTPProblem(t, env.handler, refundOfficer("officer-1"), payoutHTTPProblemCase{
		method: http.MethodPost, path: outcomePath, body: "{", status: http.StatusBadRequest,
	})
	assertPayoutHTTPProblem(t, env.handler, refundOfficer("officer-1"), payoutHTTPProblemCase{
		method: http.MethodPost, path: deskVerificationRoute(claim.Reference, "lane-override"),
		body: "{", status: http.StatusBadRequest,
	})
	assertPayoutHTTPProblem(t, env.handler, refundOfficer("officer-1"), payoutHTTPProblemCase{
		method: http.MethodPost, path: deskVerificationRoute("RFC-MISSING", "lane-override"),
		body: `{"lane":"amber","rationale":"why"}`, status: http.StatusNotFound,
	})
	assertPayoutHTTPProblem(t, env.handler, refundOfficer("officer-1"), payoutHTTPProblemCase{
		method: http.MethodPost, path: outcomePath,
		body:   `{"recommendation":"approve","evidence_sha256":"bad"}`,
		status: http.StatusUnprocessableEntity, reason: refundReasonVerificationEvidence,
	})
	assertPayoutHTTPProblem(t, env.handler, refundOfficer("officer-1"), payoutHTTPProblemCase{
		method: http.MethodPost, path: outcomePath,
		body:   fmt.Sprintf(`{"recommendation":"maybe","evidence_sha256":%q}`, refundVerificationTestDigest),
		status: http.StatusUnprocessableEntity, reason: refundReasonRecommendationUnknown,
	})
	assertPayoutHTTPProblem(t, env.handler, refundOfficer("officer-1"), payoutHTTPProblemCase{
		method: http.MethodPost, path: deskVerificationRoute("RFC-MISSING", "verification-outcome"),
		body: body, status: http.StatusNotFound,
	})
	rec := payoutHTTP(t, env.handler, refundOfficer("officer-1"), http.MethodPost, outcomePath,
		`{"recommendation":"approve","evidence_sha256":"bad"}`)
	if !strings.Contains(rec.Body.String(), `"pointer":"/evidence_sha256"`) {
		t.Fatalf("evidence pointer = %s", rec.Body)
	}
}

func assertRefundVerificationOutcomeRow(t *testing.T, env *riskClaimEnv, ref string) {
	t.Helper()
	rows, err := env.svc.store.Query(t.Context(), `SELECT recommendation, evidence_sha256, lane, actor, role
		FROM payments.refund_verification_outcome WHERE claim_reference=$1`, ref)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	if !rows.Next() {
		t.Fatal("missing verification outcome")
	}
	var recommendation, evidence, lane, actor, role string
	if err := rows.Scan(&recommendation, &evidence, &lane, &actor, &role); err != nil {
		t.Fatal(err)
	}
	for field, pair := range map[string][2]string{
		"recommendation": {recommendation, RefundRecommendationApprove},
		"evidence":       {evidence, refundVerificationTestDigest},
		"lane":           {lane, "amber"},
		"actor":          {actor, "officer-1"},
		"role":           {role, RoleRefundOfficer},
	} {
		if pair[0] != pair[1] {
			t.Fatalf("%s = %q, want %q", field, pair[0], pair[1])
		}
	}
}

func assertVerificationOutcomeHistory(t *testing.T, env *riskClaimEnv, ref string) {
	t.Helper()
	got := env.count(t, `SELECT count(*) FROM core.history_record
		WHERE target_kind='refund_claim' AND target=$1 AND action=$2
		  AND metadata->>'verification_recommendation'=$3 AND metadata->>'evidence_sha256'=$4`,
		ref, refundVerificationOutcomeAction,
		RefundRecommendationApprove, refundVerificationTestDigest)
	if got != 1 {
		t.Fatalf("outcome history = %d", got)
	}
}

func assertLaneOverrideHistory(t *testing.T, env *riskClaimEnv, ref string,
	score int, action, actor string,
) {
	t.Helper()
	got := env.count(t, `SELECT count(*) FROM core.history_record
		WHERE target_kind='refund_claim' AND target=$1 AND action=$2
		  AND metadata->>'risk_score'=$3 AND actor=$4`,
		ref, action, fmt.Sprintf("%d", score), actor)
	if got != 1 {
		t.Fatalf("%s history = %d", action, got)
	}
}

func assertLaneOverrideRejections(t *testing.T, env *riskClaimEnv, path, valid string) {
	t.Helper()
	assertPayoutHTTPProblem(t, env.handler, refundOfficer("officer-1"), payoutHTTPProblemCase{
		method: http.MethodPost, path: path, body: `{"lane":"amber","rationale":" "}`,
		status: http.StatusUnprocessableEntity, reason: refundReasonRationaleRequired,
	})
	assertPayoutHTTPProblem(t, env.handler, refundOfficer("officer-1"), payoutHTTPProblemCase{
		method: http.MethodPost, path: path, body: `{"lane":"blue","rationale":"why"}`,
		status: http.StatusUnprocessableEntity, reason: refundReasonLaneInvalid,
	})
	assertPayoutHTTPProblem(t, env.handler, refundOfficer("officer-1"), payoutHTTPProblemCase{
		method: http.MethodPost, path: path, body: `{"lane":"red","rationale":"keep"}`,
		status: http.StatusConflict, reason: string(domain.ReasonLaneNotLower),
	})
	assertPayoutHTTPProblem(t, env.handler, refundApprover("approver-1"), payoutHTTPProblemCase{
		method: http.MethodPost, path: path, body: valid, status: http.StatusForbidden,
		reason: string(domain.ReasonRoleMissing),
	})
}

func proposeRefundLaneOverride(t *testing.T, env *riskClaimEnv, path, valid string) RefundLaneOverride {
	t.Helper()
	rec := payoutHTTP(t, env.handler, refundOfficer("officer-1"), http.MethodPost, path, valid)
	var pending RefundLaneOverride
	if rec.Code != http.StatusOK {
		t.Fatalf("propose override = %d %s", rec.Code, rec.Body)
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &pending); err != nil {
		t.Fatalf("decode pending override: %v", err)
	}
	return pending
}

func assertPendingLaneOverride(t *testing.T, pending RefundLaneOverride, score int) {
	t.Helper()
	if pending.State != RefundLaneOverridePending {
		t.Fatalf("pending state = %q", pending.State)
	}
	if pending.FromLane != "red" || pending.ToLane != "amber" {
		t.Fatalf("pending lanes = %q to %q", pending.FromLane, pending.ToLane)
	}
	if pending.Score != score {
		t.Fatalf("pending score = %d, want %d", pending.Score, score)
	}
	if pending.RequestedBy != "officer-1" || pending.ConfirmedBy != "" {
		t.Fatalf("pending makers = %q %q", pending.RequestedBy, pending.ConfirmedBy)
	}
}

func confirmLaneOverrideViaHTTP(t *testing.T, env *riskClaimEnv, path, valid string) RefundLaneOverride {
	t.Helper()
	rec := payoutHTTP(t, env.handler, refundOfficer("officer-2"), http.MethodPost, path, valid)
	var confirmed RefundLaneOverride
	if rec.Code != http.StatusOK {
		t.Fatalf("confirm override = %d %s", rec.Code, rec.Body)
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &confirmed); err != nil {
		t.Fatalf("decode confirmed override: %v", err)
	}
	return confirmed
}

func assertConfirmedLaneOverride(t *testing.T, confirmed RefundLaneOverride, score int) {
	t.Helper()
	if confirmed.State != RefundLaneOverrideConfirmed || confirmed.ConfirmedBy != "officer-2" {
		t.Fatalf("confirmed override = %+v", confirmed)
	}
	if confirmed.ConfirmedAt == nil || confirmed.Score != score {
		t.Fatalf("confirmed details = %+v", confirmed)
	}
}

func TestAmberVerificationOutcomeOpensApprovalAndBlocksMaker(t *testing.T) {
	t.Parallel()
	env := newRiskClaimEnv(t, nil)
	claim := openAmberVerificationClaim(t, env)
	path := deskVerificationRoute(claim.Reference, "verification-outcome")
	body := fmt.Sprintf(`{"recommendation":"approve","evidence_sha256":%q,"rationale":"Documents match."}`,
		strings.ToUpper(refundVerificationTestDigest))
	rec := payoutHTTP(t, env.handler, refundOfficer("officer-1"), http.MethodPost, path, body)
	var after RefundClaim
	if rec.Code != http.StatusOK || json.Unmarshal(rec.Body.Bytes(), &after) != nil {
		t.Fatalf("outcome = %d %s", rec.Code, rec.Body)
	}
	if after.State != refundPendingApproval || after.NextRole != RoleRefundApprover {
		t.Fatalf("after outcome = %+v", after)
	}
	if after.Remaining != 1 || after.Revision != claim.Revision+1 {
		t.Fatalf("after outcome revision = %+v", after)
	}
	assertRefundVerificationOutcomeRow(t, env, claim.Reference)
	assertVerificationOutcomeHistory(t, env, claim.Reference)
	assertPayoutHTTPProblem(t, env.handler, refundOfficer("officer-1"), payoutHTTPProblemCase{
		method: http.MethodPost, path: refundApprovalRoute(claim.Reference, "decision"),
		body:   `{"decision":"approve","rationale":"Self approval."}`,
		status: http.StatusForbidden, reason: string(domain.ReasonMakerIsApprover),
	})
	assertPayoutHTTPProblem(t, env.handler, refundOfficer("officer-2"), payoutHTTPProblemCase{
		method: http.MethodPost, path: path, body: body, status: http.StatusConflict,
		reason: string(domain.ReasonInvalidState),
	})
	approved := payoutHTTP(t, env.handler, refundApprover("approver-1"), http.MethodPost,
		refundApprovalRoute(claim.Reference, "decision"),
		`{"decision":"approve","rationale":"Amount checked."}`)
	if approved.Code != http.StatusOK || !strings.Contains(approved.Body.String(), `"state":"approved"`) {
		t.Fatalf("approval = %d %s", approved.Code, approved.Body)
	}
}

func TestVerificationOutcomeRefusesHeldCreditAndNonVerifyingClaims(t *testing.T) {
	t.Parallel()
	held := newRefundApprovalRuntime(t, refundApprovalTestAmount, true)
	claim := held.open(t, payoutOwner(), refundApprovalTestAmount)
	if claim.State != refundVerifying || claim.CreditReference == "" {
		t.Fatalf("held claim = %+v", claim)
	}
	body := fmt.Sprintf(`{"recommendation":"approve","evidence_sha256":%q}`, refundVerificationTestDigest)
	for _, action := range []string{"verification-outcome", "recommendation"} {
		payload := body
		if action == "recommendation" {
			payload = `{"rationale":"why"}`
		}
		assertPayoutHTTPProblem(t, held.handler, refundOfficer("officer-1"), payoutHTTPProblemCase{
			method: http.MethodPost, path: deskVerificationRoute(claim.Reference, action),
			body: payload, status: http.StatusConflict, reason: string(domain.ReasonInvalidState),
		})
	}
	env := newRiskClaimEnv(t, nil)
	submitted := env.openClaim(t)
	assertPayoutHTTPProblem(t, env.handler, refundOfficer("officer-1"), payoutHTTPProblemCase{
		method: http.MethodPost, path: deskVerificationRoute(submitted.Reference, "verification-outcome"),
		body: body, status: http.StatusConflict, reason: string(domain.ReasonInvalidState),
	})
	assertPayoutHTTPProblem(t, env.handler, refundOfficer("officer-1"), payoutHTTPProblemCase{
		method: http.MethodPost, path: deskVerificationRoute(submitted.Reference, "lane-override"),
		body: `{"lane":"green","rationale":"why"}`, status: http.StatusConflict,
		reason: string(domain.ReasonInvalidState),
	})
	// A claim without a risk score in verifying cannot be overridden either.
	assertPayoutHTTPProblem(t, held.handler, refundOfficer("officer-1"), payoutHTTPProblemCase{
		method: http.MethodPost, path: deskVerificationRoute(claim.Reference, "lane-override"),
		body: `{"lane":"green","rationale":"why"}`, status: http.StatusConflict,
		reason: string(domain.ReasonInvalidState),
	})
}

func TestLaneOverrideNeedsSecondOfficerAuditsScoreAndFeedsOutcome(t *testing.T) {
	t.Parallel()
	env := newRiskClaimEnv(t, nil)
	claim := openRedVerificationClaim(t, env)
	score := env.readRiskScore(t, claim.Reference)
	if score.Lane != "red" || score.Score < 70 {
		t.Fatalf("red score = %+v", score)
	}
	path := deskVerificationRoute(claim.Reference, "lane-override")
	valid := `{"lane":"amber","rationale":"Bank letter verified."}`
	assertLaneOverrideRejections(t, env, path, valid)
	pending := proposeRefundLaneOverride(t, env, path, valid)
	assertPendingLaneOverride(t, pending, score.Score)
	current := readVerificationClaim(t, env.handler, refundOfficer("officer-1"), claim.Reference)
	if current.State != refundVerifying || current.Revision != claim.Revision {
		t.Fatalf("claim changed before agreement = %+v", current)
	}
	assertLaneOverrideHistory(t, env, claim.Reference, score.Score,
		refundLaneOverrideRequestedAction, "officer-1")
	assertPayoutHTTPProblem(t, env.handler, refundOfficer("officer-1"), payoutHTTPProblemCase{
		method: http.MethodPost, path: path, body: valid, status: http.StatusForbidden,
		reason: string(domain.ReasonMakerIsApprover),
	})
	assertPayoutHTTPProblem(t, env.handler, refundOfficer("officer-2"), payoutHTTPProblemCase{
		method: http.MethodPost, path: path, body: `{"lane":"green","rationale":"different"}`,
		status: http.StatusConflict, reason: string(domain.ReasonInvalidState),
	})
	confirmed := confirmLaneOverrideViaHTTP(t, env, path, valid)
	assertConfirmedLaneOverride(t, confirmed, score.Score)
	after := readVerificationClaim(t, env.handler, refundOfficer("officer-1"), claim.Reference)
	if after.State != refundVerifying || after.Revision != claim.Revision {
		t.Fatalf("claim changed by override = %+v", after)
	}
	assertLaneOverrideHistory(t, env, claim.Reference, score.Score,
		refundLaneOverrideConfirmedAction, "officer-2")
	outcome := payoutHTTP(t, env.handler, refundOfficer("officer-3"), http.MethodPost,
		deskVerificationRoute(claim.Reference, "verification-outcome"),
		fmt.Sprintf(`{"recommendation":"reduce","evidence_sha256":%q}`, refundVerificationTestDigest))
	if outcome.Code != http.StatusOK {
		t.Fatalf("outcome after override = %d %s", outcome.Code, outcome.Body)
	}
	var lane string
	if err := env.svc.store.QueryRow(t.Context(), `SELECT lane FROM payments.refund_verification_outcome
		WHERE claim_reference=$1 ORDER BY id DESC LIMIT 1`, claim.Reference).Scan(&lane); err != nil {
		t.Fatal(err)
	}
	if lane != "amber" {
		t.Fatalf("effective outcome lane = %q, want amber", lane)
	}
}

func TestVerificationReturnToVerifyingRequiresFreshOutcome(t *testing.T) {
	t.Parallel()
	env := newRiskClaimEnv(t, nil)
	claim := openAmberVerificationClaim(t, env)
	path := deskVerificationRoute(claim.Reference, "verification-outcome")
	body := fmt.Sprintf(`{"recommendation":"approve","evidence_sha256":%q}`, refundVerificationTestDigest)
	rec := payoutHTTP(t, env.handler, refundOfficer("officer-1"), http.MethodPost, path, body)
	if rec.Code != http.StatusOK {
		t.Fatalf("outcome = %d %s", rec.Code, rec.Body)
	}
	returned := payoutHTTP(t, env.handler, refundApprover("approver-1"), http.MethodPost,
		refundApprovalRoute(claim.Reference, "decision"),
		`{"decision":"return_for_information","rationale":"Need more evidence."}`)
	var claimView RefundClaim
	if returned.Code != http.StatusOK || json.Unmarshal(returned.Body.Bytes(), &claimView) != nil ||
		claimView.State != refundVerifying || claimView.CreditReference != "" {
		t.Fatalf("returned = %d %s", returned.Code, returned.Body)
	}
	assertPayoutHTTPProblem(t, env.handler, refundOfficer("officer-2"), payoutHTTPProblemCase{
		method: http.MethodPost, path: refundApprovalRoute(claim.Reference, "recommendation"),
		body: `{"rationale":"Back to approval."}`, status: http.StatusConflict,
		reason: string(domain.ReasonInvalidState),
	})
	again := payoutHTTP(t, env.handler, refundOfficer("officer-2"), http.MethodPost, path,
		fmt.Sprintf(`{"recommendation":"reject","evidence_sha256":%q}`, refundVerificationTestDigest))
	if again.Code != http.StatusOK || !strings.Contains(again.Body.String(), `"state":"pending_approval"`) {
		t.Fatalf("second outcome = %d %s", again.Code, again.Body)
	}
	assertPayoutHTTPProblem(t, env.handler, refundOfficer("officer-2"), payoutHTTPProblemCase{
		method: http.MethodPost, path: refundApprovalRoute(claim.Reference, "decision"),
		body:   `{"decision":"approve","rationale":"Self approval."}`,
		status: http.StatusForbidden, reason: string(domain.ReasonMakerIsApprover),
	})
}
