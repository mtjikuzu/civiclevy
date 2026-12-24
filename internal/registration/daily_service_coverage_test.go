package registration

import (
	"context"
	"errors"
	"testing"
)

func TestFinishDailyWorkRunsHookAndPropagatesErrors(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	out := newDueWorkResult("2026-12-15")

	got, err := (&Service{}).finishDailyWork(ctx, "req-1", out, nil)
	if err != nil || got.Date != out.Date {
		t.Fatalf("finishDailyWork without hook = %+v, %v", got, err)
	}

	refusal := errors.New("refused due work")
	called := false
	refusing := &Service{dailyWorkHook: func(context.Context, string) error {
		called = true
		return nil
	}}
	if _, err := refusing.finishDailyWork(ctx, "req-2", out, refusal); !errors.Is(err, refusal) || called {
		t.Fatalf("finishDailyWork with refusal = %v, hook called=%v; want refusal and no hook", err, called)
	}

	hookErr := errors.New("filing stages failed")
	var requestID string
	svc := &Service{}
	WithDailyWorkHook(nil)(svc)
	WithDailyWorkHook(func(_ context.Context, id string) error {
		requestID = id
		return nil
	})(svc)
	if _, err := svc.finishDailyWork(ctx, "req-hook", out, nil); err != nil || requestID != "req-hook" {
		t.Fatalf("finishDailyWork with installed hook = %v requestID=%q", err, requestID)
	}
	svc.dailyWorkHook = func(context.Context, string) error { return hookErr }
	if _, err := svc.finishDailyWork(ctx, "req-3", out, nil); !errors.Is(err, hookErr) || requestID != "req-hook" {
		t.Fatalf("finishDailyWork with hook error = %v requestID=%q", err, requestID)
	}
}

func TestDailyServiceStoreErrorPaths(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	boom := errors.New("boom")
	errDB := errDBTX{err: boom}

	if _, _, err := latestTaxpayerActivity(ctx, errDB, "taxpayer-1"); err == nil {
		t.Fatal("latestTaxpayerActivity with failing DB = nil error")
	}
	if _, err := loadDormancyCandidates(ctx, errDB); err == nil {
		t.Fatal("loadDormancyCandidates with failing DB = nil error")
	}
	if _, err := loadDormancyCandidates(ctx, rowsDBTX{rows: &failingRows{remaining: 1, scanErr: boom}}); err == nil {
		t.Fatal("loadDormancyCandidates scan error = nil")
	}
	if _, err := loadDormancyCandidates(ctx, rowsDBTX{rows: &failingRows{err: boom}}); err == nil {
		t.Fatal("loadDormancyCandidates iterate error = nil")
	}
	if _, err := transitionTaxpayerDormantRow(ctx, errDB, "taxpayer-1", 1); err == nil {
		t.Fatal("transitionTaxpayerDormantRow with failing DB = nil error")
	}
	if _, _, err := lockDailyRunState(ctx, errDB); err == nil {
		t.Fatal("lockDailyRunState with failing DB = nil error")
	}
	if err := updateDailyRunState(ctx, errDB, "2026-01-01", fixedInstant, 0, 0); err == nil {
		t.Fatal("updateDailyRunState with failing DB = nil error")
	}
}
