package payments

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/mtjikuzu/civiclevy/internal/accountingcontract"
	"github.com/mtjikuzu/civiclevy/internal/api"
	"github.com/mtjikuzu/civiclevy/internal/auth"
	"github.com/mtjikuzu/civiclevy/internal/domain"
)

const (
	flaggedReturn     = "RET-FLAG"
	verificationRoute = "/api/v1/refund-verifications/"
	decisionSuffix    = "/decision"
	approveBody       = `{"revision":2,"decision":"approve"}`
)

type verificationLedger struct {
	*refundTestLedger
	posted bool
}

func (l *verificationLedger) ReturnCredit(_ context.Context, ref string, version int) (ReturnCredit, error) {
	if !l.posted {
		return ReturnCredit{}, domain.ErrNotFound
	}
	return ReturnCredit{ReturnReference: ref, Version: version, Held: true, CreditReference: holdRef}, nil
}

type verificationFixture struct {
	*PayoutAccountService
	handler http.Handler
	ledger  *verificationLedger
	payout  string
}

func newVerificationFixture(t *testing.T) verificationFixture {
	t.Helper()
	registry := payoutRegistry()
	svc := payoutTestService(t, registry, payoutTestStepUp{valid: payoutTestCode})
	account := createPayoutTestAccount(t, svc)
	verifyRefundDestination(t, svc, account.Reference)
	ledger := &verificationLedger{refundTestLedger: refundLedger(svc.pack.Currency)}
	ledger.credit.Free, ledger.credit.Held = "0.00", ledger.credit.Reservable
	ledger.credit.Credits = []ReservableCreditLot{{Held: true, CreditReference: holdRef, ReturnReference: flaggedReturn, Version: 1, Amount: ledger.credit.Held}}
	h := NewRefundClaimHandler(svc.store, svc.pack, svc.clock, registry, ledger)
	return verificationFixture{svc, h, ledger, account.Reference}
}

func (f verificationFixture) flag(t *testing.T) string {
	t.Helper()
	flag := RefundFlag{ReturnReference: flaggedReturn, Version: 1, Amount: "-150.00", EventID: "flag-1"}
	for range 2 {
		if err := ReceiveRefundFlag(t.Context(), f.store, f.clock, f.ledger, flag); err != nil {
			t.Fatal(err)
		}
	}
	var ref string
	if err := f.store.QueryRow(t.Context(), `SELECT (SELECT reference FROM payments.refund_verification)`).Scan(&ref); err != nil {
		t.Fatal(err)
	}
	return verificationRoute + ref
}

func (f verificationFixture) officer(t *testing.T, id, path, body string, status int, want string) {
	t.Helper()
	method := http.MethodPost
	if body == "" {
		method = http.MethodGet
	}
	actor := auth.Principal{ID: domain.PrincipalID(id), Roles: []auth.Role{RoleRefundOfficer}}
	assertPayoutHTTPProblem(t, f.handler, actor, payoutHTTPProblemCase{method: method, path: path, body: body, status: status, reason: want})
}

func decisionBody(revision int, choice string) string {
	return fmt.Sprintf(`{"revision":%d,"decision":%q,"evidence_sha256":%q}`, revision, choice, payoutCheckTestDigest)
}

func TestEarlyFlagResolvesAfterPostingAndNeverDuplicates(t *testing.T) {
	t.Parallel()
	f := newVerificationFixture(t)
	path := f.flag(t)
	f.officer(t, payoutMakerID, path, "", 200, awaitingCredit)
	f.officer(t, payoutMakerID, path+decisionSuffix, decisionBody(1, decisionRelease), 409, "credit_not_posted")
	jobs, err := NewJobService(t.Context(), f.store, f.clock)
	if err != nil {
		t.Fatal(err)
	}
	jobs.SetRefundLedger(f.ledger)
	for i := range 2 {
		f.ledger.posted = i == 1
		if err := jobs.RunHourly(t.Context(), JobRefundHoldResolution, f.clock.Now().Add(time.Duration(i)*time.Hour)); err != nil {
			t.Fatal(err)
		}
	}
	f.officer(t, payoutMakerID, path, "", 200, holdRef)
	if f.flag(t) != path {
		t.Fatal("flag replay changed verification")
	}
}

func (f verificationFixture) openClaim(t *testing.T) RefundClaim {
	t.Helper()
	rec := payoutHTTP(t, f.handler, payoutOwner(), http.MethodPost, refundTestPath, refundTestBody(f.payout))
	var claim RefundClaim
	if rec.Code != 201 || json.Unmarshal(rec.Body.Bytes(), &claim) != nil || claim.PauseReason != filingHold || claim.State != refundVerifying || len(claim.Pauses) != 1 || claim.Pauses[0].Reason != filingHold {
		t.Fatalf("waiting claim = %d %s", rec.Code, rec.Body)
	}
	return claim
}

func TestFlaggedClaimWaitsForAppliedRelease(t *testing.T) {
	t.Parallel()
	f := newVerificationFixture(t)
	f.ledger.posted = true
	path := f.flag(t)
	claim := f.openClaim(t)
	if path != verificationRoute+claim.VerificationReference {
		t.Fatal("duplicate verification")
	}
	_, err := f.approval.Open(t.Context(), OpenReview{TargetKind: refundApprovalKind, TargetReference: claim.Reference, Maker: payoutMakerID, Amount: claim.Amount})
	if api.Status(err) != http.StatusConflict || conflictReason(err) != domain.ReasonRefundHoldActive {
		t.Fatalf("claim decision = %v", err)
	}
	f.officer(t, payoutMakerID, path+decisionSuffix, `{"revision":2,"decision":"release"}`, 422, "evidence_required")
	f.officer(t, payoutMakerID, path+decisionSuffix, decisionBody(2, decisionRelease), 200, verificationPending)
	f.officer(t, payoutCheckerID, path+decisionSuffix, `{"revision":3,"decision":"approve"}`, 200, verificationReleasing)
	f.assertClaim(t, claim.Reference, refundVerifying, 0, true)
	later := &mutableClock{at: f.clock.Now().AddDate(0, 0, 30)}
	job := RefundClock{Store: f.store, Clock: later, Pack: f.pack}
	if err := job.RunDaily(t.Context(), ""); err != nil {
		t.Fatal(err)
	}
	f.assertClaim(t, claim.Reference, refundVerifying, 0, true)
	f.clock = later
	f.confirmRelease(t)
	f.assertClaim(t, claim.Reference, refundSubmitted, 1, false)
}

