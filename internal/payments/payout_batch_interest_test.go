package payments

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/accountingcontract"
	"github.com/mtjikuzu/civiclevy/internal/audit"
	"github.com/mtjikuzu/civiclevy/internal/delivery"
	"github.com/mtjikuzu/civiclevy/internal/domain"
	"github.com/mtjikuzu/civiclevy/internal/paymentcontract"
)

func claimInterestCreditedEvent(t *testing.T, st *Store, claim, payable, interest string) delivery.Event {
	t.Helper()
	var reference string
	var days int
	err := st.QueryRow(t.Context(), `SELECT i.reference,n.days
		FROM payments.refund_interest_notice n
		JOIN payments.instruction i ON i.id=n.instruction_id
		WHERE n.claim_reference=$1 ORDER BY n.notice_day DESC LIMIT 1`, claim).
		Scan(&reference, &days)
	if err != nil {
		t.Fatalf("interest notice for %s: %v", claim, err)
	}
	body := fmt.Sprintf(`{"schema_id":"RefundInterestCredited","schema_version":1,`+
		`"refund_reference":%q,"days_of_delay":%d,"interest_credited":%q,"payable":%q}`,
		claim, days, interest, payable)
	event := answerTestEvent(accountingcontract.ActionRefundInterestCredited,
		"refund-interest-credited-"+instructionEventID(paymentcontract.RefundInterestAction, reference), body)
	event.Subject = claim
	return event
}

func newInterestAnswerConsumer(env payoutBatchTestEnv) *AnswerConsumer {
	claims := refundClaims{pack: env.pack, writer: audit.NewWriter(env.clock)}
	return NewAnswerConsumer(env.store, env.clock, map[string]InstructionAnswerHandler{
		paymentcontract.RefundInterestAction: claims.answerInterest,
	})
}

func seedLatePayoutClaim(t *testing.T, env payoutBatchTestEnv) {
	t.Helper()
	seed := defaultPayoutBatchClaim(env)
	now := env.clock.Now().UTC()
	seed.CreatedAt = now.AddDate(0, -2, 0)
	seedPayoutBatchQueuedClaim(t, env, seed)
}

func TestPayoutBatchPrepareWaitsForInterestAnswer(t *testing.T) {
	t.Parallel()
	env := newPayoutBatchTestEnv(t, true)
	seedLatePayoutClaim(t, env)
	handler := NewPayoutBatchHandler(env.svc)
	actor := fundingOfficer(payoutBatchTestActor)
	rec := payoutHTTP(t, handler, actor, http.MethodPost, PayoutBatchesPath,
		`{"claims":["`+payoutBatchTestClaimOne+`"]}`)
	if rec.Code != http.StatusConflict || !strings.Contains(rec.Body.String(), `"reason":"interest_pending"`) {
		t.Fatalf("pending interest response = %d %s", rec.Code, rec.Body)
	}
	assertPayoutBatchRows(t, env.store, 0, 0)
	var instructions int
	if err := env.store.QueryRow(t.Context(), `SELECT count(*) FROM payments.instruction
		WHERE message=$1 AND state=$2`, paymentcontract.RefundInterestAction,
		InstructionStateSent).Scan(&instructions); err != nil || instructions != 1 {
		t.Fatalf("sent interest instructions = %d, err %v", instructions, err)
	}
}

func TestPayoutBatchPrepareFinalisesInterestBeforePayout(t *testing.T) {
	t.Parallel()
	env := newPayoutBatchTestEnv(t, true)
	seedLatePayoutClaim(t, env)
	actor := fundingOfficer(payoutBatchTestActor)
	_, err := env.svc.Prepare(t.Context(), actor, "req-interest-pending",
		PayoutBatchRequest{Claims: []string{payoutBatchTestClaimOne}})
	if conflictReason(err) != domain.ReasonInterestPending {
		t.Fatalf("first prepare = %v, want interest_pending", err)
	}
	consumer := newInterestAnswerConsumer(env)
	event := claimInterestCreditedEvent(t, env.store, payoutBatchTestClaimOne, "12517.12", "17.12")
	if err := consumer.Consume(t.Context(), event); err != nil {
		t.Fatal(err)
	}
	if err := consumer.Consume(t.Context(), event); err != nil {
		t.Fatal(err)
	}
	batch, err := env.svc.Prepare(t.Context(), actor, "req-interest-ready",
		PayoutBatchRequest{Claims: []string{payoutBatchTestClaimOne}})
	if err != nil {
		t.Fatalf("second prepare = %v", err)
	}
	if batch.Total != "12517.12" || batch.ControlSum != "12517.12" ||
		batch.Instructions[0].Amount != "12517.12" {
		t.Fatalf("batch after interest = %+v", batch)
	}
	var disbursed int
	if err := env.store.QueryRow(t.Context(), `SELECT count(*) FROM payments.outbox
		WHERE event_type=$1`, paymentcontractType(payoutRefundDisbursedAction)).Scan(&disbursed); err != nil || disbursed != 0 {
		t.Fatalf("refund_disbursed before bank settlement = %d, err %v", disbursed, err)
	}
}

