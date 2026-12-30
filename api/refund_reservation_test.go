package api

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/accounting"
	"github.com/mtjikuzu/civiclevy/internal/auth"
	"github.com/mtjikuzu/civiclevy/internal/domain"
	"github.com/mtjikuzu/civiclevy/internal/paymentcontract"
	"github.com/mtjikuzu/civiclevy/internal/payments"
	"github.com/mtjikuzu/civiclevy/internal/wiring"
)

const (
	refundDay         = "2026-02-10"
	reservationAmount = "300.00"
)

func dispatchRefund(t *testing.T, env *testEnv) {
	t.Helper()
	filing, err := wiring.OpenFilingStore(t.Context(), env.databaseURL)
	if err != nil {
		t.Fatal(err)
	}
	defer filing.Close()
	svc, err := wiring.BuildContext(t.Context(), env.db, env.pack, env.clock, func(string) string { return "" },
		slog.New(slog.DiscardHandler), wiring.WithFilingStore(filing), wiring.WithAccountingStore(env.ledger),
		wiring.WithPaymentsStore(env.payments))
	if err != nil {
		t.Fatal(err)
	}
	for range 2 {
		result, err := svc.Dispatcher.DispatchDue(t.Context())
		if err != nil || result.Failed != 0 || result.DeadLettered != 0 {
			t.Fatalf("dispatch = %+v, %v", result, err)
		}
	}
}

func submitRefund(t *testing.T, env *testEnv, payout string) payments.RefundClaim {
	t.Helper()
	body := requestRefund(t, env, payout, reservationAmount, 201)
	var claim payments.RefundClaim
	if err := json.Unmarshal([]byte(body), &claim); err != nil || claim.State != "submitted" {
		t.Fatalf("submit = %s", body)
	}
	return claim
}

func TestRefundReservesUnheldCreditOnce(t *testing.T) {
	t.Parallel()
	env, payout := newRefundEnv(t)
	postRefundAssessment(t, env, "HELD", -10000, refundDay, true)
	postRefundAssessment(t, env, "FREE", -40000, refundDay, false)
	claim := submitRefund(t, env, payout)
	dispatchRefund(t, env)
	body := payoutHistoryRequest(t, env, "owner", "/api/v1/refund-claims/"+claim.Reference, "", 200)
	var read payments.RefundClaim
	if err := json.Unmarshal([]byte(body), &read); err != nil || read.State != "verifying" ||
		read.Revision != 3 || !strings.HasPrefix(read.Reference, "RFC-") || read.HeldCredit != "100.00" {
		t.Fatalf("after delivery = %s", body)
	}
	replayRefundReservation(t, env, claim.Reference)
}

func TestRefundRefusalReportsJournalLock(t *testing.T) {
	t.Parallel()
	env, payout := newRefundEnv(t)
	postRefundAssessment(t, env, "FREE", -40000, refundDay, false)
	var holder string
	err := env.ledger.QueryRow(t.Context(), `INSERT INTO request
		(kind,taxpayer_reference,office,payload,amount_minor,maker,locks_taxpayer,state)
		VALUES ('adjustment','taxpayer-payout','office','{}',1,'officer',true,'pending_approval')
		RETURNING request_reference`).Scan(&holder)
	if err != nil {
		t.Fatal(err)
	}
	claim := submitRefund(t, env, payout)
	dispatchRefund(t, env)
	body := payoutHistoryRequest(t, env, "owner", "/api/v1/refund-claims/"+claim.Reference, "", 409)
	if !strings.Contains(body, "journal_lock_active") || !strings.Contains(body, holder) {
		t.Fatalf("lock refusal = %s", body)
	}
	var state string
	if err := env.payments.QueryRow(t.Context(), `SELECT state FROM payments.refund_claim WHERE reference=$1`, claim.Reference).Scan(&state); err != nil || state != "refused" {
		t.Fatalf("state = %s, %v", state, err)
	}
}

func TestRefundLateHoldOpensVerificationAndResumes(t *testing.T) {
	t.Parallel()
	env, payout := newRefundEnv(t)
	postRefundAssessment(t, env, "FREE", -40000, refundDay, false)
	postRefundAssessment(t, env, "HELD", -10000, refundDay, true)
	claim := submitRefund(t, env, payout)
	_, err := env.ledger.Exec(t.Context(), `INSERT INTO credit_reservation
		(credit_id,purpose,reference,amount_minor,reserved_at)
		SELECT id,'other','earlier',15000,$1 FROM credit WHERE NOT EXISTS
		(SELECT FROM accounting.hold WHERE credit_id=credit.id)`, env.clock.Now())
	if err != nil {
		t.Fatal(err)
	}
	dispatchRefund(t, env)
	assertRefundWaitAndRelease(t, env, claim.Reference)
}