func (f verificationFixture) confirmRelease(t *testing.T) {
	t.Helper()
	consumer := NewAnswerConsumer(f.store, f.clock, RefundAnswerHandlers(f.ledger, f.clock, f.pack, f.registry, &stubFilingFacts{}))
	for range 2 {
		consumeAnswer(t.Context(), t, consumer, "applied-credit", accountingcontract.ActionInstructionApplied,
			`{"schema_id":"InstructionApplied","schema_version":1,"message":"refund_hold_released","reference":"CR-2","subject":"CR-2"}`)
	}
}

func (f verificationFixture) assertClaim(t *testing.T, ref, state string, count int, paused bool) {
	t.Helper()
	rec := payoutHTTP(t, f.handler, payoutOwner(), http.MethodGet, "/api/v1/refund-claims/"+ref, "")
	if rec.Code != 200 || !strings.Contains(rec.Body.String(), `"state":"`+state+`"`) || strings.Contains(rec.Body.String(), `"pause_reason":"filing_hold"`) != paused {
		t.Fatalf("claim = %d %s", rec.Code, rec.Body)
	}
	var sent int
	var waiting bool
	err := f.store.QueryRow(t.Context(), `SELECT (SELECT count(*) FROM payments.outbox WHERE subject=$1),
		p.closed_at IS NULL FROM payments.refund_verification v JOIN payments.refund_clock_pause p ON v.pause_id=p.id
		WHERE p.claim_reference=$1 AND p.reason='filing_hold'`, ref).Scan(&sent, &waiting)
	if err != nil || sent != count || waiting != paused {
		t.Fatalf("sent = %d, paused = %v, err = %v", sent, waiting, err)
	}
}

func TestDeclinedVerificationRefusesWithoutCancellation(t *testing.T) {
	t.Parallel()
	f := newVerificationFixture(t)
	claim := f.openClaim(t)
	path := verificationRoute + claim.VerificationReference + decisionSuffix
	f.officer(t, payoutMakerID, path, decisionBody(1, decisionDecline), 200, verificationPending)
	f.officer(t, payoutCheckerID, path, approveBody, 200, verificationDeclined)
	f.assertClaim(t, claim.Reference, RefundClaimStateRejected, 0, false)
	if got := loadInstructionCounts(t.Context(), t, f.store); got.outbox != 0 {
		t.Fatalf("unexpected instruction: %+v", got)
	}
}

func TestClaimJoinsReleaseBeforeConfirmation(t *testing.T) {
	t.Parallel()
	f := newVerificationFixture(t)
	f.ledger.posted = true
	path := f.flag(t) + decisionSuffix
	f.officer(t, payoutMakerID, path, decisionBody(1, decisionRelease), 200, verificationPending)
	f.officer(t, payoutCheckerID, path, approveBody, 200, verificationReleasing)
	f.ledger.credit.Credits[0].Held = false
	f.ledger.credit.Free, f.ledger.credit.Held = f.ledger.credit.Reservable, "0.00"
	claim := f.openClaim(t)
	f.assertClaim(t, claim.Reference, refundVerifying, 0, true)
	f.confirmRelease(t)
	f.assertClaim(t, claim.Reference, refundSubmitted, 1, false)
}

func TestClaimResolvesEarlyFlagBeforeHourlyJob(t *testing.T) {
	t.Parallel()
	f := newVerificationFixture(t)
	path := f.flag(t)
	f.ledger.posted = true
	claim := f.openClaim(t)
	if path != verificationRoute+claim.VerificationReference || path != f.flag(t) {
		t.Fatal("claim split the pending verification")
	}
	f.officer(t, payoutMakerID, path, "", 200, holdRef)
	f.officer(t, payoutMakerID, path+decisionSuffix, "{", 400, "")
	f.officer(t, payoutMakerID, path+decisionSuffix, decisionBody(2, "unknown"), 422, "invalid")
	f.officer(t, payoutMakerID, path+"-other", "", 404, "")
	assertPayoutHTTPProblem(t, f.handler, payoutOwner(), payoutHTTPProblemCase{method: http.MethodGet, path: path, status: 403, reason: "role_missing"})
}

func TestVerificationReleaseWithoutClaimClosesOnAnswer(t *testing.T) {
	t.Parallel()
	f := newVerificationFixture(t)
	f.ledger.posted = true
	path := f.flag(t)
	f.officer(t, payoutMakerID, path+decisionSuffix, decisionBody(1, decisionRelease), 200, verificationPending)
	f.officer(t, payoutCheckerID, path+decisionSuffix, approveBody, 200, verificationReleasing)
	f.confirmRelease(t)
	f.officer(t, payoutCheckerID, path, "", 200, verificationReleased)
	if got := loadInstructionCounts(t.Context(), t, f.store); got.outbox != 1 {
		t.Fatalf("unexpected reservation: %+v", got)
	}
}
