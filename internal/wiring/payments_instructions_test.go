package wiring

import (
	"context"
	"log/slog"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/clock"
	"github.com/mtjikuzu/civiclevy/internal/paymentcontract"
	paymentsmodule "github.com/mtjikuzu/civiclevy/internal/payments"
)

const refusedInstructionRef = "REF-9"

func TestPaymentsAnswerSubscriptionMarksInstructionRefused(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	base, registry, filing, accounting := openAccountingModuleStores(t)
	paymentsStore, err := OpenPaymentsStore(ctx, base)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(paymentsStore.Close)
	if err := paymentsStore.ApplyRuntimeGrants(ctx); err != nil {
		t.Fatal(err)
	}
	c, pack := wiringPack(t)
	services, err := Build(registry, pack, c, func(string) string { return "" },
		slog.New(slog.DiscardHandler), WithFilingStore(filing),
		WithAccountingStore(accounting), WithPaymentsStore(paymentsStore))
	if err != nil {
		t.Fatal(err)
	}
	appendRefundCancelledInstruction(ctx, t, paymentsStore, pack.FractionalDigits, c)
	for range 2 {
		if _, err := services.Dispatcher.DispatchDue(ctx); err != nil {
			t.Fatal(err)
		}
	}
	assertInstructionRefused(ctx, t, paymentsStore)
	if countRows(t, accounting, `SELECT count(*) FROM accounting.outbox
		WHERE event_type = 'io.civiclevy.accounting.instruction_refused'
		AND data->>'message' = 'refund_cancelled' AND data->>'reference' = $1`,
		refusedInstructionRef) != 1 {
		t.Fatal("Accounting did not publish the instruction refusal")
	}
}

func appendRefundCancelledInstruction(ctx context.Context, t *testing.T,
	st *paymentsmodule.Store, scale int, c clock.Clock,
) {
	t.Helper()
	out, issues, err := paymentcontract.BuildMessage(
		[]byte(`{"message":"refund_cancelled","refund_reference":"REF-9"}`), scale)
	if err != nil || len(issues) != 0 {
		t.Fatalf("build refund_cancelled = %+v issues=%v err=%v", out, issues, err)
	}
	payload, ok := out.Payload.(paymentcontract.Instruction)
	if !ok {
		t.Fatalf("payload %T is not an instruction", out.Payload)
	}
	err = st.WithTx(ctx, func(ctx context.Context, tx pgx.Tx) error {
		_, err := paymentsmodule.AppendInstruction(ctx, tx, c.Now().UTC(), paymentsmodule.InstructionRequest{
			Message: "refund_cancelled", Reference: refusedInstructionRef, Payload: payload,
		})
		return err
	})
	if err != nil {
		t.Fatalf("append instruction: %v", err)
	}
}

func assertInstructionRefused(ctx context.Context, t *testing.T, st *paymentsmodule.Store) {
	t.Helper()
	var state, reason string
	err := st.QueryRow(ctx, `SELECT state, COALESCE(reason, '') FROM payments.instruction
		WHERE reference = $1`, refusedInstructionRef).Scan(&state, &reason)
	if err != nil || state != paymentsmodule.InstructionStateRefused || reason != "reservation_unknown" {
		t.Fatalf("instruction state = %q reason = %q err=%v", state, reason, err)
	}
}
