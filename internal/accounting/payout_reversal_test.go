package accounting

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/clock"
	"github.com/mtjikuzu/civiclevy/internal/domain"
	"github.com/mtjikuzu/civiclevy/internal/paymentcontract"
	"github.com/mtjikuzu/civiclevy/internal/testpack"
)

func TestPayoutReversalMatchesBankCreditOnce(t *testing.T) {
	t.Parallel()
	paid, st, _ := depositHandler(t)
	c := clock.NewFixedClock(time.Date(2026, 12, 15, 0, 0, 0, 0, time.UTC))
	pack, err := testpack.Default(c)
	if err != nil {
		t.Fatal(err)
	}
	var replies depositReplies
	handlers := PayoutReversalHandlers(st, c, pack,
		func(_ context.Context, _ pgx.Tx, _ string, _ time.Time, r InstructionRefused) error {
			replies.refused = append(replies.refused, r)
			return nil
		},
		func(_ context.Context, _ pgx.Tx, _ time.Time, r InstructionApplied) error {
			replies.applied = append(replies.applied, r)
			return nil
		})
	ctx := t.Context()
	reverse := handlers[1].Handle
	if err := reverse(ctx, MovementInstruction{}); !errors.Is(err, domain.ErrMalformedPayload) {
		t.Fatalf("empty instruction = %v", err)
	}
	bad := MovementInstruction{EventID: "zero", Payment: &paymentcontract.PayoutReversal{PaymentReference: "VD-1", Amount: "0.00"}}
	if err := reverse(ctx, bad); !errors.Is(err, domain.ErrMalformedPayload) {
		t.Fatalf("zero reversal = %v", err)
	}
	if err := paid.Handle(ctx, depositInstruction("paid", "0.37")); err != nil {
		t.Fatal(err)
	}
	for _, amount := range []string{"0.38", "0.37", "0.37"} {
		request := MovementInstruction{EventID: "return-" + amount, Payment: &paymentcontract.PayoutReversal{PaymentReference: "VD-1", Amount: amount}}
		if err := reverse(ctx, request); err != nil {
			t.Fatal(err)
		}
	}
	if len(replies.refused) != 1 || replies.refused[0].Reason != "payout_credit_mismatch" || len(replies.applied) != 1 ||
		replies.applied[0].Message != paymentcontract.DepositReversalAction {
		t.Fatalf("replies = %+v", replies)
	}
	var count int
	err = st.QueryRow(ctx, `SELECT count(*) FROM ledger_entry e
		JOIN ledger_entry r ON r.reverses_entry_id=e.id
		JOIN ledger_line original ON original.entry_id=e.id
		JOIN ledger_line reversed ON reversed.entry_id=r.id AND original.side<>reversed.side
		WHERE e.business_reference='VD-1' AND r.kind='verification_deposit_reversal'
		AND original.ledger_account=reversed.ledger_account AND original.amount_minor=reversed.amount_minor
		AND original.bank_account=reversed.bank_account`).Scan(&count)
	if err != nil || count != 2 {
		t.Fatalf("matched reversed lines = %d, %v", count, err)
	}
}
