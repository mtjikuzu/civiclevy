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

	"github.com/mtjikuzu/civiclevy/internal/accountingcontract"
	"github.com/mtjikuzu/civiclevy/internal/audit"
	"github.com/mtjikuzu/civiclevy/internal/auth"
	"github.com/mtjikuzu/civiclevy/internal/delivery"
	"github.com/mtjikuzu/civiclevy/internal/domain"
	"github.com/mtjikuzu/civiclevy/internal/paymentcontract"
)

const (
	payoutResultReason       = "AC04"
	payoutResultOtherReason  = "AM04"
	payoutResultStatusOne    = "STATUS-RJCT-1"
	payoutResultReturnEvent  = "return-1"
	payoutResultRefundType   = "io.civiclevy.payments.refund_failed"
	payoutResultRecalledType = "io.civiclevy.payments.refund_recalled"
	payoutResultEventClaim   = "RFC-1"
	payoutResultMissing      = "RFC-MISSING"
	payoutResultGroup        = "PART"
	payoutResultCreated      = "2026-12-15T12:05:00Z"
)

func TestNormalizePayoutOutcome(t *testing.T) {
	t.Parallel()
	cases := []struct {
		raw                 string
		wantFrom, wantTo    string
		wantMessage, schema string
	}{
		{" failed ", PayoutInstructionStateSent, PayoutInstructionStateFailed, refundFailedMessage, refundFailedSchema},
		{"unclaimed", PayoutInstructionStateSettled, PayoutInstructionStateUnclaimed, refundRecalledMessage, refundRecalledSchema},
		{"written_back", PayoutInstructionStateSettled, PayoutInstructionStateRecalled, refundRecalledMessage, refundRecalledSchema},
		{"written back", PayoutInstructionStateSettled, PayoutInstructionStateRecalled, refundRecalledMessage, refundRecalledSchema},
		{"recalled", PayoutInstructionStateSettled, PayoutInstructionStateRecalled, refundRecalledMessage, refundRecalledSchema},
	}
	for _, tc := range cases {
		decision, err := normalizePayoutOutcome(tc.raw)
		if err != nil || decision.from != tc.wantFrom || decision.to != tc.wantTo ||
			decision.message != tc.wantMessage || decision.schema != tc.schema {
			t.Errorf("%q outcome = %+v, %v", tc.raw, decision, err)
		}
	}
	for _, raw := range []string{"", "confirmed", "other"} {
		if _, err := normalizePayoutOutcome(raw); err == nil {
			t.Errorf("outcome %q accepted", raw)
		}
	}
}

func TestCheckPayoutOutcomeState(t *testing.T) {
	t.Parallel()
	failed, _ := normalizePayoutOutcome(PayoutOutcomeFailed)
	unclaimed, _ := normalizePayoutOutcome(PayoutOutcomeUnclaimed)
	cases := []struct {
		name       string
		state      string
		decision   payoutOutcomeDecision
		wantReason domain.Code
	}{
		{"failed from sent", PayoutInstructionStateSent, failed, ""},
		{"unclaimed from settled", PayoutInstructionStateSettled, unclaimed, ""},
		{"already failed", PayoutInstructionStateFailed, failed, domain.ReasonPayoutAlreadySettled},
		{"already recalled", PayoutInstructionStateRecalled, failed, domain.ReasonPayoutAlreadySettled},
		{"failed on settled", PayoutInstructionStateSettled, failed, domain.ReasonPayoutAlreadySettled},
		{"unclaimed on sent", PayoutInstructionStateSent, unclaimed, domain.ReasonInvalidState},
		{"unclaimed on queued", PayoutInstructionStateQueued, unclaimed, domain.ReasonInvalidState},
	}
	for _, tc := range cases {
		err := checkPayoutOutcomeState(tc.state, tc.decision)
		if conflictReason(err) != tc.wantReason {
			t.Errorf("%s: error = %v, want %s", tc.name, err, tc.wantReason)
		}
	}
}

