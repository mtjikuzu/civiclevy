package payments

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/mtjikuzu/civiclevy/internal/auth"
	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/domain"
)

const enrichmentTestHours = 24

func enrichmentServiceActor() auth.Principal {
	return auth.Principal{ID: "principal-service", Roles: []auth.Role{auth.RoleService}}
}

func newEnrichmentClaimEnv(t *testing.T, timeoutAction string, failure error) (*riskClaimEnv, *LocalEnrichment) {
	t.Helper()
	env := newRiskClaimEnv(t, func(pack *countrypack.Pack) {
		pack.Payments.Refunds.Enrichment = countrypack.EnrichmentPolicy{
			TaxTypes: []string{"vat"}, AnswerHours: enrichmentTestHours, OnTimeout: timeoutAction,
		}
	})
	local := NewLocalEnrichment()
	local.SetFailure(failure)
	env.consumer = NewAnswerConsumer(env.svc.store, env.svc.clock,
		RefundAnswerHandlersWithEnrichment(env.ledger, env.svc.clock, env.svc.pack,
			env.registry, env.filing, local))
	return env, local
}

func readEnrichmentClaim(t *testing.T, env *riskClaimEnv, reference string) RefundClaim {
	t.Helper()
	rec := payoutHTTP(t, env.handler, refundOfficer("enrichment-reader"), http.MethodGet,
		strings.Replace(RefundClaimPath, "{claim}", reference, 1), "")
	var claim RefundClaim
	if rec.Code != http.StatusOK || json.Unmarshal(rec.Body.Bytes(), &claim) != nil {
		t.Fatalf("read claim = %d %s", rec.Code, rec.Body)
	}
	return claim
}

func enrichmentAnswerPath(t *testing.T, reference string) string {
	t.Helper()
	return strings.Replace(EnrichmentAnswersPath, "{request}", reference, 1)
}

func openWaitingEnrichmentClaim(t *testing.T, timeoutAction string,
) (*riskClaimEnv, RefundClaim, string) {
	t.Helper()
	env, local := newEnrichmentClaimEnv(t, timeoutAction, nil)
	env.seedEarlierClaim(t, "RFC-EARLIER", env.svc.clock.Now().Add(-48*time.Hour))
	claim := env.openClaim(t)
	env.confirmReservation(t, claim)
	waiting := readEnrichmentClaim(t, env, claim.Reference)
	sent := local.Sent()
	if waiting.State != refundReserved || waiting.EnrichmentReference == "" ||
		waiting.EnrichmentAnswer != "" || len(sent) != 1 {
		t.Fatalf("waiting claim = %+v, sent = %+v", waiting, sent)
	}
	check := sent[0]
	if check.Reference != waiting.EnrichmentReference || check.ClaimReference != claim.Reference ||
		check.TaxType != "vat" || check.Amount != claim.Amount {
		t.Fatalf("sent check = %+v, claim = %+v", check, claim)
	}
	row := loadEnrichmentRowForTest(t, env, check.Reference)
	if row.state != EnrichmentStateSent || row.answer != "" || row.timeoutAction != timeoutAction ||
		row.resolvedAt != nil || row.deadlineAt.Sub(row.requestedAt) != enrichmentTestHours*time.Hour {
		t.Fatalf("enrichment row = %+v", row)
	}
	return env, waiting, check.Reference
}

type enrichmentRowForTest struct {
	state         string
	answer        string
	timeoutAction string
	requestedAt   time.Time
	deadlineAt    time.Time
	resolvedAt    *time.Time
	revision      int
}

func loadEnrichmentRowForTest(t *testing.T, env *riskClaimEnv, reference string) enrichmentRowForTest {
	t.Helper()
	var row enrichmentRowForTest
	err := env.svc.store.QueryRow(t.Context(), `SELECT state, COALESCE(answer,''), timeout_action,
		requested_at, deadline_at, resolved_at, revision
		FROM payments.enrichment_request WHERE reference=$1`, reference).Scan(&row.state,
		&row.answer, &row.timeoutAction, &row.requestedAt, &row.deadlineAt,
		&row.resolvedAt, &row.revision)
	if err != nil {
		t.Fatalf("load enrichment request %s: %v", reference, err)
	}
	return row
}

