package accounting

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/clock"
	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/domain"
	"github.com/mtjikuzu/civiclevy/internal/paymentcontract"
	"github.com/mtjikuzu/civiclevy/internal/testpack"
)

type depositReplies struct {
	applied []InstructionApplied
	refused []InstructionRefused
}

func depositHandler(t *testing.T) (MovementHandler, *Store, *depositReplies) {
	t.Helper()
	ctx := t.Context()
	st := accountStore(t)
	if err := st.ApplyRuntimeGrants(ctx); err != nil {
		t.Fatal(err)
	}
	c := clock.NewFixedClock(time.Date(2026, 12, 15, 0, 0, 0, 0, time.UTC))
	pack, err := testpack.Default(c)
	if err != nil {
		t.Fatal(err)
	}
	if err := LoadChart(ctx, st, pack.Accounting.Chart); err != nil {
		t.Fatal(err)
	}
	replies := &depositReplies{}
	handler := VerificationDepositHandler(st, c, pack,
		func(_ context.Context, _ pgx.Tx, _ string, _ time.Time, r InstructionRefused) error {
			replies.refused = append(replies.refused, r)
			return nil
		},
		func(_ context.Context, _ pgx.Tx, _ time.Time, r InstructionApplied) error {
			replies.applied = append(replies.applied, r)
			return nil
		})
	return handler, st, replies
}

func depositInstruction(eventID, amount string) MovementInstruction {
	return MovementInstruction{Kind: VerificationDepositKind, Source: paymentcontract.Source, EventID: eventID,
		Payment: &paymentcontract.VerificationDepositPaid{DepositReference: "VD-1", Amount: amount, BankAccount: "refunds"}}
}

func TestVerificationDepositPostsExpenseAgainstBankOnce(t *testing.T) {
	t.Parallel()
	handler, st, replies := depositHandler(t)
	ctx := t.Context()
	if err := handler.Handle(ctx, depositInstruction("first", "0.37")); err != nil {
		t.Fatal(err)
	}
	if err := handler.Handle(ctx, depositInstruction("repeat", "0.37")); err != nil {
		t.Fatal(err)
	}
	if len(replies.refused) != 0 {
		t.Fatalf("refused = %+v", replies.refused)
	}
	if len(replies.applied) != 1 || replies.applied[0].Message != "verification_deposit_paid" ||
		replies.applied[0].Reference != "VD-1" || replies.applied[0].Subject != "VD-1" ||
		replies.applied[0].Schema() != domain.VersionOne(SchemaInstructionApplied) {
		t.Fatalf("applied = %+v", replies.applied)
	}
	assertDepositJournal(t, st)
	assertDepositInputs(t, handler)
}

func assertDepositJournal(t *testing.T, st *Store) {
	t.Helper()
	var journals, entries, lines, links, view, debit, credit int
	err := st.QueryRow(t.Context(), `SELECT
		(SELECT count(*) FROM ledger_journal),
		(SELECT count(*) FROM ledger_entry WHERE source=$1 AND kind='verification_deposit' AND business_reference='VD-1'),
		(SELECT count(*) FROM ledger_line),
		(SELECT count(*) FROM account_chain WHERE account_id=0 AND revision=1),
		(SELECT count(*) FROM verification_deposit WHERE deposit_reference='VD-1' AND currency='example'
			AND expense_account='5160' AND bank_chart_account='1020' AND bank_account='refunds' AND amount_minor=37),
		(SELECT count(*) FROM ledger_line WHERE line_no=1 AND side='debit' AND ledger_account='5160'
			AND amount_minor=37 AND bank_account='' AND account_id IS NULL),
		(SELECT count(*) FROM ledger_line WHERE line_no=2 AND side='credit' AND ledger_account='1020'
			AND amount_minor=37 AND bank_account='refunds' AND account_id IS NULL)`,
		paymentcontract.Source).Scan(&journals, &entries, &lines, &links, &view, &debit, &credit)
	if err != nil || journals != 1 || entries != 1 || lines != 2 || links != 1 || view != 1 || debit != 1 || credit != 1 {
		t.Fatalf("journals=%d entries=%d lines=%d links=%d view=%d debit=%d credit=%d, %v",
			journals, entries, lines, links, view, debit, credit, err)
	}
}

func assertDepositInputs(t *testing.T, handler MovementHandler) {
	t.Helper()
	for _, tc := range []struct {
		in   MovementInstruction
		want error
	}{
		{MovementInstruction{}, domain.ErrMalformedPayload},
		{depositInstruction("scale", "0.371"), domain.ErrMalformedPayload},
		{depositInstruction("missing", "0.37"), nil},
	} {
		if tc.in.Payment != nil && tc.want == nil {
			paid := tc.in.Payment.(*paymentcontract.VerificationDepositPaid)
			paid.DepositReference, paid.BankAccount = "VD-UNKNOWN", "unknown"
			tc.want = countrypack.ErrMissingPolicy
		}
		if err := handler.Handle(t.Context(), tc.in); !errors.Is(err, tc.want) {
			t.Errorf("input %q: %v, want %v", tc.in.EventID, err, tc.want)
		}
	}
}

func TestVerificationDepositAbovePackLimitIsRefused(t *testing.T) {
	t.Parallel()
	handler, st, replies := depositHandler(t)
	if err := handler.Handle(t.Context(), depositInstruction("over-limit", "1.01")); err != nil {
		t.Fatal(err)
	}
	if len(replies.applied) != 0 {
		t.Fatalf("applied = %+v", replies.applied)
	}
	if len(replies.refused) != 1 || replies.refused[0].Message != "verification_deposit_paid" ||
		replies.refused[0].Reference != "VD-1" || replies.refused[0].Reason != VerificationDepositAmountExceedsLimit {
		t.Fatalf("refused = %+v", replies.refused)
	}
	var journals, entries, lines, view, refused int
	err := st.QueryRow(t.Context(), `SELECT
		(SELECT count(*) FROM ledger_journal),
		(SELECT count(*) FROM ledger_entry),
		(SELECT count(*) FROM ledger_line),
		(SELECT count(*) FROM verification_deposit),
		(SELECT count(*) FROM instruction_refusal WHERE message='verification_deposit_paid' AND reference='VD-1' AND reason=$1)`,
		VerificationDepositAmountExceedsLimit).Scan(&journals, &entries, &lines, &view, &refused)
	if err != nil || journals != 0 || entries != 0 || lines != 0 || view != 0 || refused != 1 {
		t.Fatalf("journals=%d entries=%d lines=%d view=%d refused=%d, %v",
			journals, entries, lines, view, refused, err)
	}
}