func TestDecodeRefundReturnedEvent(t *testing.T) {
	t.Parallel()
	valid := `{"schema_id":"RefundReturned","schema_version":1,"refund_reference":"RFC-1","journal_reference":"JRN-1"}`
	event := delivery.Event{
		Source: accountingcontract.Source, Type: accountingcontract.EventType(RefundReturnedAction),
		Subject: payoutResultEventClaim, Data: []byte(valid),
	}
	if got, err := decodeRefundReturnedEvent(event); err != nil || got != payoutResultEventClaim {
		t.Fatalf("decode valid return = %q, %v", got, err)
	}
	event.Action = RefundReturnedAction
	if got, err := decodeRefundReturnedEvent(event); err != nil || got != payoutResultEventClaim {
		t.Fatalf("decode action return = %q, %v", got, err)
	}
	bad := []struct {
		name   string
		mutate func(*delivery.Event)
	}{
		{"wrong source", func(e *delivery.Event) { e.Source = "urn:civiclevy:payments" }},
		{"wrong action", func(e *delivery.Event) { e.Type = accountingcontract.EventType("refund_ready") }},
		{"malformed json", func(e *delivery.Event) { e.Data = []byte("{") }},
		{"wrong schema", func(e *delivery.Event) {
			e.Data = []byte(`{"schema_id":"RefundReturned","schema_version":2,"refund_reference":"RFC-1","journal_reference":"JRN-1"}`)
		}},
		{"missing version", func(e *delivery.Event) {
			e.Data = []byte(`{"schema_id":"RefundReturned","refund_reference":"RFC-1","journal_reference":"JRN-1"}`)
		}},
		{"subject mismatch", func(e *delivery.Event) { e.Subject = "RFC-2" }},
		{"missing journal", func(e *delivery.Event) {
			e.Data = []byte(`{"schema_id":"RefundReturned","schema_version":1,"refund_reference":"RFC-1"}`)
		}},
	}
	for _, tc := range bad {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			invalid := event
			invalid.Action = ""
			tc.mutate(&invalid)
			if _, err := decodeRefundReturnedEvent(invalid); err == nil {
				t.Fatalf("decode %s succeeded", tc.name)
			}
		})
	}
}

func refundReturnedEvent(reference, eventID string) delivery.Event {
	return delivery.Event{
		ID: eventID, Source: accountingcontract.Source,
		Type:   accountingcontract.EventType(RefundReturnedAction),
		Action: RefundReturnedAction, Subject: reference,
		Data: []byte(`{"schema_id":"RefundReturned","schema_version":1,"refund_reference":"` +
			reference + `","journal_reference":"JRN-9"}`),
	}
}

func returnedOutcomeTestCount(t *testing.T, st *Store, query string, args ...any) int {
	t.Helper()
	var count int
	if err := st.QueryRow(t.Context(), query, args...).Scan(&count); err != nil {
		t.Fatal(err)
	}
	return count
}

func loadStatusOutcome(t *testing.T, env payoutReleaseTestEnv, batchRef, status, reason string) {
	t.Helper()
	xml := payoutStatusTestXML(payoutResultStatusOne, batchRef, payoutResultCreated, payoutResultGroup,
		payoutStatusTestLine{endToEnd: payoutBatchTestClaimOne, status: status, reason: reason})
	if _, err := statusServiceForTest(env).Load(t.Context(), fundingOfficer(payoutBatchTestActor),
		"req-"+payoutResultStatusOne, xml); err != nil {
		t.Fatal(err)
	}
}

func assertRefundInstructionSent(t *testing.T, env payoutReleaseTestEnv, eventType, message, schema string) {
	t.Helper()
	var count int
	if err := env.store.QueryRow(t.Context(), `SELECT count(*) FROM payments.outbox
		WHERE event_type=$1 AND subject=$2`, eventType, payoutBatchTestClaimOne).Scan(&count); err != nil || count != 1 {
		t.Fatalf("%s outbox rows = %d, err %v", eventType, count, err)
	}
	var raw []byte
	if err := env.store.QueryRow(t.Context(), `SELECT data FROM payments.outbox
		WHERE event_type=$1 AND subject=$2`, eventType, payoutBatchTestClaimOne).Scan(&raw); err != nil {
		t.Fatal(err)
	}
	var payload struct {
		SchemaID        string `json:"schema_id"`
		SchemaVersion   int    `json:"schema_version"`
		RefundReference string `json:"refund_reference"`
	}
	if err := json.Unmarshal(raw, &payload); err != nil {
		t.Fatal(err)
	}
	if payload.SchemaID != schema || payload.SchemaVersion != 1 ||
		payload.RefundReference != payoutBatchTestClaimOne {
		t.Fatalf("%s payload = %+v", message, payload)
	}
	if got := returnedOutcomeTestCount(t, env.store, `SELECT count(*) FROM payments.instruction
		WHERE message=$1 AND reference=$2 AND state='sent'`, message, payoutBatchTestClaimOne); got != 1 {
		t.Fatalf("%s instruction rows = %d", message, got)
	}
}