func assertRefundWaitAndRelease(t *testing.T, env *testEnv, ref string) {
	t.Helper()
	var credit string
	err := env.payments.QueryRow(t.Context(), `SELECT v.credit_reference
		FROM payments.refund_verification v JOIN payments.refund_claim c USING (credit_reference)
		WHERE c.reference=$1 AND c.state='verifying' AND v.state='open'`, ref).Scan(&credit)
	if err != nil {
		t.Fatal(err)
	}
	release := &paymentcontract.RefundHoldReleased{CreditReference: credit}
	*release.Marker() = domain.VersionOne("RefundHoldReleased")
	err = env.payments.WithTx(t.Context(), func(ctx context.Context, tx pgx.Tx) error {
		_, err := payments.AppendInstruction(ctx, tx, env.clock.Now(), payments.InstructionRequest{
			Message: "refund_hold_released", Reference: credit, Payload: release,
		})
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	dispatchRefund(t, env)
	dispatchRefund(t, env)
	body := payoutHistoryRequest(t, env, "owner", "/api/v1/refund-claims/"+ref, "", 200)
	if !strings.Contains(body, `"state":"verifying"`) {
		t.Fatalf("after hold release = %s", body)
	}
	if got := countRiskScores(t, env, ref); got != 1 {
		t.Fatalf("risk scores after hold release = %d, want 1", got)
	}
	assertLedgerReservation(t, env, ref)
}

func countRiskScores(t *testing.T, env *testEnv, ref string) int {
	t.Helper()
	var count int
	if err := env.payments.QueryRow(t.Context(), `SELECT count(*) FROM payments.risk_score
		WHERE claim_reference=$1`, ref).Scan(&count); err != nil {
		t.Fatal(err)
	}
	return count
}

func assertLedgerReservation(t *testing.T, env *testEnv, ref string) {
	t.Helper()
	var total int64
	var answers int
	err := env.ledger.QueryRow(t.Context(), `SELECT sum(amount_minor),
		(SELECT count(*) FROM outbox WHERE subject=$1 AND event_type='io.civiclevy.accounting.refund_reserved')
		FROM credit_reservation WHERE reference=$1 AND state='active'`, ref).Scan(&total, &answers)
	if err != nil || total != 30000 || answers != 1 {
		t.Fatalf("reserved = %d, answers = %d, err = %v", total, answers, err)
	}
}

func replayRefundReservation(t *testing.T, env *testEnv, ref string) {
	t.Helper()
	var input paymentcontract.RefundReservationRequested
	err := env.payments.QueryRow(t.Context(), `SELECT data FROM payments.outbox WHERE subject=$1`, ref).Scan(&input)
	if err != nil || input.RefundReference != ref || input.Amount != reservationAmount {
		t.Fatalf("reservation = %+v, %v", input, err)
	}
	ledger := accounting.RefundReservations{Store: env.ledger, Clock: env.clock, Pack: env.pack,
		PublishReserved: func(context.Context, pgx.Tx, string, time.Time, accounting.RefundReserved) error {
			return fmt.Errorf("duplicate reservation for %s", ref)
		}}
	if err := ledger.Reserve(t.Context(), "redelivery", &input); err != nil {
		t.Fatal(err)
	}
	assertLedgerReservation(t, env, ref)
}

func TestConcurrentRefundClaimsHaveOneWinner(t *testing.T) {
	t.Parallel()
	env, payout := newRefundEnv(t)
	postRefundAssessment(t, env, "FREE", -40000, refundDay, false)
	path := refundClaimPath(t, env)
	body := fmt.Sprintf(`{"amount":%q,"payout_account_reference":%q}`, reservationAmount, payout)
	start := make(chan struct{})
	results := make(chan *httptest.ResponseRecorder, 2)
	for range 2 {
		go func() {
			req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, path, strings.NewReader(body))
			req.Header.Set(auth.SyntheticPrincipalHeader, "owner")
			req.Header.Set("Content-Type", "application/json")
			rec := httptest.NewRecorder()
			<-start
			env.server.ServeHTTP(rec, req)
			results <- rec
		}()
	}
	close(start)
	first, second := <-results, <-results
	if second.Code == http.StatusCreated {
		first, second = second, first
	}
	if first.Code != http.StatusCreated || second.Code != http.StatusConflict || !strings.Contains(second.Body.String(), "claim_already_open") {
		t.Fatalf("concurrent results = %d %s, %d %s", first.Code, first.Body, second.Code, second.Body)
	}
	var count int
	if err := env.payments.QueryRow(t.Context(), `SELECT count(*) FROM payments.refund_reservation`).Scan(&count); err != nil || count != 1 {
		t.Fatalf("reservations = %d, %v", count, err)
	}
}
