package main

import (
	"testing"
	"time"

	"github.com/mtjikuzu/civiclevy/internal/clock"
	"github.com/mtjikuzu/civiclevy/internal/payments"
	"github.com/mtjikuzu/civiclevy/internal/store"
	"github.com/mtjikuzu/civiclevy/internal/testpack"
)

func TestPaymentsDailyJobsBindInstructionAlertAndPayoutCooling(t *testing.T) {
	t.Parallel()
	c := clock.NewFixedClock(time.Date(2026, 12, 29, 12, 0, 0, 0, time.UTC))
	pack, err := testpack.Default(c)
	if err != nil {
		t.Fatal(err)
	}
	st := &store.Store{}
	if got := paymentsDailyJobs(nil, pack, c); got != nil {
		t.Fatalf("nil store daily jobs = %v", got)
	}
	if got := paymentsDailyJobs(st, nil, c); got != nil {
		t.Fatalf("nil pack daily jobs = %v", got)
	}
	if got := paymentsDailyJobs(st, pack, nil); got != nil {
		t.Fatalf("nil clock daily jobs = %v", got)
	}
	jobs := paymentsDailyJobs(st, pack, c)
	if len(jobs) != 6 || jobs[0].Name() != payments.JobInstructionAnswerAlert ||
		jobs[1].Name() != payments.JobPayoutAccountCooling ||
		jobs[2].Name() != payments.JobRefundClock ||
		jobs[3].Name() != payments.JobOrderExpiry ||
		jobs[4].Name() != payments.JobPlanWatch ||
		jobs[5].Name() != payments.JobProviderSettlementWatch {
		t.Fatalf("daily jobs = %+v", jobs)
	}
}

func TestPaymentsBackfillDailyJobsBindLiabilityBackfill(t *testing.T) {
	t.Parallel()
	c := clock.NewFixedClock(time.Date(2026, 12, 29, 12, 0, 0, 0, time.UTC))
	pack, err := testpack.Default(c)
	if err != nil {
		t.Fatal(err)
	}
	st := &store.Store{}
	if got := paymentsBackfillDailyJobs(nil, st, pack, c); got != nil {
		t.Fatalf("nil payments store backfill jobs = %v", got)
	}
	if got := paymentsBackfillDailyJobs(st, nil, pack, c); got != nil {
		t.Fatalf("nil ledger store backfill jobs = %v", got)
	}
	if got := paymentsBackfillDailyJobs(st, st, nil, c); got != nil {
		t.Fatalf("nil pack backfill jobs = %v", got)
	}
	if got := paymentsBackfillDailyJobs(st, st, pack, nil); got != nil {
		t.Fatalf("nil clock backfill jobs = %v", got)
	}
	jobs := paymentsBackfillDailyJobs(st, st, pack, c)
	if len(jobs) != 2 || jobs[0].Name() != payments.JobLiabilityBackfill || jobs[1].Name() != payments.JobLedgerParity {
		t.Fatalf("backfill jobs = %+v", jobs)
	}
}