func TestStatusFileRejectionReturnsPayoutAndSuspendsAccount(t *testing.T) {
	t.Parallel()
	env := newPayoutReleaseTestEnv(t)
	batch := releasedBatchForStatusTest(t, env)
	loadStatusOutcome(t, env, batch.Reference,
		payoutStatusRejectedCode, payoutResultReason)
	assertPayoutOutcomeInstructionState(t, env, batch.Reference, PayoutInstructionStateFailed)
	assertRefundInstructionSent(t, env, payoutResultRefundType, refundFailedMessage, refundFailedSchema)
	secondRejection := payoutStatusTestXML("STATUS-RJCT-2", batch.Reference, "2026-12-15T12:06:00Z", payoutResultGroup,
		payoutStatusTestLine{endToEnd: payoutBatchTestClaimOne, status: payoutStatusRejectedCode, reason: payoutResultReason})
	if _, err := statusServiceForTest(env).Load(t.Context(), fundingOfficer(payoutBatchTestActor),
		"req-second-reject", secondRejection); err != nil {
		t.Fatal(err)
	}
	assertRefundInstructionSent(t, env, payoutResultRefundType, refundFailedMessage, refundFailedSchema)
	repeated := payoutStatusTestXML(payoutResultStatusOne, batch.Reference, payoutResultCreated, payoutResultGroup,
		payoutStatusTestLine{endToEnd: payoutBatchTestClaimOne, status: payoutStatusRejectedCode, reason: payoutResultReason})
	if _, err := statusServiceForTest(env).Load(t.Context(), fundingOfficer(payoutBatchTestActor),
		"req-repeat", repeated); conflictReason(err) != domain.ReasonStatusFileAlreadyLoaded {
		t.Fatalf("repeated status file = %v", err)
	}
	var reason string
	if err := env.store.QueryRow(t.Context(), `SELECT reason FROM core.history_record
		WHERE target_kind='payout_instruction' AND action=$1`, payoutInstructionFailedAction).Scan(&reason); err != nil ||
		reason != payoutResultReason {
		t.Fatalf("failed history reason = %q, err %v", reason, err)
	}
	consumer := NewRefundReturnConsumer(env.store, env.clock)
	if err := consumer.Consume(context.Background(),
		refundReturnedEvent(payoutBatchTestClaimOne, payoutResultReturnEvent)); err != nil {
		t.Fatal(err)
	}
	assertClaimReturnedAndAccountSuspended(t, env)
	if err := consumer.Consume(context.Background(),
		refundReturnedEvent(payoutBatchTestClaimOne, "return-2")); err != nil {
		t.Fatal(err)
	}
	if err := consumer.Consume(context.Background(),
		refundReturnedEvent(payoutResultMissing, "return-missing")); err != nil {
		t.Fatalf("unknown return claim = %v", err)
	}
	wrongSource := refundReturnedEvent(payoutBatchTestClaimOne, "return-wrong")
	wrongSource.Source = "urn:other"
	if err := consumer.Consume(context.Background(), wrongSource); err == nil {
		t.Fatal("unsupported return source succeeded")
	}
	if err := (&RefundReturnConsumer{}).Consume(context.Background(),
		refundReturnedEvent(payoutBatchTestClaimOne, payoutResultReturnEvent)); !errors.Is(err, domain.ErrUnavailable) {
		t.Fatalf("unwired return consumer = %v", err)
	}
	assertReturnConsumerOnce(t, env)
	assertSuspendedAccountRead(t, env)
}

func assertPayoutOutcomeInstructionState(t *testing.T, env payoutReleaseTestEnv, batchRef, want string) {
	t.Helper()
	var state string
	if err := env.store.QueryRow(t.Context(), `SELECT state FROM payments.payout_instruction
		WHERE batch_reference=$1 AND line_number=1`, batchRef).Scan(&state); err != nil || state != want {
		t.Fatalf("instruction state = %q, err %v; want %q", state, err, want)
	}
}

func assertClaimReturnedAndAccountSuspended(t *testing.T, env payoutReleaseTestEnv) {
	t.Helper()
	var state, accountState, account, claimReason, accountReason string
	var revision int
	err := env.store.QueryRow(t.Context(), `SELECT c.state,c.revision,c.payout_account_reference,
		(SELECT state FROM payments.payout_account a WHERE a.reference=c.payout_account_reference)
		FROM payments.refund_claim c WHERE c.reference=$1`, payoutBatchTestClaimOne).
		Scan(&state, &revision, &account, &accountState)
	if err != nil || state != RefundClaimStateReturned || revision != 2 ||
		accountState != PayoutAccountStateSuspended {
		t.Fatalf("claim return = %s rev %d account %s/%s, err %v",
			state, revision, account, accountState, err)
	}
	assertReturnHistoryReasons(t, env, &claimReason, &accountReason)
}