func submitEnrichmentAnswer(t *testing.T, env *riskClaimEnv, reference, answer string) EnrichmentRequest {
	t.Helper()
	rec := payoutHTTP(t, env.handler, enrichmentServiceActor(), http.MethodPost,
		enrichmentAnswerPath(t, reference), fmt.Sprintf(`{"answer":%q}`, answer))
	var result EnrichmentRequest
	if rec.Code != http.StatusOK || json.Unmarshal(rec.Body.Bytes(), &result) != nil {
		t.Fatalf("answer %s = %d %s", answer, rec.Code, rec.Body)
	}
	return result
}

func TestGreenClaimMismatchAnswerMovesToVerifyingWithAnswer(t *testing.T) {
	t.Parallel()
	env, claim, requestRef := openWaitingEnrichmentClaim(t, countrypack.EnrichmentTimeoutHold)
	result := submitEnrichmentAnswer(t, env, requestRef, EnrichmentAnswerMismatch)
	if result.Reference != requestRef || result.ClaimReference != claim.Reference ||
		result.State != EnrichmentStateAnswered || result.Answer != EnrichmentAnswerMismatch ||
		result.ResolvedAt == nil {
		t.Fatalf("answer result = %+v", result)
	}
	after := readEnrichmentClaim(t, env, claim.Reference)
	if after.State != refundVerifying || after.EnrichmentReference != requestRef ||
		after.EnrichmentAnswer != EnrichmentAnswerMismatch || after.Revision != claim.Revision+1 {
		t.Fatalf("claim after mismatch = %+v", after)
	}
	score := env.readRiskScore(t, claim.Reference)
	if score.Lane != "amber" {
		t.Fatalf("risk lane after mismatch = %q, want amber", score.Lane)
	}
	if got := env.count(t, `SELECT count(*) FROM core.history_record
		WHERE target_kind='refund_claim' AND target=$1 AND action='refund_claim_verifying'
		  AND metadata->>'enrichment_answer'='mismatch' AND metadata->>'enrichment_reference'=$2`,
		claim.Reference, requestRef); got != 1 {
		t.Fatalf("mismatch claim history = %d, want 1", got)
	}
	if got := env.count(t, `SELECT count(*) FROM payments.risk_score
		WHERE claim_reference=$1 AND lane='amber'`, claim.Reference); got != 1 {
		t.Fatalf("stored amber lane = %d, want 1", got)
	}
}

func TestEnrichmentAnswerDeliveredTwiceMovesClaimOnce(t *testing.T) {
	t.Parallel()
	env, claim, requestRef := openWaitingEnrichmentClaim(t, countrypack.EnrichmentTimeoutHold)
	first := submitEnrichmentAnswer(t, env, requestRef, EnrichmentAnswerMismatch)
	moved := readEnrichmentClaim(t, env, claim.Reference)
	second := submitEnrichmentAnswer(t, env, requestRef, EnrichmentAnswerMismatch)
	again := readEnrichmentClaim(t, env, claim.Reference)
	if second.State != first.State || second.Answer != first.Answer || second.Revision != first.Revision {
		t.Fatalf("repeated answer changed request: %+v -> %+v", first, second)
	}
	if again.State != moved.State || again.Revision != moved.Revision || again.EnrichmentAnswer != moved.EnrichmentAnswer {
		t.Fatalf("repeated answer moved claim: %+v -> %+v", moved, again)
	}
	if got := env.count(t, `SELECT count(*) FROM core.history_record
		WHERE target_kind='enrichment_request' AND target=$1 AND action='enrichment_request_answered'`,
		requestRef); got != 1 {
		t.Fatalf("answered request history = %d, want 1", got)
	}
	if got := env.count(t, `SELECT count(*) FROM core.history_record
		WHERE target_kind='refund_claim' AND target=$1 AND action='refund_claim_verifying'`,
		claim.Reference); got != 1 {
		t.Fatalf("claim moves = %d, want 1", got)
	}
	assertPayoutHTTPProblem(t, env.handler, enrichmentServiceActor(), payoutHTTPProblemCase{
		method: http.MethodPost, path: enrichmentAnswerPath(t, requestRef),
		body: `{"answer":"match"}`, status: http.StatusConflict, reason: string(domain.ReasonInvalidState),
	})
	if row := loadEnrichmentRowForTest(t, env, requestRef); row.revision != 2 || row.answer != EnrichmentAnswerMismatch {
		t.Fatalf("request after different answer = %+v", row)
	}
	if after := readEnrichmentClaim(t, env, claim.Reference); after.Revision != moved.Revision {
		t.Fatalf("claim changed by different answer: %+v", after)
	}
}