func assertRefundDisbursedAmount(t *testing.T, env payoutBatchTestEnv, want string) {
	t.Helper()
	var raw []byte
	err := env.store.QueryRow(t.Context(), `SELECT data FROM payments.outbox
		WHERE event_type=$1 AND subject=$2 ORDER BY sequence DESC LIMIT 1`,
		paymentcontractType(payoutRefundDisbursedAction), payoutBatchTestClaimOne).Scan(&raw)
	if err != nil {
		t.Fatalf("refund_disbursed outbox: %v", err)
	}
	var payload struct {
		Amount string `json:"amount"`
	}
	if err := json.Unmarshal(raw, &payload); err != nil || payload.Amount != want {
		t.Fatalf("refund_disbursed = %s, err %v", raw, err)
	}
}

func TestRefundInterestStatementSumsTwoRefundsInYear(t *testing.T) {
	t.Parallel()
	f := newRefundListFixture(t)
	if _, err := f.store.Exec(t.Context(), `UPDATE payments.refund_claim
		SET state='withdrawn' WHERE reference=$1`, f.claim.Reference); err != nil {
		t.Fatal(err)
	}
	second := f.claim
	second.Reference = "refund-list-2"
	insertRefundListClaim(t, f.store, f.pack, second)
	consumer := NewAnswerConsumer(f.store, f.clock,
		map[string]InstructionAnswerHandler{
			paymentcontract.RefundInterestAction: refundClaims{
				pack: f.pack, writer: audit.NewWriter(f.clock),
			}.answerInterest,
		})
	for i, detail := range []struct{ claim, payable, interest string }{
		{"refund-list-1", "12517.12", "17.12"},
		{"refund-list-2", "3003.00", "3.00"},
	} {
		reference := detail.claim + ":2026-12-15"
		err := f.store.WithTx(t.Context(), func(ctx context.Context, tx pgx.Tx) error {
			_, err := AppendInstruction(ctx, tx, f.clock.Now(), InstructionRequest{
				Message: paymentcontract.RefundInterestAction, Reference: reference,
				Payload: refundInterestDuePayload(detail.claim, []paymentcontract.RefundInterestInterval{
					{From: "2026-12-14", To: "2026-12-14"},
				}),
			})
			return err
		})
		if err != nil {
			t.Fatalf("seed interest instruction %d: %v", i, err)
		}
		body := fmt.Sprintf(`{"schema_id":"RefundInterestCredited","schema_version":1,`+
			`"refund_reference":%q,"days_of_delay":1,"interest_credited":%q,"payable":%q}`,
			detail.claim, detail.interest, detail.payable)
		event := answerTestEvent(accountingcontract.ActionRefundInterestCredited,
			"refund-interest-credited-"+instructionEventID(paymentcontract.RefundInterestAction, reference), body)
		event.Subject = detail.claim
		if err := consumer.Consume(t.Context(), event); err != nil {
			t.Fatalf("answer %d: %v", i, err)
		}
	}
	path := RefundInterestStatementsPath + "?taxpayer_reference=" +
		url.QueryEscape(payoutTestTaxpayer) + "&year=2026"
	rec := payoutHTTP(t, f.handler, payoutOwner(), http.MethodGet, path, "")
	if rec.Code != http.StatusOK {
		t.Fatalf("statement = %d %s", rec.Code, rec.Body)
	}
	var statement RefundInterestStatement
	if err := json.Unmarshal(rec.Body.Bytes(), &statement); err != nil {
		t.Fatal(err)
	}
	if statement.Year != 2026 || statement.Currency != f.pack.Currency ||
		statement.TotalInterest != "20.12" || len(statement.Refunds) != 2 ||
		statement.Refunds[0].RefundReference != "refund-list-1" ||
		statement.Refunds[0].Interest != "17.12" ||
		statement.Refunds[1].RefundReference != "refund-list-2" ||
		statement.Refunds[1].Interest != "3.00" {
		t.Fatalf("statement = %+v", statement)
	}
	empty := payoutHTTP(t, f.handler, payoutOwner(), http.MethodGet,
		RefundInterestStatementsPath+"?taxpayer_reference="+url.QueryEscape(payoutTestTaxpayer)+"&year=2025", "")
	var noInterest RefundInterestStatement
	if empty.Code != http.StatusOK || json.Unmarshal(empty.Body.Bytes(), &noInterest) != nil ||
		noInterest.TotalInterest != "0.00" || len(noInterest.Refunds) != 0 {
		t.Fatalf("empty year = %d %s", empty.Code, empty.Body)
	}
}