func assertReturnHistoryReasons(t *testing.T, env payoutReleaseTestEnv,
	claimReason, accountReason *string,
) {
	t.Helper()
	err := env.store.QueryRow(t.Context(), `SELECT
		(SELECT reason FROM core.history_record WHERE target=$1 AND action=$2 ORDER BY id DESC LIMIT 1),
		(SELECT h.reason FROM core.history_record h JOIN payments.refund_claim c
		 ON h.target=c.payout_account_reference WHERE c.reference=$1 AND h.action=$3
		 ORDER BY h.id DESC LIMIT 1)`,
		payoutBatchTestClaimOne, RefundClaimReturnedAction, PayoutAccountSuspendedAction).
		Scan(claimReason, accountReason)
	if err != nil || *claimReason != payoutResultReason || *accountReason != payoutResultReason {
		t.Fatalf("return reasons = %q/%q, err %v", *claimReason, *accountReason, err)
	}
}

func assertReturnConsumerOnce(t *testing.T, env payoutReleaseTestEnv) {
	t.Helper()
	if got := returnedOutcomeTestCount(t, env.store, `SELECT count(*) FROM payments.outbox
		WHERE event_type=$1 AND subject=$2`, RefundReturnedNotifiedType, payoutBatchTestClaimOne); got != 1 {
		t.Fatalf("return notices = %d, want 1", got)
	}
	if got := returnedOutcomeTestCount(t, env.store, `SELECT count(*) FROM payments.instruction
		WHERE reference=$1 AND message IN ($2,$3) AND state=$4`, payoutBatchTestClaimOne,
		refundFailedMessage, refundRecalledMessage, InstructionStateAnswered); got != 1 {
		t.Fatalf("answered return instructions = %d, want 1", got)
	}
	if got := returnedOutcomeTestCount(t, env.store, `SELECT count(*) FROM core.history_record
		WHERE target=$1 AND action=$2`, payoutBatchTestClaimOne, RefundClaimReturnedAction); got != 1 {
		t.Fatalf("return claim history = %d, want 1", got)
	}
	var raw []byte
	if err := env.store.QueryRow(t.Context(), `SELECT data FROM payments.outbox
		WHERE event_type=$1 AND subject=$2`, RefundReturnedNotifiedType, payoutBatchTestClaimOne).
		Scan(&raw); err != nil {
		t.Fatal(err)
	}
	var notice RefundReturnedNotified
	if err := json.Unmarshal(raw, &notice); err != nil {
		t.Fatal(err)
	}
	if notice.SchemaID != SchemaRefundReturnedNotified || notice.SchemaVersion != 1 ||
		notice.ClaimReference != payoutBatchTestClaimOne || notice.RefundReference != payoutBatchTestClaimOne ||
		notice.PayoutAccountReference != env.account.Reference || notice.Amount != "12500.00" ||
		notice.Reason != payoutResultReason || notice.TaxpayerReference == "" {
		t.Fatalf("return notice = %+v", notice)
	}
}

func assertSuspendedAccountRead(t *testing.T, env payoutReleaseTestEnv) {
	t.Helper()
	accounts := NewPayoutAccountService(PayoutAccountDeps{
		Store: env.store, Pack: env.pack, Clock: env.clock,
		Registry: payoutRegistry(), StepUp: payoutTestStepUp{valid: payoutTestCode},
	})
	account, err := accounts.Get(t.Context(), payoutOwner(), "req-read", env.account.Reference)
	if err != nil || account.State != PayoutAccountStateSuspended {
		t.Fatalf("suspended account read = %+v, %v", account, err)
	}
	if err := refundPayoutEligible(account.State); conflictReason(err) != domain.ReasonAccountSuspended {
		t.Fatalf("suspended account eligibility = %v", err)
	}
}