func TestEnrichmentMatchAnswerReleasesGreenClaim(t *testing.T) {
	t.Parallel()
	env, claim, requestRef := openWaitingEnrichmentClaim(t, countrypack.EnrichmentTimeoutRelease)
	result := submitEnrichmentAnswer(t, env, requestRef, EnrichmentAnswerMatch)
	if result.Answer != EnrichmentAnswerMatch || result.State != EnrichmentStateAnswered {
		t.Fatalf("match result = %+v", result)
	}
	after := readEnrichmentClaim(t, env, claim.Reference)
	if after.State != refundApproved || !after.ApprovedBySystem ||
		after.EnrichmentAnswer != EnrichmentAnswerMatch {
		t.Fatalf("claim after match = %+v", after)
	}
	if score := env.readRiskScore(t, claim.Reference); score.Lane != "green" {
		t.Fatalf("risk lane after match = %q, want green", score.Lane)
	}
	if got := env.count(t, `SELECT count(*) FROM payments.instruction
		WHERE message='refund_approved' AND reference=$1 AND state='sent'`, claim.Reference); got != 1 {
		t.Fatalf("refund_approved instructions = %d, want 1", got)
	}
}

type enrichmentTimeoutCase struct {
	name            string
	action          string
	wantState       string
	wantApproved    bool
	wantLane        string
	wantInstruction int
}

func enrichmentTimeoutCases() []enrichmentTimeoutCase {
	return []enrichmentTimeoutCase{
		{"release", countrypack.EnrichmentTimeoutRelease, refundApproved, true, "green", 1},
		{"hold", countrypack.EnrichmentTimeoutHold, refundVerifying, false, "amber", 0},
	}
}

func TestEnrichmentTimeoutReleasesOrHoldsByPack(t *testing.T) {
	t.Parallel()
	for _, tc := range enrichmentTimeoutCases() {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			env, claim, requestRef := openWaitingEnrichmentClaim(t, tc.action)
			jobs := startEnrichmentTimeoutJob(t, env)
			cutoff := env.svc.clock.Now().Add(enrichmentTestHours*time.Hour + time.Hour)
			if err := jobs.RunHourly(t.Context(), JobEnrichmentTimeout, cutoff); err != nil {
				t.Fatal(err)
			}
			after := readEnrichmentClaim(t, env, claim.Reference)
			assertEnrichmentTimeoutClaim(t, after, tc)
			assertEnrichmentTimeoutScore(t, env, claim.Reference, tc)
			assertEnrichmentTimeoutRow(t, env, requestRef, tc)
			assertEnrichmentTimeoutRecords(t, env, claim.Reference, requestRef, tc)
			assertEnrichmentTimeoutStable(t, env, jobs, after, requestRef, cutoff)
		})
	}
}

func startEnrichmentTimeoutJob(t *testing.T, env *riskClaimEnv) *JobService {
	t.Helper()
	jobs, err := NewJobService(t.Context(), env.svc.store, env.svc.clock)
	if err != nil {
		t.Fatal(err)
	}
	jobs.SetPack(env.svc.pack)
	return jobs
}

func assertEnrichmentTimeoutClaim(t *testing.T, after RefundClaim, tc enrichmentTimeoutCase) {
	t.Helper()
	if after.State != tc.wantState {
		t.Fatalf("claim after timeout = %+v", after)
	}
	if after.ApprovedBySystem != tc.wantApproved {
		t.Fatalf("claim after timeout = %+v", after)
	}
	if after.EnrichmentAnswer != "" {
		t.Fatalf("claim after timeout = %+v", after)
	}
}

