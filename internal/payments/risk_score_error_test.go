package payments

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/mtjikuzu/civiclevy/internal/clock"
	"github.com/mtjikuzu/civiclevy/internal/payments/risk"
	"github.com/mtjikuzu/civiclevy/internal/testpack"
)

type riskErrorRow struct{ err error }

func (r riskErrorRow) Scan(...any) error { return r.err }

type riskFailTx struct {
	pgx.Tx
	queryErr    error
	queryRowErr error
	execErr     error
}

func (t riskFailTx) Query(context.Context, string, ...any) (pgx.Rows, error) {
	return nil, t.queryErr
}

func (t riskFailTx) QueryRow(context.Context, string, ...any) pgx.Row {
	return riskErrorRow{err: t.queryRowErr}
}

func (t riskFailTx) Exec(context.Context, string, ...any) (pgconn.CommandTag, error) {
	return pgconn.CommandTag{}, t.execErr
}

func TestRefundRiskStoreErrorsPropagate(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	at := time.Date(2026, 12, 15, 12, 0, 0, 0, time.UTC)
	pack, err := testpack.Default(clock.NewFixedClock(at))
	if err != nil {
		t.Fatal(err)
	}
	sentinel := errors.New("store failed")
	claim := RefundClaim{
		Reference: "RFC-1", TaxpayerReference: "taxpayer-1",
		PayoutAccountReference: "payout-1", Amount: "200.00",
	}
	if err := (refundClaims{pack: pack}).assessReserved(ctx, nil,
		RefundClaim{Amount: "not-money"}, "event", at); err == nil {
		t.Fatal("invalid amount was scored")
	}
	if _, err := loadEarlierRiskClaims(ctx, riskFailTx{queryErr: sentinel}, pack, "taxpayer-1", "RFC-1"); !errors.Is(err, sentinel) {
		t.Fatalf("earlier claims error = %v, want source error", err)
	}
	if _, _, err := (refundClaims{pack: pack}).refundRiskFacts(ctx,
		riskFailTx{queryErr: sentinel}, claim, at); !errors.Is(err, sentinel) {
		t.Fatalf("risk facts query error = %v, want source error", err)
	}
	result := risk.Result{Lane: risk.LaneGreen, Rules: []risk.RuleResult{}}
	if err := storeRefundRiskScore(ctx, riskFailTx{execErr: sentinel},
		"RFC-1", result, "2026-12-15", pack.Edition, at); !errors.Is(err, sentinel) {
		t.Fatalf("risk score insert error = %v, want source error", err)
	}
	if err := recordRefundClockPause(ctx, riskFailTx{execErr: sentinel},
		"RFC-1", refundAuditReferralPause, at); !errors.Is(err, sentinel) {
		t.Fatalf("clock pause error = %v, want source error", err)
	}
	if _, err := loadRefundRiskScore(ctx, riskFailTx{queryRowErr: sentinel}, "RFC-1"); !errors.Is(err, sentinel) {
		t.Fatalf("risk score load error = %v, want source error", err)
	}
	assessment := refundRiskAssessment{
		claim: claim, route: refundRiskRoute{State: refundPendingApproval},
		result: result, correlation: "event", at: at,
	}
	if err := (refundClaims{pack: pack}).applyRefundRiskRoute(ctx,
		riskFailTx{execErr: sentinel}, assessment); !errors.Is(err, sentinel) {
		t.Fatalf("route update error = %v, want source error", err)
	}
}