func TestPayoutOutcomeServiceRecordsUnclaimedAndRefusesRepeat(t *testing.T) {
	t.Parallel()
	env := newPayoutReleaseTestEnv(t)
	batch := releasedBatchForStatusTest(t, env)
	loadStatusOutcome(t, env, batch.Reference,
		payoutStatusSettledCode, "")
	svc := NewPayoutOutcomeService(PayoutStatusDeps{Store: env.store, Pack: env.pack, Clock: env.clock})
	actor := fundingOfficer(payoutBatchTestActor)
	if _, err := svc.RecordOutcome(t.Context(), payoutOwner(), "req-role", payoutBatchTestClaimOne,
		PayoutOutcomeRequest{Outcome: PayoutOutcomeUnclaimed}); conflictReason(err) != domain.ReasonRoleMissing {
		t.Fatalf("wrong role outcome = %v", err)
	}
	if _, err := svc.RecordOutcome(t.Context(), actor, "req-empty", "  ",
		PayoutOutcomeRequest{Outcome: PayoutOutcomeUnclaimed}); !errors.Is(err, domain.ErrNotFound) {
		t.Fatalf("empty instruction = %v", err)
	}
	if _, err := svc.RecordOutcome(t.Context(), actor, "req-unknown", payoutBatchTestClaimOne,
		PayoutOutcomeRequest{Outcome: "other"}); !isOutcomeIssue(err) {
		t.Fatalf("unknown outcome = %v", err)
	}
	out, err := svc.RecordOutcome(t.Context(), actor, "req-unclaimed", payoutBatchTestClaimOne,
		PayoutOutcomeRequest{Outcome: PayoutOutcomeUnclaimed, Reason: payoutResultReason})
	if err != nil || out.State != PayoutInstructionStateUnclaimed ||
		out.ClaimReference != payoutBatchTestClaimOne || out.Amount != "12500.00" {
		t.Fatalf("unclaimed outcome = %+v, %v", out, err)
	}
	assertPayoutOutcomeInstructionState(t, env, batch.Reference, PayoutInstructionStateUnclaimed)
	assertRefundInstructionSent(t, env, payoutResultRecalledType,
		refundRecalledMessage, refundRecalledSchema)
	var reason string
	if err := env.store.QueryRow(t.Context(), `SELECT reason FROM core.history_record
		WHERE target_kind='payout_instruction' AND action=$1`, payoutInstructionUnclaimedAction).
		Scan(&reason); err != nil || reason != payoutResultReason {
		t.Fatalf("unclaimed history reason = %q, err %v", reason, err)
	}
	if _, err := svc.RecordOutcome(t.Context(), actor, "req-repeat", payoutBatchTestClaimOne,
		PayoutOutcomeRequest{Outcome: PayoutOutcomeUnclaimed}); conflictReason(err) != domain.ReasonPayoutAlreadySettled {
		t.Fatalf("repeated outcome = %v", err)
	}
	if _, err := svc.RecordOutcome(t.Context(), actor, "req-missing", payoutResultMissing,
		PayoutOutcomeRequest{Outcome: PayoutOutcomeUnclaimed}); !errors.Is(err, domain.ErrNotFound) {
		t.Fatalf("missing instruction = %v", err)
	}
}

func isOutcomeIssue(err error) bool {
	var validation *fieldValidationError
	return errors.As(err, &validation) && len(validation.Issues) == 1 &&
		validation.Issues[0].Pointer == payoutOutcomePointer &&
		validation.Issues[0].Reason == string(domain.ReasonOutcomeUnknown)
}

func TestPayoutOutcomeServiceFailedAndWrittenBack(t *testing.T) {
	t.Parallel()
	env, batch := prepareReleasedTwoClaimBatch(t)
	svc := NewPayoutOutcomeService(PayoutStatusDeps{Store: env.store, Pack: env.pack, Clock: env.clock})
	actor := fundingOfficer(payoutBatchTestActor)
	failed, err := svc.RecordOutcome(t.Context(), actor, "req-failed", payoutBatchTestClaimOne,
		PayoutOutcomeRequest{Outcome: PayoutOutcomeFailed})
	if err != nil || failed.State != PayoutInstructionStateFailed {
		t.Fatalf("failed outcome = %+v, %v", failed, err)
	}
	status := payoutStatusTestXML("STATUS-ACSC", batch.Reference, payoutResultCreated, payoutResultGroup,
		payoutStatusTestLine{endToEnd: payoutStatusTestSecond, status: payoutStatusSettledCode})
	if _, err := statusServiceForTest(env).Load(t.Context(), actor, "req-acsc", status); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.RecordOutcome(t.Context(), actor, "req-failed-settled", payoutStatusTestSecond,
		PayoutOutcomeRequest{Outcome: PayoutOutcomeFailed}); conflictReason(err) != domain.ReasonPayoutAlreadySettled {
		t.Fatalf("failed on settled = %v", err)
	}
	recalled, err := svc.RecordOutcome(t.Context(), actor, "req-written-back", payoutStatusTestSecond,
		PayoutOutcomeRequest{Outcome: PayoutOutcomeWrittenBack, Reason: payoutResultOtherReason})
	if err != nil || recalled.State != PayoutInstructionStateRecalled {
		t.Fatalf("written back outcome = %+v, %v", recalled, err)
	}
	var state string
	if err := env.store.QueryRow(t.Context(), `SELECT state FROM payments.payout_instruction
		WHERE batch_reference=$1 AND line_number=1`, batch.Reference).Scan(&state); err != nil ||
		state != PayoutInstructionStateFailed {
		t.Fatalf("failed instruction state = %q, err %v", state, err)
	}
}