func assertEnrichmentTimeoutScore(t *testing.T, env *riskClaimEnv, reference string,
	tc enrichmentTimeoutCase,
) {
	t.Helper()
	if score := env.readRiskScore(t, reference); score.Lane != tc.wantLane {
		t.Fatalf("lane after timeout = %q, want %q", score.Lane, tc.wantLane)
	}
}

func assertEnrichmentTimeoutRow(t *testing.T, env *riskClaimEnv, requestRef string,
	tc enrichmentTimeoutCase,
) {
	t.Helper()
	row := loadEnrichmentRowForTest(t, env, requestRef)
	if row.state != EnrichmentStateExpired {
		t.Fatalf("expired enrichment row = %+v", row)
	}
	if row.answer != "" {
		t.Fatalf("expired enrichment row = %+v", row)
	}
	if row.resolvedAt == nil {
		t.Fatalf("expired enrichment row = %+v", row)
	}
	if row.timeoutAction != tc.action {
		t.Fatalf("expired enrichment row = %+v", row)
	}
}

func assertEnrichmentTimeoutRecords(t *testing.T, env *riskClaimEnv, claimReference,
	requestRef string, tc enrichmentTimeoutCase,
) {
	t.Helper()
	if got := env.count(t, `SELECT count(*) FROM payments.instruction
		WHERE message='refund_approved' AND reference=$1`, claimReference); got != tc.wantInstruction {
		t.Fatalf("refund_approved instructions = %d, want %d", got, tc.wantInstruction)
	}
	if got := env.count(t, `SELECT count(*) FROM core.history_record
		WHERE target_kind='enrichment_request' AND target=$1 AND action='enrichment_request_expired'`,
		requestRef); got != 1 {
		t.Fatalf("expired request history = %d, want 1", got)
	}
}

