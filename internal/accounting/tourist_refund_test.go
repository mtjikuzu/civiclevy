package accounting

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/clock"
	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/domain"
	"github.com/mtjikuzu/civiclevy/internal/paymentcontract"
	"github.com/mtjikuzu/civiclevy/internal/testpack"
)

const (
	refundBank  = "refunds"
	claimAmount = "240"
)

func paidClaim(id, amount, bank string) MovementInstruction {
	return MovementInstruction{Kind: TouristRefundKind, Source: paymentcontract.Source, EventID: id,
		Payment: &paymentcontract.TouristRefundPaid{ClaimReference: "CLM-8", Amount: amount, BankAccount: bank}}
}

func TestTouristRefundConcurrentReplayAndConflict(t *testing.T) {
	t.Parallel()
	st := accountStore(t)
	ctx := t.Context()
	if err := st.ApplyRuntimeGrants(ctx); err != nil {
		t.Fatal(err)
	}
	c := clock.NewFixedClock(time.Date(2026, 12, 15, 0, 0, 0, 0, time.UTC))
	pack, err := testpack.Default(c)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.Exec(ctx, `INSERT INTO taxpayer_account (registration_reference,taxpayer_reference,tax_type,currency,revision)
		VALUES ('reg-1','tp-1','vat',$1,7)`, pack.Currency); err != nil {
		t.Fatal(err)
	}
	unavailable := errors.New("outbox unavailable")
	refused := make(chan InstructionRefused, 3)
	applied := make(chan InstructionApplied, 3)
	handler := TouristRefundHandler(st, c, pack, func(_ context.Context, _ pgx.Tx, id string, _ time.Time, r InstructionRefused) error {
		if id == "outage" {
			return unavailable
		}
		refused <- r
		return nil
	}, func(_ context.Context, _ pgx.Tx, _ time.Time, r InstructionApplied) error {
		applied <- r
		return nil
	})
	checkTouristInputs(t, handler)

	// The chart was unavailable during the first attempt. Even after a
	// failed line insert there must be no journal or consumed reference.
	if err := handler.Handle(ctx, paidClaim("initial", claimAmount, refundBank)); err == nil {
		t.Fatal("posted without chart leaves")
	}
	if err := LoadChart(ctx, st, pack.Accounting.Chart); err != nil {
		t.Fatal(err)
	}
	raceTouristClaim(t, handler)
	if err := handler.Handle(ctx, paidClaim("repeat", claimAmount, refundBank)); err != nil {
		t.Fatal(err)
	}
	if len(refused) != 0 {
		t.Fatal("identical amount refused")
	}
	if len(applied) != 1 {
		t.Fatalf("applied answers = %d, want 1", len(applied))
	}
	if got := <-applied; got.Message != "tourist_refund_paid" || got.Reference != "CLM-8" ||
		got.Subject != "CLM-8" || got.Schema() != domain.VersionOne(SchemaInstructionApplied) {
		t.Fatalf("applied = %+v", got)
	}
	checkTouristConflict(t, handler, refused, unavailable)
	assertSingleGeneralPosting(t, st)
}

func checkTouristConflict(t *testing.T, handler MovementHandler, refused <-chan InstructionRefused, unavailable error) {
	t.Helper()
	ctx := t.Context()
	if err := handler.Handle(ctx, paidClaim("outage", "241", refundBank)); !errors.Is(err, unavailable) {
		t.Fatalf("delivery acknowledged without a refusal: %v", err)
	}
	if err := handler.Handle(ctx, paidClaim("changed", claimAmount, "collections")); err != nil {
		t.Fatal(err)
	}
	if len(refused) != 1 || (<-refused).Reason != "instruction_reference_conflict" {
		t.Fatal("changed bank did not conflict")
	}
}

func assertSingleGeneralPosting(t *testing.T, st *Store) {
	t.Helper()
	var journals, links, history, revision int
	err := st.QueryRow(t.Context(), `SELECT (SELECT count(*) FROM ledger_journal),
		(SELECT count(*) FROM account_chain WHERE account_id=0 AND revision=1),
		(SELECT count(*) FROM core.history_record WHERE action=$1),
		(SELECT revision FROM taxpayer_account)`, TouristRefundKind).Scan(&journals, &links, &history, &revision)
	if err != nil || journals != 1 || links != 1 || history != 1 || revision != 7 {
		t.Fatalf("journals=%d general links=%d history=%d taxpayer revision=%d, %v", journals, links, history, revision, err)
	}
}

func raceTouristClaim(t *testing.T, handler MovementHandler) {
	t.Helper()
	ctx := t.Context()
	var wg sync.WaitGroup
	for _, in := range []MovementInstruction{paidClaim("first", claimAmount, refundBank), paidClaim("second", "240.00", refundBank)} {
		wg.Go(func() {
			if err := handler.Handle(ctx, in); err != nil {
				t.Errorf("delivery %s: %v", in.EventID, err)
			}
		})
	}
	wg.Wait()
}

func checkTouristInputs(t *testing.T, handler MovementHandler) {
	t.Helper()
	for _, tc := range []struct {
		in   MovementInstruction
		want error
	}{
		{MovementInstruction{}, domain.ErrMalformedPayload},
		{paidClaim("scale", "1.001", refundBank), domain.ErrMalformedPayload},
		{paidClaim("missing", "1", "unknown"), countrypack.ErrMissingPolicy},
		{paidClaim("wrong", "1", "collections"), countrypack.ErrMissingPolicy},
	} {
		if err := handler.Handle(t.Context(), tc.in); !errors.Is(err, tc.want) {
			t.Errorf("input %q: %v, want %v", tc.in.EventID, err, tc.want)
		}
	}
}
