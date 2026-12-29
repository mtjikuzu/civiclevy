package main

import (
	"testing"
	"time"

	"github.com/mtjikuzu/civiclevy/internal/clock"
	"github.com/mtjikuzu/civiclevy/internal/payments"
	"github.com/mtjikuzu/civiclevy/internal/store"
	"github.com/mtjikuzu/civiclevy/internal/testpack"
)

func TestPaymentsDailyJobsBindInstructionAlert(t *testing.T) {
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
	if len(jobs) != 1 || jobs[0].Name() != payments.JobInstructionAnswerAlert {
		t.Fatalf("daily jobs = %+v", jobs)
	}
}