func TestBankLineRecallMovesSettledPayoutToRecalled(t *testing.T) {
	t.Parallel()
	env := newPayoutReleaseTestEnv(t)
	batch := releasedBatchForStatusTest(t, env)
	loadStatusOutcome(t, env, batch.Reference,
		payoutStatusSettledCode, "")
	reader := &returnTestReader{account: "refunds", lines: []StatementLine{{
		ID: 1, EntryReference: "RET-1", ValueOn: paymentTestDay, AmountMinor: -1250000,
		ReturnReasonCode: payoutResultReason, OriginalEntryReference: payoutBatchTestClaimOne,
		Returned: true,
	}, {
		ID: 2, EntryReference: "RET-2", ValueOn: paymentTestDay, AmountMinor: -1,
		ReferenceText: "unknown return", Returned: true,
	}}}
	jobs := problemTestJobs(t, env.store, env.pack, env.clock, reader)
	runBankJob(t, jobs, "recall")
	assertPayoutOutcomeInstructionState(t, env, batch.Reference, PayoutInstructionStateRecalled)
	assertRefundInstructionSent(t, env, payoutResultRecalledType,
		refundRecalledMessage, refundRecalledSchema)
	var outcome, reason string
	if err := env.store.QueryRow(t.Context(), `SELECT outcome,COALESCE(reason,'') FROM payments.bank_line
		WHERE ledger_line_id=1`).Scan(&outcome, &reason); err != nil ||
		outcome != bankReturnOutcome || reason != "" {
		t.Fatalf("bank line = %s/%s, err %v", outcome, reason, err)
	}
	if got := returnedOutcomeTestCount(t, env.store, `SELECT count(*) FROM payments.bank_line
		WHERE outcome=$1`, bankReturnOutcome); got != 2 {
		t.Fatalf("return bank lines = %d, want 2", got)
	}
	if err := NewRefundReturnConsumer(env.store, env.clock).Consume(context.Background(),
		refundReturnedEvent(payoutBatchTestClaimOne, payoutResultReturnEvent)); err != nil {
		t.Fatal(err)
	}
	assertClaimReturnedAndAccountSuspended(t, env)
	assertReturnConsumerOnce(t, env)
}