func assertEnrichmentTimeoutStable(t *testing.T, env *riskClaimEnv, jobs *JobService,
	after RefundClaim, requestRef string, cutoff time.Time,
) {
	t.Helper()
	if err := jobs.RunHourly(t.Context(), JobEnrichmentTimeout, cutoff.Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	if again := readEnrichmentClaim(t, env, after.Reference); again.Revision != after.Revision {
		t.Fatalf("second timeout run moved claim: %+v -> %+v", after, again)
	}
	assertPayoutHTTPProblem(t, env.handler, enrichmentServiceActor(), payoutHTTPProblemCase{
		method: http.MethodPost, path: enrichmentAnswerPath(t, requestRef),
		body: `{"answer":"match"}`, status: http.StatusConflict,
		reason: string(domain.ReasonInvalidState),
	})
}

func TestEnrichmentAnswerRouteGuardsAndRefusals(t *testing.T) {
	t.Parallel()
	unwired := NewRefundClaimHandler(nil, nil, nil, nil, nil)
	path := enrichmentAnswerPath(t, "ENR-1")
	assertPayoutHTTPProblem(t, unwired, enrichmentServiceActor(), payoutHTTPProblemCase{
		method: http.MethodPost, path: path, body: `{"answer":"match"}`, status: http.StatusServiceUnavailable,
	})
	assertPayoutHTTPProblem(t, unwired, enrichmentServiceActor(), payoutHTTPProblemCase{
		method: http.MethodGet, path: path, status: http.StatusMethodNotAllowed,
	})
	assertPayoutHTTPProblem(t, unwired, auth.Principal{}, payoutHTTPProblemCase{
		method: http.MethodPost, path: path, body: `{"answer":"match"}`, status: http.StatusUnauthorized,
	})
	env, claim, requestRef := openWaitingEnrichmentClaim(t, countrypack.EnrichmentTimeoutHold)
	answerPath := enrichmentAnswerPath(t, requestRef)
	assertPayoutHTTPProblem(t, env.handler, payoutOwner(), payoutHTTPProblemCase{
		method: http.MethodPost, path: answerPath, body: `{"answer":"match"}`,
		status: http.StatusForbidden, reason: string(domain.ReasonRoleMissing),
	})
	assertPayoutHTTPProblem(t, env.handler, enrichmentServiceActor(), payoutHTTPProblemCase{
		method: http.MethodPost, path: answerPath, body: `{`, status: http.StatusBadRequest,
	})
	assertPayoutHTTPProblem(t, env.handler, enrichmentServiceActor(), payoutHTTPProblemCase{
		method: http.MethodPost, path: answerPath, body: `{"answer":"maybe"}`,
		status: http.StatusUnprocessableEntity, reason: enrichmentReasonUnknown,
	})
	assertPayoutHTTPProblem(t, env.handler, enrichmentServiceActor(), payoutHTTPProblemCase{
		method: http.MethodPost, path: enrichmentAnswerPath(t, "ENR-MISSING"),
		body: `{"answer":"match"}`, status: http.StatusNotFound,
	})
	if got := env.count(t, `SELECT count(*) FROM core.audit_record
		WHERE target_kind=$1 AND target=$2 AND action='refusal' AND reason=$3`,
		enrichmentRequestKind, requestRef, string(domain.ReasonRoleMissing)); got != 1 {
		t.Fatalf("role refusal audit = %d, want 1", got)
	}
	_ = submitEnrichmentAnswer(t, env, requestRef, EnrichmentAnswerMatch)
	if after := readEnrichmentClaim(t, env, claim.Reference); after.State != refundApproved {
		t.Fatalf("claim after match = %+v", after)
	}
}

func TestEnrichmentProviderFailureRollsBackReservation(t *testing.T) {
	t.Parallel()
	boom := errors.New("enrichment provider offline")
	env, local := newEnrichmentClaimEnv(t, countrypack.EnrichmentTimeoutHold, boom)
	env.seedEarlierClaim(t, "RFC-EARLIER", env.svc.clock.Now().Add(-48*time.Hour))
	claim := env.openClaim(t)
	event := answerTestEvent(RefundReservedAction, "risk-confirmation", fmt.Sprintf(
		`{"schema_id":"RefundReserved","schema_version":1,"refund_reference":%q,"account_reference":%q,"amount":%q}`,
		claim.Reference, claim.AccountReference, claim.Amount))
	event.Subject = claim.Reference
	if err := env.consumer.Consume(t.Context(), event); !errors.Is(err, boom) {
		t.Fatalf("reservation with failing provider = %v, want %v", err, boom)
	}
	state, approved := env.claimState(t, claim.Reference)
	if state != refundSubmitted || approved {
		t.Fatalf("claim after failed send = %q approved=%t, want submitted", state, approved)
	}
	if got := env.count(t, `SELECT count(*) FROM payments.enrichment_request`); got != 0 {
		t.Fatalf("enrichment requests after rollback = %d, want 0", got)
	}
	if len(local.Sent()) != 1 {
		t.Fatalf("provider calls after rollback = %d, want 1", len(local.Sent()))
	}
}

func TestEnrichmentAnswerAfterClaimClosedKeepsClaimState(t *testing.T) {
	t.Parallel()
	env, claim, requestRef := openWaitingEnrichmentClaim(t, countrypack.EnrichmentTimeoutHold)
	if _, err := env.svc.store.Exec(t.Context(), `UPDATE payments.refund_claim
		SET state='withdrawn' WHERE reference=$1`, claim.Reference); err != nil {
		t.Fatalf("close claim: %v", err)
	}
	result := submitEnrichmentAnswer(t, env, requestRef, EnrichmentAnswerMatch)
	if result.State != EnrichmentStateAnswered || result.Answer != EnrichmentAnswerMatch {
		t.Fatalf("answer for closed claim = %+v", result)
	}
	after := readEnrichmentClaim(t, env, claim.Reference)
	if after.State != RefundClaimStateWithdrawn || after.EnrichmentAnswer != EnrichmentAnswerMatch {
		t.Fatalf("closed claim after answer = %+v", after)
	}
	if row := loadEnrichmentRowForTest(t, env, requestRef); row.state != EnrichmentStateAnswered {
		t.Fatalf("closed claim request row = %+v", row)
	}
}