func TestMarkPayoutInstructionAnsweredReportsLedgerErrors(t *testing.T) {
	t.Parallel()
	env := newPayoutBatchTestEnv(t, true)
	err := env.store.WithTx(t.Context(), func(ctx context.Context, tx pgx.Tx) error {
		payload := &paymentcontract.Refund{RefundReference: payoutBatchTestClaimOne}
		*payload.Marker() = domain.VersionOne("RefundFailed")
		_, err := AppendInstruction(ctx, tx, env.clock.Now(), InstructionRequest{
			Message: refundFailedMessage, Reference: payoutBatchTestClaimOne, Payload: payload,
		})
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	cancelled, cancel := context.WithCancel(t.Context())
	cancel()
	err = env.store.WithTx(t.Context(), func(_ context.Context, tx pgx.Tx) error {
		return markPayoutInstructionAnswered(cancelled, tx, payoutBatchTestClaimOne, "cancelled",
			env.clock.Now(), refundFailedMessage)
	})
	if err == nil {
		t.Fatal("cancelled instruction lookup succeeded")
	}
	err = env.store.WithTx(t.Context(), func(ctx context.Context, tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `RESET ROLE;
			CREATE FUNCTION payments.fail_answer_update() RETURNS trigger LANGUAGE plpgsql AS $$
			BEGIN
				RAISE EXCEPTION 'injected answer update failure';
			END $$;
			CREATE TRIGGER fail_answer_update BEFORE UPDATE ON payments.instruction
				FOR EACH ROW EXECUTE FUNCTION payments.fail_answer_update();
			SET ROLE civiclevy_payments_runtime`); err != nil {
			return err
		}
		return markPayoutInstructionAnswered(ctx, tx, payoutBatchTestClaimOne, "failing",
			env.clock.Now(), refundFailedMessage)
	})
	if err == nil || !strings.Contains(err.Error(), "injected answer update failure") {
		t.Fatalf("failed instruction update = %v", err)
	}
}

func TestBankLineRecallMatchesEndToEndReference(t *testing.T) {
	t.Parallel()
	env := newPayoutReleaseTestEnv(t)
	batch := releasedBatchForStatusTest(t, env)
	loadStatusOutcome(t, env, batch.Reference, payoutStatusSettledCode, "")
	reader := &returnTestReader{account: "refunds", lines: []StatementLine{{
		ID: 1, EntryReference: "RET-E2E", ValueOn: paymentTestDay, AmountMinor: -1250000,
		ReturnReasonCode:          payoutResultReason,
		OriginalEndToEndReference: payoutBatchTestClaimOne, Returned: true,
	}}}
	jobs := problemTestJobs(t, env.store, env.pack, env.clock, reader)
	runBankJob(t, jobs, "recall-e2e")
	assertPayoutOutcomeInstructionState(t, env, batch.Reference, PayoutInstructionStateRecalled)
	assertRefundInstructionSent(t, env, payoutResultRecalledType,
		refundRecalledMessage, refundRecalledSchema)
}

func TestPayoutOutcomeHandlerRoutesAndRefusals(t *testing.T) {
	t.Parallel()
	env := newPayoutReleaseTestEnv(t)
	batch := releasedBatchForStatusTest(t, env)
	loadStatusOutcome(t, env, batch.Reference,
		payoutStatusSettledCode, "")
	handler := NewPayoutOutcomeHandler(NewPayoutOutcomeService(
		PayoutStatusDeps{Store: env.store, Pack: env.pack, Clock: env.clock}))
	path := strings.Replace(PayoutInstructionOutcomePath, "{instruction}", payoutBatchTestClaimOne, 1)
	actor := fundingOfficer(payoutBatchTestActor)
	if rec := payoutHTTP(t, handler, actor, http.MethodGet, path, ""); rec.Code != http.StatusMethodNotAllowed ||
		rec.Header().Get("Allow") != http.MethodPost {
		t.Fatalf("method guard = %d %s", rec.Code, rec.Body)
	}
	if rec := payoutHTTP(t, handler, auth.Principal{}, http.MethodPost, path, "{}"); rec.Code != http.StatusUnauthorized {
		t.Fatalf("anonymous = %d %s", rec.Code, rec.Body)
	}
	if rec := payoutHTTP(t, handler, payoutOwner(), http.MethodPost, path, "{}"); rec.Code != http.StatusForbidden ||
		!strings.Contains(rec.Body.String(), string(domain.ReasonRoleMissing)) {
		t.Fatalf("role guard = %d %s", rec.Code, rec.Body)
	}
	if rec := payoutHTTP(t, handler, actor, http.MethodPost, path, "{"); rec.Code != http.StatusBadRequest {
		t.Fatalf("bad json = %d %s", rec.Code, rec.Body)
	}
	if rec := payoutHTTP(t, handler, actor, http.MethodPost, path, `{"outcome":"other"}`); rec.Code != http.StatusUnprocessableEntity ||
		!strings.Contains(rec.Body.String(), `"pointer":"/outcome"`) ||
		!strings.Contains(rec.Body.String(), string(domain.ReasonOutcomeUnknown)) {
		t.Fatalf("unknown outcome = %d %s", rec.Code, rec.Body)
	}
	rec := payoutHTTP(t, handler, actor, http.MethodPost, path,
		`{"outcome":"unclaimed","reason":"`+payoutResultReason+`"}`)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"state":"unclaimed"`) {
		t.Fatalf("outcome = %d %s", rec.Code, rec.Body)
	}
	repeat := payoutHTTP(t, handler, actor, http.MethodPost, path, `{"outcome":"unclaimed"}`)
	if repeat.Code != http.StatusConflict || !strings.Contains(repeat.Body.String(), string(domain.ReasonPayoutAlreadySettled)) {
		t.Fatalf("repeat outcome = %d %s", repeat.Code, repeat.Body)
	}
	missing := strings.Replace(PayoutInstructionOutcomePath, "{instruction}", payoutResultMissing, 1)
	if rec := payoutHTTP(t, handler, actor, http.MethodPost, missing, `{"outcome":"unclaimed"}`); rec.Code != http.StatusNotFound {
		t.Fatalf("missing instruction = %d %s", rec.Code, rec.Body)
	}
	if rec := payoutHTTP(t, handler, actor, http.MethodGet, "/missing", ""); rec.Code != http.StatusNotFound {
		t.Fatalf("missing route = %d %s", rec.Code, rec.Body)
	}
}

func TestRefundReturnFallbackAndAlreadySuspendedAccount(t *testing.T) {
	t.Parallel()
	env := newPayoutBatchTestEnv(t, true)
	seedPayoutBatchQueuedClaim(t, env, defaultPayoutBatchClaim(env))
	consumer := NewRefundReturnConsumer(env.store, nil)
	if consumer.clock == nil {
		t.Fatal("return consumer with nil clock did not get a real clock")
	}
	if err := consumer.Consume(t.Context(),
		refundReturnedEvent(payoutBatchTestClaimOne, "return-fallback")); err != nil {
		t.Fatal(err)
	}
	assertFallbackReturnNotice(t, env, payoutBatchTestClaimOne)
	second := defaultPayoutBatchClaim(env)
	second.Reference = payoutStatusTestSecond
	seedPayoutBatchQueuedClaim(t, env, second)
	if err := consumer.Consume(t.Context(),
		refundReturnedEvent(second.Reference, "return-second")); err != nil {
		t.Fatal(err)
	}
	assertFallbackReturnNotice(t, env, second.Reference)
	if got := returnedOutcomeTestCount(t, env.store, `SELECT count(*) FROM core.history_record
		WHERE target_kind='payout_account' AND action=$1`, PayoutAccountSuspendedAction); got != 1 {
		t.Fatalf("suspension history = %d, want 1", got)
	}
	err := env.store.WithTx(t.Context(), func(ctx context.Context, tx pgx.Tx) error {
		return suspendReturnedAccount(ctx, tx, audit.NewWriter(env.clock),
			RefundClaim{PayoutAccountReference: " "}, "reason", "event", env.clock.Now())
	})
	if !errors.Is(err, domain.ErrUnavailable) {
		t.Fatalf("blank return account = %v", err)
	}
	if err := publishRefundReturnedNotified(t.Context(), nil, RefundClaim{},
		RefundClaim{Reference: "RFC-BAD"}, "reason", env.clock.Now()); !errors.Is(err, domain.ErrUnavailable) {
		t.Fatalf("invalid return notice money = %v", err)
	}
}

func assertFallbackReturnNotice(t *testing.T, env payoutBatchTestEnv, reference string) {
	t.Helper()
	var schemaID, reason string
	err := env.store.QueryRow(t.Context(), `SELECT data->>'schema_id',data->>'reason'
		FROM payments.outbox WHERE event_type=$1 AND subject=$2`,
		RefundReturnedNotifiedType, reference).Scan(&schemaID, &reason)
	if err != nil || schemaID != SchemaRefundReturnedNotified || reason != payoutOutcomeReasonDefault {
		t.Fatalf("fallback notice = %q/%q, err %v", schemaID, reason, err)
	}
	var state string
	if err := env.store.QueryRow(t.Context(), `SELECT state FROM payments.refund_claim
		WHERE reference=$1`, reference).Scan(&state); err != nil || state != RefundClaimStateReturned {
		t.Fatalf("fallback claim state = %q, err %v", state, err)
	}
}

func TestPayoutOutcomeHandlerUnwiredAndNilService(t *testing.T) {
	t.Parallel()
	actor := fundingOfficer(payoutBatchTestActor)
	for _, handler := range []http.Handler{
		NewPayoutOutcomeHandler(nil),
		NewPayoutOutcomeHandler(&PayoutOutcomeService{}),
	} {
		req := httptest.NewRequestWithContext(auth.WithPrincipal(t.Context(), actor), http.MethodPost,
			"/api/v1/payout-instructions/RFC-1/outcome", strings.NewReader(`{"outcome":"unclaimed"}`))
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, req)
		if rec.Code != http.StatusServiceUnavailable {
			t.Fatalf("unwired outcome = %d %s", rec.Code, rec.Body)
		}
	}
	var service *PayoutOutcomeService
	if _, err := service.RecordOutcome(context.Background(), actor, "req", payoutResultEventClaim,
		PayoutOutcomeRequest{Outcome: PayoutOutcomeUnclaimed}); !errors.Is(err, domain.ErrUnavailable) {
		t.Fatalf("nil service outcome = %v", err)
	}
}
